package gateway

import (
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/log"
	"github.com/api-go/redis"
	driver "github.com/gomodule/redigo/redis"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

type RegistryNode struct {
	Address          string
	Weight           int
	Alive            bool
	HeartbeatSeconds int
}
type RegisteredService struct {
	Name               string
	Self               bool
	Protocol           string // Actual gateway call protocol; not advertised by registration.
	ProtocolConfigured bool
	Nodes              []RegistryNode
}

// RegistryServices reads authoritative registration hashes and heartbeat keys; it never changes registrations.
func (m *Manager) RegistryServices() ([]RegisteredService, error) {
	m.mu.Lock()
	name := m.registryName
	m.mu.Unlock()
	if name == "" {
		return []RegisteredService{}, nil
	}
	entries, err := ReadRegistryServices(redis.GetRedis(name, log.DefaultLogger))
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range entries {
		entries[i].Self = entries[i].Name == m.registrySelf
		entries[i].Protocol = "H2C"
		// Service initializes Discover's native Calls using HTTP/HTTPS/H2C prefixes.
		if protocol, ok := m.registryProtocols[entries[i].Name]; ok {
			entries[i].Protocol = protocol
			entries[i].ProtocolConfigured = true
		} else if call := m.registryCalls[entries[i].Name]; call != "" {
			for _, part := range strings.Split(strings.ToLower(call), ":") {
				switch part {
				case "http", "1":
					entries[i].Protocol = "HTTP"
				case "h2c", "2":
					entries[i].Protocol = "H2C"
				case "https", "s":
					entries[i].Protocol = "HTTPS"
				}
			}
			entries[i].ProtocolConfigured = true
		}
		if entries[i].Self {
			entries[i].Protocol = m.registrySelfProtocol
			entries[i].ProtocolConfigured = true
		}
	}
	return entries, nil
}

// Cache only display reads. Routing, health checks and rollout always read live state.
type registryViewCache struct {
	sync.Mutex
	expires  time.Time
	services []RegisteredService
}

func (m *Manager) registryView() ([]RegisteredService, error) {
	c := &m.registryCache
	c.Lock()
	defer c.Unlock()
	if time.Now().Before(c.expires) {
		return c.services, nil
	}
	entries, err := m.RegistryServices()
	if err == nil {
		c.services = entries
		c.expires = time.Now().Add(time.Second)
	}
	return entries, err
}

// Drain each bounded pipeline before starting another one on the connection.
func registryBatch(conn driver.Conn, command string, keys []string, consume func(int, any) error) error {
	for start := 0; start < len(keys); start += 128 {
		end := min(start+128, len(keys))
		for _, key := range keys[start:end] {
			if err := conn.Send(command, key); err != nil {
				return err
			}
		}
		if err := conn.Flush(); err != nil {
			return err
		}
		for i := start; i < end; i++ {
			reply, err := conn.Receive()
			if err != nil {
				return err
			}
			if err = consume(i, reply); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadRegistryServices enumerates the native Discover Redis schema, including expired hash members.
func ReadRegistryServices(rd *redis.Redis) ([]RegisteredService, error) {
	if rd == nil {
		return nil, fmt.Errorf("registry is not configured")
	}
	keys, err := scanKeys(rd, "*")
	if err != nil {
		return nil, err
	}
	if len(keys) > 10000 {
		return nil, fmt.Errorf("registry exceeds 10000 keys")
	}
	conn, err := rd.GetConnection()
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	var hashes []string
	if err = registryBatch(conn, "TYPE", keys, func(i int, reply any) error {
		kind, err := driver.String(reply, nil)
		if kind == "hash" {
			hashes = append(hashes, keys[i])
		}
		return err
	}); err != nil {
		return nil, err
	}
	result := []RegisteredService{}
	if err = registryBatch(conn, "HGETALL", hashes, func(i int, reply any) error {
		values, err := driver.StringMap(reply, nil)
		if err != nil {
			return err
		}
		if len(values) > 1000 {
			return fmt.Errorf("registry node limit exceeded")
		}
		entry := RegisteredService{Name: hashes[i]}
		for address, weight := range values {
			host, port, err := net.SplitHostPort(address)
			if err != nil || host == "" || cast.Int(port) <= 0 || cast.Int(port) > 65535 || cast.Int(weight) <= 0 {
				continue
			}
			entry.Nodes = append(entry.Nodes, RegistryNode{Address: address, Weight: cast.Int(weight)})
		}
		if len(entry.Nodes) > 0 {
			sort.Slice(entry.Nodes, func(i, j int) bool { return entry.Nodes[i].Address < entry.Nodes[j].Address })
			result = append(result, entry)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	var heartbeats []string
	var nodes []*RegistryNode
	for _, entry := range result {
		for i := range entry.Nodes {
			node := &entry.Nodes[i]
			heartbeats = append(heartbeats, entry.Name+"_"+node.Address)
			nodes = append(nodes, node)
		}
	}
	if err = registryBatch(conn, "TTL", heartbeats, func(i int, reply any) error {
		ttl, err := driver.Int(reply, nil)
		nodes[i].Alive = ttl >= -1
		nodes[i].HeartbeatSeconds = ttl
		return err
	}); err != nil {
		return nil, err
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result, nil
}

// Capture caller configuration at initialization/reload; request handlers do not read mutable Service globals.
func (m *Manager) captureRegistryLocked() {
	m.registrySelf = m.server.Config.App
	m.registrySelfProtocol = "HTTP / HTTPS"
	if strings.Contains(m.server.Config.Listen, "h2c") {
		m.registrySelfProtocol = "H2C"
	} else if m.server.Config.Listen != "" && !strings.Contains(m.server.Config.Listen, "https") {
		m.registrySelfProtocol = "HTTP"
	}
	m.registryProtocols = map[string]string{}
	for name, call := range m.server.Config.Calls {
		protocol := "HTTP"
		if call.SSL {
			protocol = "HTTPS"
		} else if call.Http2 {
			protocol = "H2C"
		}
		m.registryProtocols[name] = protocol
	}
}

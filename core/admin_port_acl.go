package gateway

import (
	"errors"
	"maps"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/api-go/cast"
)

func adminWildcardPort(domain string) (string, bool) {
	port, ok := strings.CutPrefix(domain, "*:")
	if !ok || len(port) == 0 || len(port) > 5 || strings.Trim(port, "0123456789") != "" {
		return "", false
	}
	value := cast.Int(port)
	return port, value > 0 && value <= 65535 && cast.String(value) == port
}

func (m *Manager) ensureAdminPortHost(address net.Addr) error {
	_, port, err := net.SplitHostPort(address.String())
	if err != nil {
		return err
	}
	domain := "*:" + port
	id := "gateway-management-" + port
	m.mu.Lock()
	defer m.mu.Unlock()
	for range 4 {
		if err := m.loadLocked(); err != nil {
			return err
		}
		if _, exists := m.state.Hosts[id]; exists {
			return nil
		}
		if _, deleted := m.state.Trash[id]; deleted {
			return nil
		}
		for _, record := range m.state.Hosts {
			for _, host := range []*Host{&record.Draft, record.Current} {
				if host == nil {
					continue
				}
				for _, existing := range host.Domains {
					if existing == domain {
						return nil
					}
				}
			}
		}
		host := Host{
			ID: id, Name: "管理端口 " + port, Domains: []string{domain}, Enabled: true,
			HTTPS: HTTPSConfig{Mode: "off"},
			ACL:   []ACLRule{{ID: adminPortBlockRule, Action: "deny", Name: "屏蔽直连管理端口"}},
		}
		now := time.Now()
		next := m.state
		next.Hosts = maps.Clone(m.state.Hosts)
		next.Hosts[id] = HostRecord{CreatedAt: now, Revision: 1, Version: 1, Draft: host, Current: &host,
			History: []HostVersion{{Version: 1, Host: host, Time: now, Actor: "system"}}}
		if err := m.saveLocked(next); err != nil {
			if errors.Is(err, ErrConflict) {
				continue
			}
			return err
		}
		return m.applyLocked()
	}
	return ErrConflict
}

const adminPortBlockRule = "block-direct-management"

func adminPortACLCommand(config Config, args []string) error {
	if len(args) == 0 || (args[0] != "allow" && args[0] != "block") {
		return errors.New("usage: ./server admin-port allow|block [--config=FILE]")
	}
	if config.AdminDisabled {
		return errors.New("management listener is disabled in the startup configuration")
	}
	_, port, err := net.SplitHostPort(config.AdminListen)
	if err != nil {
		return err
	}
	if _, valid := adminWildcardPort("*:" + port); !valid {
		return errors.New("management recovery requires a fixed numeric AdminListen port")
	}
	m, err := NewManager(config, nil)
	if err != nil {
		return err
	}
	defer m.Close()
	if err := m.ensureAdminPortHost(&net.TCPAddr{Port: cast.Int(port)}); err != nil {
		return err
	}
	return m.setAdminPortBlock(port, args[0] == "block")
}

func (m *Manager) setAdminPortBlock(port string, enabled bool) error {
	id := "gateway-management-" + port
	domain := "*:" + port
	m.mu.Lock()
	defer m.mu.Unlock()
	for range 4 {
		if err := m.loadLocked(); err != nil {
			return err
		}
		record, ok := m.state.Hosts[id]
		if !ok || record.Current == nil || !slices.Contains(record.Current.Domains, domain) {
			return errors.New("published default management port Host not found")
		}
		current := *record.Current
		current.ACL = slices.Clone(current.ACL)
		index := slices.IndexFunc(current.ACL, func(rule ACLRule) bool { return rule.ID == adminPortBlockRule })
		if index < 0 {
			return errors.New("default direct-management ACL not found")
		}
		if current.ACL[index].Enabled == enabled {
			return nil
		}
		current.ACL[index].Enabled = enabled
		record.Current = &current
		record.Draft.ACL = slices.Clone(record.Draft.ACL)
		for i, rule := range record.Draft.ACL {
			if rule.ID == adminPortBlockRule {
				record.Draft.ACL[i].Enabled = enabled
			}
		}
		record.Revision++
		record.Version++
		record.History = append(slices.Clone(record.History), HostVersion{
			Version: record.Version, Host: current, Time: time.Now(), Actor: "local-cli",
		})
		if len(record.History) > 20 {
			record.History = record.History[len(record.History)-20:]
		}
		next := cloneState(m.state)
		next.Hosts[id] = record
		action := "allow"
		if enabled {
			action = "block"
		}
		addAudit(&next, Event{Type: "publish", HostID: id, Actor: "local-cli", Action: action + "-admin-port", Version: record.Version})
		if err := m.saveLocked(next); err != nil {
			if errors.Is(err, ErrConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return ErrConflict
}

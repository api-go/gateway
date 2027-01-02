package gateway

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/safe"
	"github.com/api-go/service"
	"golang.org/x/crypto/ssh"
)

const deploymentInstallRoute = "/api/deployment/install/"

type deploymentNode struct {
	InstanceID    string
	Endpoint      string
	ID            string
	Address       string
	Fingerprint   string
	Name          string
	CPU           int
	MemoryKiB     int64
	CPUPercent    int
	MemoryPercent int
}

type deploymentPort struct {
	Host      int
	Container int // Zero or the host port means the application listens directly on the host.
}

type deploymentMount struct {
	Source   string
	Target   string
	ReadOnly bool
}

type deploymentLogRule struct {
	Channel    string
	Interval   int64
	Errors     int
	Failures   int
	Recoveries int
	Disabled   bool
}

func (rule deploymentLogRule) normal() deploymentLogRule {
	if rule.Interval == 0 {
		rule.Interval = 60
	}
	if rule.Errors == 0 {
		rule.Errors = 1
	}
	if rule.Failures == 0 {
		rule.Failures = 3
	}
	if rule.Recoveries == 0 {
		rule.Recoveries = 2
	}
	return rule
}

type deploymentApp struct {
	LogAlert       deploymentLogRule
	ID             string
	Image          string
	Tag            string
	Command        []string
	Nodes          []string
	Ports          []deploymentPort
	Mounts         []deploymentMount
	Files          map[string]string
	Replicas       int
	MaxReplicas    int
	Concurrency    int
	CPUMilli       int
	MemoryMiB      int
	Pinned         bool
	AutoRestart    bool
	EnvTemplate    bool
	HealthProtocol string
	HealthURL      string
	HealthPort     int
	StartTimeout   int
	DrainTimeout   int
	Callers        map[string]int
	runtimeEnv     *safe.SafeBuf
	Service        string
	Revision       string
}

type deploymentRelease struct {
	Started        time.Time
	ServiceConfig  string
	App            deploymentApp
	Nodes          []deploymentNode
	Previous       []deploymentNode
	Finished       int
	ScaleChangedAt int64
	DrainStartedAt int64
	LowSinceAt     int64
	Retired        []deploymentNode
	ScalePending   *deploymentNode
	ScaleRejected  string
	Error          string
	Done           bool
}

type deploymentState struct {
	RetiredTags    map[string]map[string]int64
	ResourcePolicy deploymentResourcePolicy
	ReleaseHistory map[string][]deploymentRelease
	ServiceRoots   map[string]string
	ServiceTokens  map[string]string
	Key            string
	Nodes          map[string]deploymentNode
	Apps           map[string]deploymentApp
	Releases       map[string]deploymentRelease
	Relations      map[string]map[string]int
}

var errDeploymentStateConflict = errors.New("deployment state changed, retry the request")

func (m *Manager) loadDeployments() (deploymentState, string, error) {
	return m.deploymentStateForRead(false)
}

// Only use this immutable projection for views that need no configuration files,
// rollout credentials or release history. Recheck the backing value on every call.
func (m *Manager) deploymentOverview() (deploymentState, string, error) {
	return m.deploymentStateForRead(true)
}

func (m *Manager) deploymentStateForRead(overview bool) (deploymentState, string, error) {
	state := deploymentState{Nodes: map[string]deploymentNode{}, Apps: map[string]deploymentApp{}, Releases: map[string]deploymentRelease{}}
	var raw string
	if m.rd != nil {
		result := m.rd.Do("GET", m.deploymentRedisKey("configuration"))
		if result.Error != nil {
			return state, "", result.Error
		}
		raw = result.String()
	} else {
		data, err := file.Read(filepath.Join(m.config.DataDir, "deployment", "config.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return state, "", err
		}
		raw = data
	}
	var digest [sha256.Size]byte
	if overview && m.rd != nil {
		digest = sha256.Sum256([]byte(raw))
		if cached := m.overview.Load(); cached != nil && cached.digest == digest {
			return cached.state, "", nil
		}
	}
	if raw != "" {
		var err error
		state, err = cast.FromJSON[deploymentState](raw)
		if err != nil {
			return state, raw, err
		}
	}
	if state.Nodes == nil {
		state.Nodes = make(map[string]deploymentNode)
	}
	if m.rd == nil && (state.Nodes[processNodeID].ID == "" || state.Nodes[processNodeID].localProcess()) {
		prev := state.Nodes[processNodeID]
		state.Nodes[processNodeID] = deploymentNode{ID: processNodeID, Name: "本机 · 原生进程", Address: "127.0.0.1:0", Fingerprint: "local-process", CPU: runtime.NumCPU(), MemoryKiB: localMemoryKiB(), CPUPercent: prev.CPUPercent, MemoryPercent: prev.MemoryPercent}
	}
	if state.Apps == nil {
		state.Apps = make(map[string]deploymentApp)
	}
	if state.Releases == nil {
		state.Releases = make(map[string]deploymentRelease)
	}
	if state.ReleaseHistory == nil {
		state.ReleaseHistory = make(map[string][]deploymentRelease)
	}
	if state.ServiceRoots == nil {
		state.ServiceRoots = make(map[string]string)
	}
	if state.ServiceTokens == nil {
		state.ServiceTokens = make(map[string]string)
	}
	if state.Relations == nil {
		state.Relations = make(map[string]map[string]int)
	}
	if overview {
		state = state.overview()
		if m.rd != nil {
			m.overview.Store(&deploymentOverviewCache{digest, state})
		}
		return state, "", nil
	}
	return state, raw, nil
}

const deploymentOwnedCAS = `
if redis.call('GET', KEYS[2]) ~= ARGV[3] then return -1 end
local current = redis.call('GET', KEYS[1]) or ''
if current ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[2])
return 1`

func (m *Manager) changeDeployments(change func(*deploymentState) error) error {
	return m.changeDeploymentsOwned("", change)
}

func (m *Manager) changeDeploymentsOwned(lease string, change func(*deploymentState) error) error {
	m.deploymentMu.Lock()
	defer m.deploymentMu.Unlock()
	for range 8 {
		state, previous, err := m.loadDeployments()
		if err != nil {
			return err
		}
		if err := change(&state); err != nil {
			return err
		}
		data, err := cast.ToJSONBytes(state)
		if err != nil {
			return err
		}
		if m.rd != nil {
			script := stateCAS
			args := []any{1, m.deploymentRedisKey("configuration"), previous, string(data)}
			if lease != "" {
				script = deploymentOwnedCAS
				args = []any{2, m.deploymentRedisKey("configuration"), m.deploymentRedisKey("rollout-lease"), previous, string(data), lease}
			}
			result := m.rd.Do("EVAL", append([]any{script}, args...)...)
			if result.Error != nil {
				return result.Error
			}
			if result.Int() == 1 {
				return nil
			}
			if result.Int() < 0 {
				return errors.New("deployment lease was lost")
			}
			continue
		}
		target := filepath.Join(m.config.DataDir, "deployment", "config.json")
		if err := file.Mkdir(filepath.Dir(target)); err != nil {
			return err
		}
		temp, err := os.CreateTemp(filepath.Dir(target), ".gateway-config-*")
		if err != nil {
			return err
		}
		defer file.Remove(temp.Name())
		_, err = temp.Write(data)
		closeErr := temp.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		return file.Move(temp.Name(), target)
	}
	return errDeploymentStateConflict
}

func (m *Manager) deploymentSyncKey() error {
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	if state.Key == "" {
		if err := m.changeDeployments(func(state *deploymentState) error {
			if state.Key == "" {
				secret := safe.MakeSafeToken(ed25519.SeedSize)
				defer safe.ZeroMemory(secret)
				key := ed25519.NewKeyFromSeed(secret)
				defer safe.ZeroMemory(key)
				keyValue, err := m.seal(key)
				if err != nil {
					return err
				}
				state.Key = keyValue
			}
			return nil
		}); err != nil {
			return err
		}
		state, _, err = m.loadDeployments()
		if err != nil {
			return err
		}
	}
	m.deploymentKeyMu.Lock()
	defer m.deploymentKeyMu.Unlock()
	if m.deploymentLocalKey == state.Key {
		if f, err := file.Open(filepath.Join(m.config.DataDir, ".ssh", "deployment_ed25519")); err == nil {
			return f.Close()
		}
	}
	if _, err := m.deploymentSigner(state); err != nil {
		return err
	}
	m.deploymentLocalKey = state.Key
	return nil
}

func (m *Manager) deploymentSigner(state deploymentState) (ssh.Signer, error) {
	raw, err := m.open(state.Key)
	if err != nil {
		return nil, err
	}
	defer safe.ZeroMemory(raw)
	if len(raw) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid deployment SSH key")
	}
	block, err := ssh.MarshalPrivateKey(ed25519.PrivateKey(raw), "gateway-deployment")
	if err != nil {
		return nil, err
	}
	defer safe.ZeroMemory(block.Bytes)
	dir := filepath.Join(m.config.DataDir, ".ssh")
	if err := file.Mkdir(dir); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return nil, err
	}
	destination := filepath.Join(dir, "deployment_ed25519")
	f, err := os.CreateTemp(dir, ".gateway-key-*")
	if err != nil {
		return nil, err
	}
	defer file.Remove(f.Name())
	writeErr := pem.Encode(f, block)
	closeErr := f.Close()
	if writeErr != nil {
		return nil, writeErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if err := file.Move(f.Name(), destination); err != nil {
		return nil, err
	}
	return ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]))
}

func deploymentNodeValid(n deploymentNode) bool {
	host, port, err := net.SplitHostPort(n.Address)
	p := cast.Int(port)
	ip := net.ParseIP(host)
	return deploymentNameValid(n.ID) && err == nil && ip != nil &&
		deploymentLANAddress(ip, nil) && p > 0 && p <= 65535 &&
		(n.Fingerprint == "" || strings.HasPrefix(n.Fingerprint, "SHA256:") && len(n.Fingerprint) == 50)
}

func deploymentInput[T any](w http.ResponseWriter, r *http.Request) (T, error) {
	var zero T
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		return zero, err
	}
	return cast.FromJSON[T](raw)
}

func (m *Manager) handleDeploymentAdmin(w http.ResponseWriter, r *http.Request) {
	var err error
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/deployment":
		var state deploymentState
		view := r.URL.Query().Get("view")
		if view == "nodes" || view == "cards" || view == "history" || r.URL.Query().Get("summary") == "1" && view == "" {
			state, _, err = m.deploymentOverview()
		} else {
			state, _, err = m.loadDeployments()
		}
		if err == nil {
			if view == "nodes" {
				writeJSON(w, 200, map[string]any{"nodes": state.Nodes})
				return
			}
			if view == "edit" {
				id := r.URL.Query().Get("id")
				app, ok := state.Apps[id]
				if !ok {
					http.Error(w, "application no longer exists", 404)
					return
				}
				release := state.Releases[id]
				release.ServiceConfig = ""
				writeJSON(w, 200, map[string]any{"app": deploymentEditorConfig(app), "release": release, "versions": deploymentVersions(state, id)})
				return
			}
			if view == "history" {
				history := map[string]deploymentInstanceHealth{}
				if snapshot := m.readDeploymentInstanceSnapshot(); snapshot != nil {
					for id, health := range snapshot.Apps {
						history[id] = deploymentInstanceHealth{Hours: health.Hours, Days: health.Days}
					}
					if h := snapshot.Collector; h != nil {
						settings, _, _ := m.loadLogCollector()
						if settings.Policy.Node != "" && h.Revision == settings.Policy.Node {
							name := "log-collector"
							if _, exists := history[name]; exists {
								name += " (internal)"
							}
							history[name] = deploymentInstanceHealth{Hours: h.Hours, Days: h.Days}
						}
					}
				}
				writeAdminView(w, r, map[string]any{"instanceMonitorHistory": history})
				return
			}
			settings, _, _ := m.loadLogCollector()
			var runtime collectorRuntime
			if settings.Policy.Node != "" {
				if view == "cards" {
					runtime = collectorRuntime{Node: settings.Policy.Node, State: "starting", History: m.collectorHealth(settings.Policy.Node)}
					if settings.Owner != "" && len(runtime.History) > 0 {
						runtime.State = "unavailable"
						if runtime.History[0].OK {
							runtime.State = "running"
						}
					}
				} else {
					runtime = m.logCollectorRuntime(r.Context(), state, settings)
				}
			}
			if view == "monitor" {
				health := map[string]deploymentInstanceHealth{}
				for id, result := range m.deploymentInstanceHealth() {
					if release := state.Releases[id]; release.Done && release.App.Revision == result.Revision {
						health[id] = result
					}
				}
				var history map[string]deploymentInstanceHealth
				if snapshot := m.readDeploymentInstanceSnapshot(); snapshot != nil {
					history = snapshot.Apps
					if settings.Policy.Node != "" && snapshot.Collector != nil && snapshot.Collector.Revision == settings.Policy.Node {
						history = make(map[string]deploymentInstanceHealth, len(snapshot.Apps)+1)
						for id, value := range snapshot.Apps {
							history[id] = value
						}
						name := "log-collector"
						if _, exists := history[name]; exists {
							name = "log-collector (internal)"
						}
						history[name] = *snapshot.Collector
					}
				}
				writeJSON(w, http.StatusOK, map[string]any{"collector": runtime, "instanceHealth": health, "instanceMonitorHistory": history})
				return
			}
			discovered := map[string][]RegistryNode{}
			var registryError string
			services, registryErr := m.registryView()
			if registryErr != nil {
				registryError = "Discover 状态暂不可用"
			}
			for _, service := range services {
				discovered[service.Name] = service.Nodes
			}
			if view == "cards" {
				writeAdminView(w, r, deploymentCards(state, m.deploymentInstanceHealth(), discovered, registryError, runtime))
				return
			}
			if r.URL.Query().Get("summary") == "1" {
				type serviceRef struct{ ID, Service string }
				apps := make(map[string]serviceRef, len(state.Apps))
				for id, app := range state.Apps {
					apps[id] = serviceRef{ID: app.ID, Service: app.Service}
				}
				writeJSON(w, http.StatusOK, map[string]any{"apps": apps, "nodes": state.Nodes, "discover": discovered, "collector": runtime})
				return
			}
			for id, release := range state.Releases {
				release.ServiceConfig = ""
				state.Releases[id] = release
			}
			versions := map[string][]map[string]any{}
			for id := range state.Releases {
				versions[id] = deploymentVersions(state, id)
			}
			editorApps := make(map[string]deploymentApp, len(state.Apps))
			for id, app := range state.Apps {
				editorApps[id] = deploymentEditorConfig(app)
			}
			writeJSON(w, http.StatusOK, map[string]any{"nodes": state.Nodes, "apps": editorApps, "versions": versions,
				"collector": runtime, "releases": state.Releases, "discover": discovered, "discoverError": registryError, "instanceHealth": m.deploymentInstanceHealth(), "relations": state.Relations})
			return
		}
	case r.Method == http.MethodPut && r.URL.Path == "/api/deployment/relations":
		var input struct {
			ID            string
			Callers       map[string]int
			ReferenceOnly bool
		}
		input, err = deploymentInput[struct {
			ID            string
			Callers       map[string]int
			ReferenceOnly bool
		}](w, r)
		if err == nil {
			if !deploymentNameValid(input.ID) {
				err = errors.New("invalid service name")
			}
			for caller, level := range input.Callers {
				if !deploymentNameValid(caller) || caller == input.ID || level < 1 {
					err = errors.New("invalid service caller")
					break
				}
			}
		}
		if err == nil {
			err = m.changeDeployments(func(state *deploymentState) error {
				if _, ok := state.Apps[input.ID]; ok && !input.ReferenceOnly {
					return errors.New("edit the managed application to change its callers")
				}
				state.Relations[input.ID] = input.Callers
				return nil
			})
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/deployment/nodes/install":
		var command string
		command, err = m.newDeploymentEnrollment(r.Header.Get("Origin"))
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]string{"install": command})
			return
		}
	case r.Method == http.MethodPut && r.URL.Path == "/api/deployment/nodes/name":
		var input struct{ ID, Name string }
		input, err = deploymentInput[struct{ ID, Name string }](w, r)
		if err == nil && (strings.TrimSpace(input.Name) == "" || len(input.Name) > 128) {
			err = errors.New("invalid node name")
		}
		if err == nil {
			err = m.changeDeployments(func(state *deploymentState) error {
				node, ok := state.Nodes[input.ID]
				if !ok {
					return errors.New("Docker node not found")
				}
				node.Name = strings.TrimSpace(input.Name)
				state.Nodes[input.ID] = node
				return nil
			})
		}
	case r.Method == http.MethodPut && r.URL.Path == "/api/deployment/nodes/capacity":
		type capacity struct {
			ID                        string
			CPUPercent, MemoryPercent int
		}
		input, decodeErr := deploymentInput[capacity](w, r)
		err = decodeErr
		if err == nil && (input.CPUPercent < 100 || input.CPUPercent > 500 || input.MemoryPercent < 100 || input.MemoryPercent > 200) {
			err = errors.New("CPU capacity must be 100–500% and memory capacity 100–200%")
		}
		if err == nil {
			err = m.changeDeployments(func(state *deploymentState) error {
				node, ok := state.Nodes[input.ID]
				if !ok {
					return errors.New("Docker node not found")
				}
				node.CPUPercent, node.MemoryPercent = input.CPUPercent, input.MemoryPercent
				state.Nodes[input.ID] = node
				return nil
			})
		}
	case r.Method == http.MethodDelete && r.URL.Path == "/api/deployment/nodes":
		id := r.URL.Query().Get("id")
		err = m.changeDeployments(func(state *deploymentState) error {
			if state.Nodes[id].localProcess() {
				return errors.New("built-in local node")
			}
			for _, release := range state.Releases {
				if release.ScalePending != nil && release.ScalePending.ID == id {
					return errors.New("a deployment is scheduled on the node")
				}
				for _, group := range [][]deploymentNode{release.Nodes, release.Previous, release.Retired} {
					for _, node := range group {
						if node.ID == id {
							return errors.New("remove deployed instances before deleting the node")
						}
					}
				}
			}
			for _, app := range state.Apps {
				for _, nodeID := range app.Nodes {
					if nodeID == id {
						return errors.New("remove node from the application before deleting it")
					}
				}
			}
			collector, _, err := m.loadLogCollector()
			if err != nil {
				return err
			}
			if collector.Owner == id || collector.Policy.Node == id {
				return errors.New("stop the log collector before removing its node")
			}
			delete(state.Nodes, id)
			return nil
		})
	case r.Method == http.MethodPut && r.URL.Path == "/api/deployment/nodes":
		var node deploymentNode
		node, err = deploymentInput[deploymentNode](w, r)
		if err == nil && (!deploymentNodeValid(node) || node.ID == processNodeID) {
			err = errors.New("node requires a LAN SSH address and a valid SHA256 host fingerprint if supplied")
		}
		if err == nil {
			var command string
			command, err = m.saveDeploymentNode(node)
			if err == nil {
				writeJSON(w, http.StatusOK, map[string]string{"install": command})
				return
			}
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/deployment/nodes/port":
		in, e := deploymentInput[struct {
			ID   string
			Port int
		}](w, r)
		if e != nil {
			err = e
			break
		}
		port, e := m.availableProcessPort(r.Context(), in.ID, in.Port)
		if e != nil {
			err = e
			break
		}
		writeJSON(w, http.StatusOK, map[string]int{"port": port})
		return
	case r.Method == http.MethodPost && r.URL.Path == "/api/deployment/nodes/check":
		var input struct{ ID string }
		input, err = deploymentInput[struct{ ID string }](w, r)
		if err == nil {
			err = m.checkDeploymentNode(r.Context(), input.ID)
		}
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]bool{"ready": true})
			return
		}
	case r.Method == http.MethodDelete && r.URL.Path == "/api/deployment/apps":
		err = m.deleteDeploymentApp(r.Context(), r.URL.Query())
	case r.Method == http.MethodPut && r.URL.Path == "/api/deployment/apps":
		var app deploymentApp
		app, err = deploymentInput[deploymentApp](w, r)
		if err == nil {
			err = app.validate()
		}
		if err == nil {
			err = m.changeDeployments(func(state *deploymentState) error {
				app, err := deploymentPreserveRegistryFile(state.Apps[app.ID], app)
				if err != nil {
					return err
				}
				app.Revision = ""
				state.Apps[app.ID] = app
				return nil
			})
		}
	case r.Method == http.MethodPost && r.URL.Path == "/api/deployment/publish":
		input, decodeErr := deploymentInput[deploymentPublishInput](w, r)
		err = decodeErr
		if err == nil {
			err = m.scheduleDeployment(input)
		}
	default:
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (m *Manager) saveDeploymentNode(node deploymentNode) (string, error) {
	adminAddress := m.config.DeploymentInstallURL
	if adminAddress == "" {
		listen := m.deploymentAdminAddr
		if listen == "" {
			listen = m.config.AdminListen
		}
		_, port, err := net.SplitHostPort(listen)
		if err != nil || port == "0" {
			return "", errors.New("set DeploymentInstallURL to the reachable Gateway management URL")
		}
		host := service.GetServerIp()
		if probe, err := net.DialTimeout("udp", node.Address, time.Second); err == nil {
			source, _, splitErr := net.SplitHostPort(probe.LocalAddr().String())
			_ = probe.Close()
			if splitErr == nil && deploymentLANAddress(net.ParseIP(source), nil) {
				host = source
			}
		}
		adminAddress = "http://" + net.JoinHostPort(host, port)
	}
	origin, err := url.Parse(adminAddress)
	if err != nil || origin.User != nil || origin.Host == "" || (origin.Path != "" && origin.Path != "/") ||
		(origin.Scheme != "http" && origin.Scheme != "https") || origin.RawQuery != "" || origin.Fragment != "" {
		return "", errors.New("invalid deployment install URL")
	}
	if err := m.deploymentSyncKey(); err != nil {
		return "", err
	}
	if err := m.changeDeployments(func(state *deploymentState) error {
		if existing, ok := state.Nodes[node.ID]; ok {
			node.CPUPercent, node.MemoryPercent = existing.CPUPercent, existing.MemoryPercent
		}
		state.Nodes[node.ID] = node
		return nil
	}); err != nil {
		return "", err
	}
	tokenBytes := safe.MakeSafeToken(32)
	defer safe.ZeroMemory(tokenBytes)
	token := hex.EncodeToString(tokenBytes)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	if m.rd != nil {
		if err := m.rd.Do("SET", m.deploymentRedisKey("install:"+digest), node.ID, "EX", 900).Error; err != nil {
			return "", err
		}
	} else {
		m.deploymentTokens.Store(digest, time.Now().Add(15*time.Minute))
	}
	origin.Path = deploymentInstallRoute + token
	return "curl -fsSL " + deploymentQuote(origin.String()) + " | sudo sh", nil
}

func (m *Manager) handleDeploymentInstall(w http.ResponseWriter, r *http.Request) {
	if token, ok := strings.CutPrefix(r.URL.Path, deploymentEnrollmentRoute); ok && deploymentDigestValid(token) {
		m.handleDeploymentEnrollment(w, r, token)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, deploymentInstallRoute)
	if r.Method != http.MethodGet || !deploymentDigestValid(token) {
		http.NotFound(w, r)
		return
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(token)))
	var valid bool
	if m.rd != nil {
		valid = m.rd.Do("EVAL", `if redis.call('DEL',KEYS[1]) == 1 then return 1 end return 0`, 1, m.deploymentRedisKey("install:"+digest)).Bool()
	} else if expires, ok := m.deploymentTokens.LoadAndDelete(digest); ok {
		valid = time.Now().Before(expires.(time.Time))
	}
	if !valid {
		http.NotFound(w, r)
		return
	}
	state, _, err := m.loadDeployments()
	if err != nil {
		http.Error(w, "deployment key unavailable", 503)
		return
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		http.Error(w, "deployment key unavailable", 503)
		return
	}
	key := string(bytes.TrimSpace(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writeDeploymentInstaller(w, key)
}

func writeDeploymentInstaller(w io.Writer, key string) {
	zone, _ := gatewayLogTimezone()
	if zone == ":/etc/localtime" {
		zone = ""
	}
	_, _ = fmt.Fprintf(w, deploymentInstaller, deploymentQuote(zone), deploymentQuote("restrict "+key))
}

const deploymentInstaller = `#!/bin/sh
set -eu
. /etc/os-release
case "$ID" in
  ubuntu|debian) ;;
  *) echo "Ubuntu or Debian is required" >&2; exit 1 ;;
esac
zone=%s
if [ -n "$zone" ]; then
  test -f "/usr/share/zoneinfo/$zone" || { apt-get update && apt-get install -y tzdata; }
  timedatectl set-timezone "$zone"
fi
command -v sshd >/dev/null || { apt-get update && apt-get install -y openssh-server; }
command -v docker >/dev/null || { apt-get update && apt-get install -y docker.io; }
getent group docker >/dev/null || groupadd --system docker
id docker >/dev/null 2>&1 || useradd --system --gid docker --create-home --shell /bin/sh docker
usermod -aG docker docker
command -v python3 >/dev/null || { apt-get update && apt-get install -y python3; }
loginctl enable-linger docker
systemctl start "user@$(id -u docker).service"
home="$(getent passwd docker | cut -d: -f6)"
group="$(id -gn docker)"
install -d -m 700 -o docker -g "$group" "$home/.ssh"
keys="$home/.ssh/authorized_keys"
entry=%s
touch "$keys"
grep -Fxq "$entry" "$keys" || echo "$entry" >> "$keys"
chown docker:"$group" "$keys"
chmod 600 "$keys"
ssh-keygen -A
systemctl enable --now docker ssh
ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
runuser -u docker -- docker info --format '{{.ServerVersion}}'
`

func deploymentQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func (m *Manager) checkDeploymentNode(ctx context.Context, id string) error {
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	node, ok := state.Nodes[id]
	if !ok || node.Fingerprint == "" {
		return errors.New("verify the Docker node SSH fingerprint first")
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if node.localProcess() {
		return nil
	}
	client, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	return deploymentExec(client, nil, "sh", "-c", `docker info >/dev/null 2>&1 || { export XDG_RUNTIME_DIR="/run/user/$(id -u)"; systemctl --user show-environment >/dev/null; }`)
}

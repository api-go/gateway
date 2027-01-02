package gateway

import (
	"context"
	"net"
	"net/http"
	"sort"
	"sync/atomic"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/discover"
	"github.com/api-go/gateway/core/internal/health"
)

const (
	deploymentScaleCooldown = 20 * time.Second
	deploymentScaleQuiet    = time.Minute
)

type deploymentRoutingKey struct{}

type deploymentRouting struct {
	Services map[string]map[string]bool
	Drains   map[string]string
}

type deploymentLoad struct {
	active atomic.Int64
	peak   atomic.Int64
}

type deploymentTrafficSample struct {
	InstanceIdentity   bool
	At                 int64
	Load               map[string]int
	Active             map[string]int
	Drains             map[string]string
	Requests           map[string]deploymentRequestWindow
	RolloutDrain       bool
	EnvironmentRollout bool
	DefaultFileLogs    bool
}

func deploymentNodeHost(node deploymentNode) string {
	host, _, _ := net.SplitHostPort(node.Address)
	return host
}

func deploymentRouteTarget(node deploymentNode) string {
	if node.Endpoint != "" {
		return node.Endpoint
	}
	return deploymentNodeHost(node)
}

func (m *Manager) trackDeploymentLoad(key string, request *http.Request) {
	value, _ := m.deploymentTraffic.LoadOrStore(key, new(deploymentLoad))
	load := value.(*deploymentLoad)
	active := load.active.Add(1)
	for peak := load.peak.Load(); peak < active && !load.peak.CompareAndSwap(peak, active); peak = load.peak.Load() {
	}
	context.AfterFunc(request.Context(), func() { load.active.Add(-1) })
}

func deploymentBaseApp(service string) string {
	if app, _, ok := discover.ParseTarget(service); ok {
		return app
	}
	return service
}
func (m *Manager) deploymentTrafficNodes(service string, nodes []*discover.NodeInfo) []*discover.NodeInfo {
	routing := m.deploymentRouting.Load()
	if routing == nil {
		return nodes
	}
	assigned, ok := routing.Services[service]
	if !ok || assigned == nil {
		return nodes
	}
	allowed := make([]*discover.NodeInfo, 0, len(nodes))
	for _, node := range nodes {
		primary := node.PrimaryAddr()
		host, _, _ := net.SplitHostPort(primary)
		if assigned[host] || assigned[primary] {
			allowed = append(allowed, node)
		}
	}
	return allowed
}

func (m *Manager) trackDeploymentSelection(service string, node *discover.NodeInfo, request *http.Request) bool {
	routing := m.deploymentRouting.Load()
	if node == nil || routing == nil {
		return false
	}
	if _, ok := routing.Services[service]; ok {
		host, _, _ := net.SplitHostPort(node.PrimaryAddr())
		m.trackDeploymentLoad(service, request)
		m.trackDeploymentLoad(service+"@"+host, request)
		m.trackDeploymentLoad(service+"@"+node.PrimaryAddr(), request)
		return true
	}
	return false
}

func (m *Manager) sampleDeploymentTraffic(_ context.Context) error {
	now := time.Now().UnixNano()
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	instanceHealth := m.deploymentInstanceHealth()
	routing := &deploymentRouting{Services: make(map[string]map[string]bool), Drains: make(map[string]string)}
	for _, release := range state.Releases {
		app := release.App
		service := app.Service
		if service == "" {
			service = app.ID
		}
		if app.MaxReplicas <= app.Replicas && release.DrainStartedAt == 0 && (app.Service == "" || release.App.Revision == "") {
			if _, exists := routing.Services[service]; !exists {
				routing.Services[service] = nil
			}
			continue
		}
		assigned := make(map[string]bool)
		for index, node := range release.Nodes {
			if release.Done || index < release.Finished {
				target := deploymentRouteTarget(node)
				if health := instanceHealth[app.ID]; node.Endpoint == "" && node.InstanceID != "" && app.discoverHealth() && health.Revision == app.Revision {
					for _, check := range health.Checks {
						host, _, _ := net.SplitHostPort(check.Address)
						if check.OK && check.InstanceID == node.InstanceID && host == deploymentNodeHost(node) {
							target = check.Address
							break
						}
					}
				}
				assigned[target] = true
			}
		}
		// During an explicit publication the previous instances continue serving.
		for _, node := range release.Previous {
			host := deploymentRouteTarget(node)
			if release.DrainStartedAt == 0 {
				assigned[host] = true
			} else if !assigned[host] {
				routing.Drains[service+"@"+host] = app.Revision
			}
		}
		for _, node := range release.Retired {
			host := deploymentRouteTarget(node)
			delete(assigned, host)
			routing.Drains[app.Service+"@"+host] = release.App.Revision
		}
		routing.Services[service] = assigned
	}
	m.deploymentTrafficMu.Lock()
	m.deploymentRouting.Store(routing)
	sample := m.captureDeploymentTraffic(now)
	m.deploymentTrafficMu.Unlock()
	if m.rd == nil {
		m.deploymentLocalTraffic.Store(&sample)
		return nil
	}
	data, err := cast.ToJSONBytes(sample)
	if err != nil {
		return err
	}
	return m.rd.Do("SET", m.deploymentRedisKey("traffic:"+m.config.NodeID), string(data), "EX", 20).Error
}

func (m *Manager) captureDeploymentTraffic(now int64) deploymentTrafficSample {
	sample := deploymentTrafficSample{At: now, InstanceIdentity: true, RolloutDrain: true, EnvironmentRollout: true, DefaultFileLogs: true, Load: make(map[string]int), Active: make(map[string]int)}
	if routing := m.deploymentRouting.Load(); routing != nil {
		sample.Drains = routing.Drains
	}
	m.deploymentTraffic.Range(func(key, value any) bool {
		load := value.(*deploymentLoad)
		active := load.active.Load()
		sample.Active[key.(string)] = int(active)
		sample.Load[key.(string)] = int(max(active, load.peak.Swap(0)))
		return true
	})
	m.deploymentRequestsMu.Lock()
	sample.Requests = m.deploymentRequests
	m.deploymentRequests = nil
	m.deploymentRequestsMu.Unlock()
	return sample
}

func (m *Manager) deploymentScaleSamples() ([]deploymentTrafficSample, bool) {
	if m.rd == nil {
		if sample := m.deploymentLocalTraffic.Load(); sample != nil {
			return []deploymentTrafficSample{*sample}, true
		}
		return nil, false
	}
	members := m.rd.Do("SMEMBERS", m.deploymentRedisKey("members"))
	if members.Error != nil {
		return nil, false
	}
	var samples []deploymentTrafficSample
	for _, id := range members.Strings() {
		peer := m.rd.Do("EXISTS", m.deploymentRedisKey("peer:"+id))
		if peer.Error != nil {
			return nil, false
		}
		if !peer.Bool() {
			continue
		}
		value := m.rd.Do("GET", m.deploymentRedisKey("traffic:"+id))
		sample, err := cast.FromJSON[deploymentTrafficSample](value.String())
		if value.Error != nil || err != nil || time.Since(time.Unix(0, sample.At)) > 12*time.Second {
			return nil, false
		}
		samples = append(samples, sample)
	}
	return samples, len(samples) > 0
}

func deploymentHasCapacity(state deploymentState, app deploymentApp, node deploymentNode) bool {
	return deploymentHasSlots(state, app, node, 1)
}

func deploymentHasSlots(state deploymentState, app deploymentApp, node deploymentNode, copies int) bool {
	cpu, memory := app.CPUMilli*copies, app.MemoryMiB*copies
	for id, release := range state.Releases {
		if id == app.ID {
			continue
		}
		var pending []deploymentNode
		if release.ScalePending != nil {
			pending = append(pending, *release.ScalePending)
		}
		seen := map[string]bool{}
		for _, group := range [][]deploymentNode{release.Nodes, release.Previous, release.Retired, pending} {
			for _, assigned := range group {
				if assigned.Address != node.Address || seen[assigned.InstanceID] {
					continue
				}
				seen[assigned.InstanceID] = true
				cpu += release.App.CPUMilli
				memory += release.App.MemoryMiB
			}
		}
	}
	cpuPercent, memoryPercent := node.CPUPercent, node.MemoryPercent
	if cpuPercent == 0 {
		cpuPercent = 150
	}
	if memoryPercent == 0 {
		memoryPercent = 100
	}
	return (cpu == 0 || int64(cpu) <= int64(node.CPU)*int64(cpuPercent)*10) &&
		(memory == 0 || int64(memory)*1024 <= node.MemoryKiB*int64(memoryPercent)/100)
}

func deploymentDesired(app deploymentApp, healthy, concurrent int, quiet time.Duration) int {
	if app.Concurrency == 0 {
		return healthy
	}
	target := (concurrent + app.Concurrency - 1) / app.Concurrency
	if target > healthy {
		return min(app.MaxReplicas, max(app.Replicas, target))
	}
	if quiet >= deploymentScaleQuiet && healthy > app.Replicas && target < healthy {
		return healthy - 1
	}
	return healthy
}

func (m *Manager) deploymentHealthy(ctx context.Context, app deploymentApp, node deploymentNode, entries []RegistryNode) bool {
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	for _, entry := range entries {
		host, port, err := net.SplitHostPort(entry.Address)
		if err != nil || host != deploymentNodeHost(node) || !entry.Alive || (node.Endpoint != "" && entry.Address != node.Endpoint) {
			continue
		}
		probe := app
		if app.discoverHealth() {
			probe.HealthPort = cast.Int(port)
		}
		address, err := probe.healthAddress(node)
		if err != nil {
			continue
		}
		if app.HealthProtocol == "tcp" {
			return health.TCP(ctx, address, 2*time.Second)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			continue
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				return true
			}
		}
	}
	return false
}

func (m *Manager) reconcileDeploymentScale(ctx context.Context, state deploymentState) error {
	var ids []string
	for id, release := range state.Releases {
		if release.Done && release.App.MaxReplicas > release.App.Replicas {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	registry, err := m.RegistryServices()
	if err != nil {
		return err
	}
	samples, complete := m.deploymentScaleSamples()
	sort.Strings(ids)
	for _, id := range ids {
		release := state.Releases[id]
		if err := m.scaleDeployment(ctx, state, release, registry, samples, complete); err != nil {
			return err
		}
		// Refresh reservations before considering another application.
		state, _, err = m.loadDeployments()
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) scaleDeployment(ctx context.Context, state deploymentState, release deploymentRelease, registry []RegisteredService, samples []deploymentTrafficSample, complete bool) error {
	app := release.App
	now := time.Now()
	if now.Sub(time.Unix(release.ScaleChangedAt, 0)) < deploymentScaleCooldown {
		return nil
	}
	var entries []RegistryNode
	for _, entry := range registry {
		if entry.Name == app.Service {
			entries = entry.Nodes
			break
		}
	}
	healthy := make(map[string]bool)
	for _, node := range release.Nodes {
		healthy[node.Address] = m.deploymentHealthy(ctx, app, node, entries)
	}
	count := 0
	for _, alive := range healthy {
		if alive {
			count++
		}
	}
	load := 0
	for _, sample := range samples {
		load += sample.Load[app.Service]
	}
	save := func() error {
		return m.changeDeploymentsOwned(m.deploymentLeaseID, func(latest *deploymentState) error {
			current := latest.Releases[app.ID]
			if ctx.Err() != nil || !current.Done || current.App.Revision != app.Revision {
				return errDeploymentStateConflict
			}
			latest.Releases[app.ID] = release
			return nil
		})
	}
	previousLow := release.LowSinceAt
	if complete && count == len(release.Nodes) && count > app.Replicas && load <= (count-1)*app.Concurrency/2 {
		if release.LowSinceAt == 0 {
			release.LowSinceAt = now.Unix()
		}
	} else {
		release.LowSinceAt = 0
	}
	var quiet time.Duration
	if release.LowSinceAt != 0 {
		quiet = now.Sub(time.Unix(release.LowSinceAt, 0))
	}
	desired := max(app.Replicas, deploymentDesired(app, count, load, quiet))
	if release.ScalePending != nil {
		if err := m.startDeploymentCapacity(ctx, state, &release, healthy); err != nil {
			return err
		}
		return save()
	}
	if desired > count && (count < app.Replicas || complete) {
		if node := chooseDeploymentCapacity(state, &release, healthy); node != nil {
			release.ScalePending = node
			return save()
		}
	}
	if desired < count {
		last := len(release.Nodes) - 1
		release.Retired = append(release.Retired, release.Nodes[last])
		release.Nodes = release.Nodes[:last]
		release.ScaleChangedAt, release.LowSinceAt = now.Unix(), 0
		release.Finished = len(release.Nodes)
		return save()
	}
	for i, node := range release.Retired {
		if !complete {
			break
		}
		drained := true
		for _, sample := range samples {
			key := app.Service + "@" + deploymentRouteTarget(node)
			if sample.Drains[key] != app.Revision || sample.Active[key] != 0 {
				drained = false
				break
			}
		}
		if !drained {
			continue
		}
		signer, err := m.deploymentSigner(state)
		if err != nil {
			return err
		}
		if err := m.stopDrainedDeployment(ctx, signer, app, node); err != nil {
			continue
		}
		registered := false
		for _, entry := range entries {
			host, _, _ := net.SplitHostPort(entry.Address)
			if entry.Alive && host == deploymentNodeHost(node) && (node.Endpoint == "" || node.Endpoint == entry.Address) {
				registered = true
				break
			}
		}
		if registered {
			continue
		}
		release.Retired = append(release.Retired[:i], release.Retired[i+1:]...)
		return save()
	}
	if previousLow != release.LowSinceAt {
		return save()
	}
	return nil
}

func chooseDeploymentCapacity(state deploymentState, release *deploymentRelease, healthy map[string]bool) *deploymentNode {
	app := release.App
	allowed := make(map[string]bool)
	for _, id := range app.Nodes {
		allowed[id] = true
	}
	retired := make(map[string]bool)
	for _, node := range release.Retired {
		retired[node.Address] = true
	}
	var candidates []deploymentNode
	for id, node := range state.Nodes {
		if node.localProcess() || healthy[node.Address] || retired[node.Address] || node.Fingerprint == "" ||
			(len(allowed) > 0 && !allowed[id]) || !deploymentHasCapacity(state, app, node) {
			continue
		}
		candidates = append(candidates, node)
	}
	sort.Slice(candidates, func(i, j int) bool {
		leftRejected := candidates[i].Address == release.ScaleRejected
		rightRejected := candidates[j].Address == release.ScaleRejected
		if leftRejected != rightRejected {
			return !leftRejected
		}
		_, left := healthy[candidates[i].Address]
		_, right := healthy[candidates[j].Address]
		if left != right {
			return !left
		}
		return candidates[i].ID < candidates[j].ID
	})
	if len(candidates) == 0 {
		return nil
	}
	return &candidates[0]
}

func (m *Manager) startDeploymentCapacity(ctx context.Context, state deploymentState, release *deploymentRelease, healthy map[string]bool) error {
	app := release.App
	node := *release.ScalePending
	if app.Tag != "" {
		ready, err := m.deploymentReadyForRollout(app)
		if err != nil || !ready {
			return err
		}
	}
	runtimeApp, err := m.deploymentRuntimeApp(*release)
	if err != nil {
		return err
	}
	if runtimeApp.runtimeEnv != nil {
		defer runtimeApp.runtimeEnv.Close()
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	release.ScalePending = nil
	release.ScaleChangedAt, release.LowSinceAt = time.Now().Unix(), 0
	if err := m.rolloutDeploymentNode(ctx, signer, runtimeApp, &node); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Try the remaining nodes on subsequent passes before revisiting this one.
		release.ScaleRejected = node.Address
		return nil
	}
	release.ScaleRejected = ""
	if _, assigned := healthy[node.Address]; !assigned {
		for i, old := range release.Nodes {
			if !healthy[old.Address] {
				release.Retired = append(release.Retired, old)
				release.Nodes = append(release.Nodes[:i], release.Nodes[i+1:]...)
				break
			}
		}
		release.Nodes = append(release.Nodes, node)
	}
	release.Finished = len(release.Nodes)
	return nil
}

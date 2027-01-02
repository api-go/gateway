package gateway

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/discover"
	"github.com/api-go/gateway/core/internal/health"
)

type deploymentMonitorPoint struct {
	Time time.Time
	OK   bool
}

func deploymentHostServices(host *Host) map[string]bool {
	services := map[string]bool{}
	for _, proxy := range host.Proxies {
		target := proxy.To
		if target == "" {
			target = proxy.ToApp
		}
		if strings.Contains(target, "://") {
			continue
		}
		target, _, _ = strings.Cut(target, "/")
		if name, _, ok := discover.ParseTarget(target); ok {
			services[name] = true
		}
	}
	return services
}

type deploymentInstanceCheck struct {
	InstanceID string
	Address    string
	Status     int
	DurationMS int64
	OK         bool
	Error      string
}

type deploymentInstanceRound struct {
	UnixMS   int64
	Expected int
	Checks   []deploymentInstanceCheck
}

type deploymentInstanceHealth struct {
	Revision string
	Expected int
	Checks   []deploymentInstanceCheck
	Recent   []deploymentInstanceRound
	Hours    []MonitorBucket
	Days     []MonitorBucket
}

type deploymentInstanceSnapshot struct {
	At        time.Time
	Apps      map[string]deploymentInstanceHealth
	Collector *deploymentInstanceHealth
}

func (m *Manager) runDeploymentInstanceMonitor(ctx context.Context) error {
	return m.checkDeploymentInstances(ctx, false)
}

func (m *Manager) refreshDeploymentInstanceEndpoints(ctx context.Context) error {
	return m.checkDeploymentInstances(ctx, true)
}

func (m *Manager) checkDeploymentInstances(ctx context.Context, endpointsOnly bool) error {
	return m.withDeploymentLease(ctx, "instance-monitor-lease", func(ctx context.Context) error {
		state, _, err := m.loadDeployments()
		if err != nil {
			return err
		}
		registry, err := m.RegistryServices()
		if err != nil {
			return err
		}
		registered := make(map[string][]RegistryNode, len(registry))
		for _, service := range registry {
			registered[service.Name] = service.Nodes
		}
		type probe struct {
			url   string
			tcp   bool
			check *deploymentInstanceCheck
		}
		var probes []probe
		result := deploymentInstanceSnapshot{Apps: make(map[string]deploymentInstanceHealth)}
		for id, release := range state.Releases {
			if !release.Done || release.Error != "" || len(release.Nodes) == 0 {
				continue
			}
			app := release.App
			if endpointsOnly && !app.discoverHealth() {
				continue
			}
			knownEndpoints := make(map[string]bool, len(release.Nodes))
			for _, node := range release.Nodes {
				knownEndpoints[node.Endpoint] = true
			}
			urls := map[string]string{}
			for _, node := range release.Nodes {
				if !app.discoverHealth() {
					if target, err := app.healthAddress(node); err == nil {
						urls[target] = target
					}
					continue
				}
				for _, instance := range registered[app.Service] {
					if endpointsOnly && (!instance.Alive || knownEndpoints[instance.Address]) {
						continue
					}
					host, port, err := net.SplitHostPort(instance.Address)
					if err != nil || host != deploymentNodeHost(node) {
						continue
					}
					target := ""
					if instance.Alive {
						check := app
						check.HealthPort = cast.Int(port)
						target, _ = check.healthAddress(node)
					}
					urls[instance.Address] = target
				}
			}
			if endpointsOnly && len(urls) == 0 {
				continue
			}
			checks := make([]deploymentInstanceCheck, len(urls))
			i := 0
			for address, target := range urls {
				checks[i].Address = address
				if target == "" {
					checks[i].Error = "实例离线或探测地址不可用"
				}
				if target != "" {
					job := probe{url: target, check: &checks[i], tcp: app.HealthProtocol == "tcp"}
					probes = append(probes, job)
				}
				i++
			}
			result.Apps[id] = deploymentInstanceHealth{Revision: app.Revision, Expected: len(release.Nodes), Checks: checks}
		}
		// The internal collector has no release or Discover registration. Probe
		// its assigned node with the same workers without publishing an endpoint.
		if !endpointsOnly {
			settings, _, err := m.loadLogCollector()
			if err == nil && settings.Policy.Node != "" {
				id := settings.Policy.Node
				health := &deploymentInstanceHealth{Revision: id, Expected: 1}
				result.Collector = health
				if node, ok := state.Nodes[id]; ok && settings.Owner != "" {
					url := logCollectorURL(node) + "/healthz"
					health.Checks = []deploymentInstanceCheck{{Address: url}}
					probes = append(probes, probe{url: url, check: &health.Checks[0]})
				}
			}
		}
		client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		var workers sync.WaitGroup
		jobs := make(chan probe)
		for range min(8, len(probes)) {
			workers.Go(func() {
				for job := range jobs {
					if job.tcp {
						started := time.Now()
						job.check.OK = health.TCP(ctx, job.url, 2*time.Second)
						if !job.check.OK {
							job.check.Error = "TCP 连接失败"
						}
						job.check.DurationMS = time.Since(started).Milliseconds()
						continue
					}
					request, err := http.NewRequestWithContext(ctx, http.MethodGet, job.url, nil)
					if err != nil {
						job.check.Error = "探测地址无效"
						continue
					}
					request.Header.Set("X-Gateway-Instance-Probe", "1")
					started := time.Now()
					response, err := client.Do(request)
					job.check.DurationMS = time.Since(started).Milliseconds()
					if err != nil {
						job.check.Error = "HTTP 连接失败"
						if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
							job.check.Error = "HTTP 探测超时"
						}
					} else {
						_ = response.Body.Close()
						job.check.InstanceID = response.Header.Get("X-Gateway-Instance")
						job.check.Status = response.StatusCode
						job.check.OK = response.StatusCode >= 200 && response.StatusCode < 300
					}
				}
			})
		}
		for _, job := range probes {
			if ctx.Err() != nil {
				break
			}
			jobs <- job
		}
		close(jobs)
		workers.Wait()
		for id, app := range result.Apps {
			release := state.Releases[id]
			if release.App.discoverHealth() {
				instances := make(map[string]bool, len(release.Nodes))
				addresses := make(map[string]bool, len(release.Nodes))
				for _, node := range release.Nodes {
					if node.InstanceID != "" {
						instances[node.InstanceID] = true
						addresses[node.Endpoint] = true
					}
				}
				if len(instances) == len(release.Nodes) {
					app.Checks = slices.DeleteFunc(app.Checks, func(check deploymentInstanceCheck) bool {
						if check.OK {
							return !instances[check.InstanceID]
						}
						return !addresses[check.Address]
					})
				}
			}
			slices.SortFunc(app.Checks, func(a, b deploymentInstanceCheck) int { return strings.Compare(a.Address, b.Address) })
			result.Apps[id] = app
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(result.Apps) > 0 {
			if err := m.recordDeploymentInstanceEndpoints(result.Apps); err != nil {
				return err
			}
		}
		if endpointsOnly {
			return nil
		}
		result.At = time.Now()
		previous := m.readDeploymentInstanceSnapshot()
		for id, health := range result.Apps {
			var prior deploymentInstanceHealth
			if previous != nil {
				prior = previous.Apps[id]
			}
			health.appendRound(prior, result.At)
			result.Apps[id] = health
		}
		if health := result.Collector; health != nil {
			var prior deploymentInstanceHealth
			if previous != nil && previous.Collector != nil && previous.Collector.Revision == health.Revision {
				prior = *previous.Collector
			}
			health.appendRound(prior, result.At)
			m.saveCollectorHealth(*health)
		}

		if m.rd == nil {
			m.deploymentLocalInstanceHealth.Store(&result)
			return nil
		}
		raw, err := cast.ToJSONBytes(result)
		if err != nil {
			return err
		}
		return m.rd.Do("SET", m.deploymentRedisKey("instance-health"), raw, "EX", 32*24*3600).Error
	})
}

// Keep the last verified endpoint with each placement so a later release can
// drain the actual port even after Docker restarted the instance.
func (m *Manager) recordDeploymentInstanceEndpoints(health map[string]deploymentInstanceHealth) error {
	apply := func(state *deploymentState) bool {
		changed := false
		for id, app := range health {
			release := state.Releases[id]
			if !release.Done || release.App.Revision != app.Revision || !release.App.discoverHealth() {
				continue
			}
			releaseChanged := false
			for i := range release.Nodes {
				node := &release.Nodes[i]
				if node.InstanceID == "" {
					continue
				}
				for _, check := range app.Checks {
					host, _, _ := net.SplitHostPort(check.Address)
					if check.OK && check.InstanceID == node.InstanceID && host == deploymentNodeHost(*node) && check.Address != node.Endpoint {
						node.Endpoint = check.Address
						releaseChanged = true
						break
					}
				}
			}
			if releaseChanged {
				state.Releases[id] = release
				changed = true
			}
		}
		return changed
	}
	state, _, err := m.loadDeployments()
	if err != nil || !apply(&state) {
		return err
	}
	return m.changeDeployments(func(latest *deploymentState) error {
		apply(latest)
		return nil
	})
}

func (m *Manager) readDeploymentInstanceSnapshot() *deploymentInstanceSnapshot {
	snapshot := m.deploymentLocalInstanceHealth.Load()
	if m.rd != nil {
		raw := m.rd.Do("GET", m.deploymentRedisKey("instance-health"))
		if raw.Error != nil || raw.String() == "" {
			return nil
		}
		decoded, err := cast.FromJSON[deploymentInstanceSnapshot](raw.String())
		if err != nil {
			return nil
		}
		snapshot = &decoded
	}
	return snapshot
}

func (m *Manager) deploymentInstanceHealth() map[string]deploymentInstanceHealth {
	snapshot := m.readDeploymentInstanceSnapshot()
	if snapshot == nil || time.Since(snapshot.At) > 2*time.Minute {
		return nil
	}
	return snapshot.Apps
}

func (health *deploymentInstanceHealth) appendRound(prior deploymentInstanceHealth, now time.Time) {
	if prior.Revision == health.Revision {
		health.Recent = append(health.Recent, prior.Recent[max(0, len(prior.Recent)-4):]...)
	}
	round := deploymentInstanceRound{UnixMS: now.UnixMilli(), Expected: health.Expected, Checks: health.Checks}
	health.Recent = append(health.Recent, round)
	health.Hours, health.Days = prior.Hours, prior.Days
	if len(health.Hours) == 0 && len(health.Days) == 0 {
		for _, old := range prior.Recent {
			health.addMonitorRound(old, now)
		}
	}
	health.addMonitorRound(round, now)
}

func (health *deploymentInstanceHealth) addMonitorRound(round deploymentInstanceRound, now time.Time) {
	stamp := time.UnixMilli(round.UnixMS).In(time.Local)
	if stamp.Before(now.AddDate(0, 0, -30)) || stamp.After(now) {
		return
	}
	hour := stamp.Add(-time.Duration(stamp.Minute())*time.Minute - time.Duration(stamp.Second())*time.Second - time.Duration(stamp.Nanosecond()))
	day := time.Date(stamp.Year(), stamp.Month(), stamp.Day(), 0, 0, 0, 0, stamp.Location())
	healthy, duration := 0, int64(0)
	for _, check := range round.Checks {
		duration += check.DurationMS
		if check.OK {
			healthy++
		}
	}
	status := "bad"
	if healthy > 0 {
		status = "warn"
	}
	if healthy == round.Expected && round.Expected > 0 {
		status = "good"
	}
	add := func(buckets []MonitorBucket, period, cutoff time.Time) []MonitorBucket {
		buckets = slices.DeleteFunc(buckets, func(b MonitorBucket) bool { return b.Time.Before(cutoff) })
		if period.Before(cutoff) {
			return buckets
		}
		i := slices.IndexFunc(buckets, func(b MonitorBucket) bool { return b.Time.Equal(period) })
		if i < 0 {
			i = len(buckets)
			buckets = append(buckets, MonitorBucket{Time: period, UnixMS: period.UnixMilli()})
		}
		bucket := &buckets[i]
		bucket.Checks += round.Expected
		bucket.Successes += min(healthy, round.Expected)
		bucket.DurationTotalMS += duration
		bucket.States = append(bucket.States, status)
		bucket.States = bucket.States[max(0, len(bucket.States)-5):]
		bucket.Instances = &round
		return buckets
	}
	localNow := now.In(time.Local)
	currentHour := localNow.Add(-time.Duration(localNow.Minute())*time.Minute - time.Duration(localNow.Second())*time.Second - time.Duration(localNow.Nanosecond()))
	health.Hours = add(health.Hours, hour, currentHour.Add(-23*time.Hour))
	health.Days = add(health.Days, day, time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -29))
}

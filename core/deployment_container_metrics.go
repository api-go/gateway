package gateway

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/api-go/cast"
)

const deploymentContainerCommands = `
ids=$(docker ps -aq --filter label=gateway.app | head -100)
if [ -n "$ids" ]; then
 docker inspect --format '{{index .Config.Labels "gateway.app"}} {{.Name}} {{.Id}} {{.State.Pid}} {{.RestartCount}} {{.State.OOMKilled}} {{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.NetworkMode}}' $ids |
 while read -r app name id pid restarts oom cpu memory net; do
  case "$name" in *-previous) continue;; esac
  group=''
  if [ "$pid" -gt 0 ]; then group=$(awk -F: '$1=="0" {print $3}' "/proc/$pid/cgroup" 2>/dev/null || true); fi
  throttles=-1; oom_count=-1
  if [ -n "$group" ] && [ "$group" != / ]; then
   throttles=$(awk '$1=="nr_throttled" {print $2}' "/sys/fs/cgroup$group/cpu.stat" 2>/dev/null || true)
   oom_count=$(awk '$1=="oom_kill" {print $2}' "/sys/fs/cgroup$group/memory.events" 2>/dev/null || true)
  fi
  printf 'container %s %s %s %s %s %s %s %s %s\n' "$app" "$id" "$pid" "$restarts" "$oom" "$cpu" "$memory" "$net" "${throttles:--1}"
  printf 'container-oom %s %s\n' "$id" "${oom_count:--1}"
 done
 timeout 4 docker stats --no-stream --no-trunc --format 'container-stats {{json .}}' $ids 2>/dev/null || true
fi
`

type deploymentContainerMetrics struct {
	App, ID               string
	Running, OOMKilled    bool
	RestartCount          int
	CPUQuota, MemoryLimit float64
	CPUPercent            *float64
	MemoryBytes           *float64
	Throttled, OOMCount   *int64
	Threads               *int
	BlockRead, BlockWrite *float64
	NetworkIn, NetworkOut *float64
}

func deploymentMetricBytes(value string) *float64 {
	for _, unit := range []struct {
		suffix string
		base   float64
	}{
		{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10},
		{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"kB", 1e3}, {"B", 1},
	} {
		number, ok := strings.CutSuffix(strings.TrimSpace(value), unit.suffix)
		if ok {
			result := cast.Float64(number) * unit.base
			return &result
		}
	}
	return nil
}

func deploymentMetricPair(value string) (*float64, *float64) {
	left, right, ok := strings.Cut(value, "/")
	if !ok {
		return nil, nil
	}
	return deploymentMetricBytes(left), deploymentMetricBytes(right)
}

func deploymentContainerSamples(raw string) []deploymentContainerMetrics {
	type dockerStats struct{ ID, CPUPerc, MemUsage, NetIO, BlockIO, PIDs string }
	containers := map[string]*deploymentContainerMetrics{}
	hostNetwork := map[string]bool{}
	for _, line := range strings.Split(raw, "\n") {
		kind, body, _ := strings.Cut(line, " ")
		fields := strings.Fields(body)
		switch {
		case kind == "container" && len(fields) == 9:
			id := fields[1]
			point := &deploymentContainerMetrics{App: fields[0], ID: id, Running: cast.Int(fields[2]) > 0,
				RestartCount: cast.Int(fields[3]), OOMKilled: fields[4] == "true",
				CPUQuota: cast.Float64(fields[5]) / 1e9, MemoryLimit: cast.Float64(fields[6])}
			if count := cast.Int64(fields[8]); count >= 0 {
				point.Throttled = &count
			}
			containers[id], hostNetwork[id] = point, fields[7] == "host"
		case kind == "container-oom" && len(fields) == 2:
			if point, count := containers[fields[0]], cast.Int64(fields[1]); point != nil && count >= 0 {
				point.OOMCount = &count
			}
		case kind == "container-stats":
			stats, err := cast.FromJSON[dockerStats](body)
			if err != nil {
				continue
			}
			if point := containers[stats.ID]; point != nil && point.Running {
				if value, ok := strings.CutSuffix(stats.CPUPerc, "%"); ok {
					cpu := cast.Float64(value)
					point.CPUPercent = &cpu
				}
				point.MemoryBytes, _ = deploymentMetricPair(stats.MemUsage)
				point.BlockRead, point.BlockWrite = deploymentMetricPair(stats.BlockIO)
				if !hostNetwork[stats.ID] {
					point.NetworkIn, point.NetworkOut = deploymentMetricPair(stats.NetIO)
				}
				if stats.PIDs != "" && stats.PIDs != "--" {
					count := cast.Int(stats.PIDs)
					point.Threads = &count
				}
			}
		}
	}
	points := make([]deploymentContainerMetrics, 0, len(containers))
	for _, point := range containers {
		points = append(points, *point)
	}
	sort.Slice(points, func(i, j int) bool { return points[i].App < points[j].App })
	return points
}

// Traffic histogram buckets describe Discover upstream attempts, including retries.
var deploymentLatencyBuckets = [...]int64{5, 10, 25, 50, 100, 250, 500, 1000, 2500, 5000, 10000, math.MaxInt64}

type deploymentRequestWindow struct {
	Requests, Errors int
	Latency          []int
}

func (window *deploymentRequestWindow) add(elapsed time.Duration, failed bool) {
	if len(window.Latency) == 0 {
		window.Latency = make([]int, len(deploymentLatencyBuckets))
	}
	window.Requests++
	if failed {
		window.Errors++
	}
	index := sort.Search(len(deploymentLatencyBuckets), func(i int) bool {
		return elapsed.Milliseconds() <= deploymentLatencyBuckets[i]
	})
	window.Latency[index]++
}

func (m *Manager) recordDeploymentAttempt(service string, elapsed time.Duration, failed bool) {
	m.deploymentRequestsMu.Lock()
	defer m.deploymentRequestsMu.Unlock()
	if m.deploymentRequests == nil {
		m.deploymentRequests = make(map[string]deploymentRequestWindow)
	}
	window := m.deploymentRequests[service]
	window.add(elapsed, failed)
	m.deploymentRequests[service] = window
}

type deploymentRequestSummary struct {
	Concurrency, Requests, Errors int
	P95MS                         int64
}

func (m *Manager) deploymentRequestMetrics() map[string]deploymentRequestSummary {
	samples, _ := m.deploymentScaleSamples()
	windows := make(map[string]deploymentRequestWindow)
	result := make(map[string]deploymentRequestSummary)
	for _, sample := range samples {
		for app, window := range sample.Requests {
			total := windows[app]
			total.Requests += window.Requests
			total.Errors += window.Errors
			if len(total.Latency) == 0 {
				total.Latency = make([]int, len(deploymentLatencyBuckets))
			}
			for i, count := range window.Latency[:min(len(window.Latency), len(total.Latency))] {
				total.Latency[i] += count
			}
			windows[app] = total
		}
		for app, concurrency := range sample.Active {
			if !strings.Contains(app, "@") {
				summary := result[app]
				summary.Concurrency += concurrency
				result[app] = summary
			}
		}
	}
	for app, window := range windows {
		summary := result[app]
		summary.Requests, summary.Errors = window.Requests, window.Errors
		target := (window.Requests*95 + 99) / 100
		for i, count := range window.Latency {
			target -= count
			if target <= 0 {
				summary.P95MS = deploymentLatencyBuckets[i]
				if summary.P95MS == math.MaxInt64 {
					summary.P95MS = 10001
				}
				break
			}
		}
		result[app] = summary
	}
	return result
}

func (m *Manager) runDeploymentContainerResources(ctx context.Context) error {
	state, _, err := m.loadDeployments()
	if err != nil || len(state.Nodes) == 0 {
		return err
	}
	if m.rd != nil {
		lease := m.rd.Do("SET", m.deploymentRedisKey("container-resources-lease"), m.config.NodeID, "NX", "EX", 55)
		if lease.Error != nil || !lease.Bool() {
			return lease.Error
		}
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	var first error
	for id, node := range state.Nodes {
		if err := ctx.Err(); err != nil {
			return err
		}
		if node.localProcess() {
			e := m.saveDeploymentResources("container:"+id, deploymentResourceSnapshot{At: time.Now(), Containers: m.processMetrics(ctx)})
			if first == nil {
				first = e
			}
			continue
		}
		raw, err := collectDeploymentResources(ctx, node, signer, deploymentContainerCommands)
		if err == nil {
			err = m.saveDeploymentResources("container:"+id, deploymentResourceSnapshot{
				At: time.Now(), Containers: deploymentContainerSamples(raw),
			})
		}
		if first == nil {
			first = err
		}
	}
	return first
}

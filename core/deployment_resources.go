package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"golang.org/x/crypto/ssh"
)

const deploymentResourceCommands = `set -eu
awk '/^cpu / {t=0;for(i=2;i<=9;i++)t+=$i; print "cpu",t,$5+$6; exit}' /proc/stat
awk '/^MemTotal:/ {t=$2} /^MemAvailable:/ {a=$2} END {if(t>0)print "memory",100*(t-a)/t,t-a}' /proc/meminfo
awk '{if($3>0)print "fd",100*($1-$2)/$3}' /proc/sys/fs/file-nr
df -Pk -l -x tmpfs -x devtmpfs -x squashfs -x efivarfs | awk 'NR>1 {gsub(/%/,"",$5); if(!seen || $5>max){max=$5; fs=$6; used=$3};seen=1} END {if(seen)print "disk",max+0,used,fs}'
if command -v lsblk >/dev/null 2>&1; then
 lsblk -dn -o KNAME,TYPE | while read -r disk type; do
  [ "$type" = disk ] || continue
  awk -v disk="$disk" '{print "io",disk,$3,$7}' "/sys/class/block/$disk/stat" 2>/dev/null || true
 done
fi
wan=$({ ip -o route get 1.1.1.1 2>/dev/null || ip -o -6 route get 2606:4700:4700::1111 2>/dev/null; } |
 awk '{for(i=1;i<NF;i++)if($i=="dev"){print $(i+1);exit}}')
if [ -n "$wan" ]; then
 dir="/sys/class/net/$wan"
 if rx=$(cat "$dir/statistics/rx_bytes" 2>/dev/null) && tx=$(cat "$dir/statistics/tx_bytes" 2>/dev/null); then
  speed=$(cat "$dir/speed" 2>/dev/null || echo 0)
  printf 'net %s %s %s %s\n' "$wan" "$rx" "$tx" "$speed"
 fi
fi
if command -v nvidia-smi >/dev/null 2>&1; then
 timeout 4 nvidia-smi --query-gpu=index,utilization.gpu,memory.used,memory.total,name --format=csv,noheader,nounits 2>/dev/null |
 awk -F ', *' '$2~/^[0-9]+$/ && $4>0 {print "gpu",$1,$2,100*$3/$4,$4,$5}' || true
fi
`

type deploymentResourceThreshold struct{ Warning, Critical float64 }
type deploymentResourcePolicy struct {
	Thresholds map[string]deploymentResourceThreshold
	Channel    string
}
type deploymentResourcePoint struct {
	UsedKiB, CapacityKiB int64
	Model                string
	RateMiB              float64
	Metric, Detail       string
	Percent              float64
	RateMbps             float64
	UpMbps, DownMbps     *float64
	Known                bool
	Level, Candidate     string
	Notified             string
	Count                int
}
type deploymentResourceCounters struct{ A, B float64 }
type deploymentResourceSnapshot struct {
	At         time.Time
	Error      string
	Metrics    []deploymentResourcePoint
	Containers []deploymentContainerMetrics
	Counters   map[string]deploymentResourceCounters
}

func defaultDeploymentResourceThresholds() map[string]deploymentResourceThreshold {
	return map[string]deploymentResourceThreshold{
		"cpu": {60, 80}, "memory": {60, 80}, "disk": {80, 90}, "fd": {60, 80},
		"net": {60, 80}, "gpu": {80, 90}, "gpu-memory": {80, 90},
	}
}
func deploymentResourceRules(policy deploymentResourcePolicy) map[string]deploymentResourceThreshold {
	rules := defaultDeploymentResourceThresholds()
	for metric, rule := range policy.Thresholds {
		if _, ok := rules[metric]; ok {
			rules[metric] = rule
		}
	}
	return rules
}
func (m *Manager) readDeploymentResources(id string) (deploymentResourceSnapshot, error) {
	var raw string
	if m.rd != nil {
		result := m.rd.Do("GET", m.deploymentRedisKey("resources:"+id))
		if result.Error != nil {
			return deploymentResourceSnapshot{}, result.Error
		}
		raw = result.String()
	} else {
		var err error
		raw, err = file.Read(filepath.Join(m.config.DataDir, "deployment", "resource-"+id+".json"))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return deploymentResourceSnapshot{}, err
		}
	}
	if raw == "" {
		return deploymentResourceSnapshot{}, nil
	}
	return cast.FromJSON[deploymentResourceSnapshot](raw)
}
func (m *Manager) saveDeploymentResources(id string, snapshot deploymentResourceSnapshot) error {
	raw, err := cast.ToJSONBytes(snapshot)
	if err != nil {
		return err
	}
	if m.rd != nil {
		return m.rd.Do("SET", m.deploymentRedisKey("resources:"+id), string(raw), "EX", 600).Error
	}
	return privateWrite(filepath.Join(m.config.DataDir, "deployment", "resource-"+id+".json"), raw)
}
func deploymentResourceSamples(raw string, prior deploymentResourceSnapshot, at time.Time) deploymentResourceSnapshot {
	snapshot := deploymentResourceSnapshot{At: at, Counters: map[string]deploymentResourceCounters{}}
	add := func(metric, detail string, pct float64, known bool, rate float64) {
		if len(snapshot.Metrics) < 80 {
			snapshot.Metrics = append(snapshot.Metrics, deploymentResourcePoint{
				Metric: metric, Detail: detail, Percent: min(100, max(0, pct)), Known: known, RateMbps: rate,
			})
		}
	}
	seconds := at.Sub(prior.At).Seconds()
	var diskRead, diskWrite float64
	var hasIO bool
	for _, line := range strings.Split(raw, "\n") {
		columns := strings.Fields(line)
		if len(columns) < 2 {
			continue
		}
		switch columns[0] {
		case "load":
			add("cpu", "CPU", cast.Float64(columns[1]), true, 0)
		case "cpu":
			if len(columns) != 3 {
				continue
			}
			current := deploymentResourceCounters{cast.Float64(columns[1]), cast.Float64(columns[2])}
			snapshot.Counters["cpu"] = current
			previous, ok := prior.Counters["cpu"]
			total, idle := current.A-previous.A, current.B-previous.B
			if ok && total > 0 && idle >= 0 && idle <= total {
				add("cpu", "CPU", 100*(total-idle)/total, true, 0)
			}
		case "memory":
			before := len(snapshot.Metrics)
			add("memory", "", cast.Float64(columns[1]), true, 0)
			if len(columns) == 3 && len(snapshot.Metrics) > before {
				snapshot.Metrics[before].UsedKiB = cast.Int64(columns[2])
			}
		case "disk":
			if len(columns) < 4 {
				continue
			}
			before := len(snapshot.Metrics)
			add("disk", strings.Join(columns[3:], " "), cast.Float64(columns[1]), true, 0)
			if len(snapshot.Metrics) > before {
				snapshot.Metrics[before].UsedKiB = cast.Int64(columns[2])
			}
		case "io":
			if len(columns) != 4 {
				continue
			}
			name := "io:" + columns[1]
			current := deploymentResourceCounters{cast.Float64(columns[2]), cast.Float64(columns[3])}
			snapshot.Counters[name] = current
			previous, ok := prior.Counters[name]
			if ok && seconds > 0 && current.A >= previous.A && current.B >= previous.B {
				diskRead += (current.A - previous.A) / seconds / 2048
				diskWrite += (current.B - previous.B) / seconds / 2048
				hasIO = true
			}
		case "fd":
			add("fd", "", cast.Float64(columns[1]), true, 0)
		case "net":
			if len(columns) != 5 {
				continue
			}
			name := columns[1]
			current := deploymentResourceCounters{cast.Float64(columns[2]), cast.Float64(columns[3])}
			snapshot.Counters["wan:"+name] = current
			previous, ok := prior.Counters["wan:"+name]
			speed := cast.Float64(columns[4])
			if ok && seconds > 0 && current.A >= previous.A && current.B >= previous.B {
				down := 8 * (current.A - previous.A) / seconds / 1000000
				up := 8 * (current.B - previous.B) / seconds / 1000000
				rate := max(up, down)
				pct := 0.0
				if speed > 0 {
					pct = 100 * rate / speed
				}
				before := len(snapshot.Metrics)
				add("net", name, pct, speed > 0, rate)
				if len(snapshot.Metrics) > before {
					snapshot.Metrics[before].UpMbps = &up
					snapshot.Metrics[before].DownMbps = &down
				}
			}
		case "gpu":
			if len(columns) < 6 {
				continue
			}
			before := len(snapshot.Metrics)
			add("gpu", columns[1], cast.Float64(columns[2]), true, 0)
			add("gpu-memory", columns[1], cast.Float64(columns[3]), true, 0)
			if len(snapshot.Metrics) == before+2 {
				snapshot.Metrics[before].Model = strings.Join(columns[5:], " ")
				snapshot.Metrics[before+1].CapacityKiB = cast.Int64(columns[4]) * 1024
			}
		}
	}
	if hasIO {
		snapshot.Metrics = append(snapshot.Metrics,
			deploymentResourcePoint{Metric: "io-read", RateMiB: diskRead},
			deploymentResourcePoint{Metric: "io-write", RateMiB: diskWrite},
		)
	}
	return snapshot
}
func collectDeploymentResources(ctx context.Context, node deploymentNode, signer ssh.Signer, commands string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	client, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return "", err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	session, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	var output bytes.Buffer
	session.Stdout = &deploymentOutput{buffer: &output, limit: 128 << 10}
	err = session.Run("sh -c " + deploymentQuote(commands))
	return output.String(), err
}
func (m *Manager) runDeploymentResources(ctx context.Context) error {
	state, _, err := m.loadDeployments()
	if err != nil || len(state.Nodes) == 0 {
		return err
	}
	if m.rd != nil {
		lease := m.rd.Do("SET", m.deploymentRedisKey("resources-lease"), m.config.NodeID, "NX", "EX", 55)
		if lease.Error != nil {
			return lease.Error
		}
		if !lease.Bool() {
			return nil
		}
	}
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	rules := deploymentResourceRules(state.ResourcePolicy)
	channel := m.selectedAlertChannel(state.ResourcePolicy.Channel)
	var historyErr error
	for id, node := range state.Nodes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		prior, err := m.readDeploymentResources(id)
		if err != nil {
			continue
		}
		var raw string
		if node.localProcess() {
			raw, err = localResourceData(ctx)
		} else {
			raw, err = collectDeploymentResources(ctx, node, signer, deploymentResourceCommands)
		}
		if err != nil {
			prior.Error = "SSH 资源采集失败"
			for i := range prior.Metrics {
				prior.Metrics[i].Count = 0
				prior.Metrics[i].Candidate = ""
			}
			if err := m.saveDeploymentResources(id, prior); err != nil {
				return err
			}
			continue
		}
		current := deploymentResourceSamples(raw, prior, time.Now())
		m.evaluateDeploymentResources(ctx, id, node.Name, current.Metrics, prior.Metrics, rules, channel)
		if err := m.saveDeploymentResources(id, current); err != nil {
			return err
		}
		if err := m.saveResourceHistory(id, current); err != nil {
			historyErr = err
		}
	}
	return historyErr
}
func (m *Manager) evaluateDeploymentResources(ctx context.Context, id, name string, points, previous []deploymentResourcePoint, rules map[string]deploymentResourceThreshold, channel AlertChannel) {
	byName := map[string]deploymentResourcePoint{}
	for _, point := range previous {
		byName[point.Metric+"\n"+point.Detail] = point
	}
	for i := range points {
		point := &points[i]
		if !point.Known {
			continue
		}
		prev := byName[point.Metric+"\n"+point.Detail]
		point.Level, point.Notified = prev.Level, prev.Notified
		rule := rules[point.Metric]
		if point.Percent >= rule.Critical {
			point.Candidate = "报警"
		} else if point.Percent >= rule.Warning {
			point.Candidate = "预警"
		}
		point.Count = 1
		if prev.Candidate == point.Candidate {
			point.Count = min(3, prev.Count+1)
		}
		if point.Count >= 3 {
			point.Level = point.Candidate
		}
		if !channel.Enabled {
			point.Notified = ""
			continue
		}
		if point.Level == point.Notified || alertQuiet(channel, time.Now()) {
			continue
		}
		severity := point.Level
		if severity == "" {
			severity = "恢复"
		}
		reason := fmt.Sprintf("%s %s %.1f%%（预警 %.0f%% / 报警 %.0f%%）", point.Metric, point.Detail, point.Percent, rule.Warning, rule.Critical)
		if err := m.SendAlert(ctx, channel, AlertEvent{Resource: true, HostID: id, Domain: name, State: severity, Reason: reason, Time: time.Now()}); err == nil {
			point.Notified = point.Level
		}
	}
}
func (m *Manager) handleDeploymentResources(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPut {
		policy, err := deploymentInput[deploymentResourcePolicy](w, r)
		if err != nil {
			http.Error(w, "invalid resource policy", 400)
			return
		}
		defaults := defaultDeploymentResourceThresholds()
		for metric, rule := range policy.Thresholds {
			if _, ok := defaults[metric]; !ok || rule.Warning <= 0 || rule.Warning >= rule.Critical || rule.Critical > 100 {
				http.Error(w, "thresholds must satisfy 0 < warning < critical <= 100", 400)
				return
			}
		}
		if policy.Channel != "" {
			m.mu.Lock()
			_, ok := m.state.AlertChannels[policy.Channel]
			m.mu.Unlock()
			if !ok {
				http.Error(w, "unknown alert channel", 400)
				return
			}
		}
		if err = m.changeDeployments(func(state *deploymentState) error { state.ResourcePolicy = policy; return nil }); err != nil {
			http.Error(w, "resource policy unavailable", 503)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", 405)
		return
	}
	state, _, err := m.deploymentOverview()
	if err != nil {
		http.Error(w, "resource state unavailable", 503)
		return
	}
	if id := r.URL.Query().Get("node"); id != "" {
		if _, ok := state.Nodes[id]; !ok {
			http.NotFound(w, r)
			return
		}
		period := r.URL.Query().Get("period")
		if _, ok := resourceHistoryIntervals[period]; !ok {
			http.Error(w, "invalid resource interval", 400)
			return
		}
		history, err := m.deploymentResourceHistory(id, period, time.Now())
		if err != nil {
			http.Error(w, "resource history unavailable", 503)
			return
		}
		writeJSON(w, 200, history)
		return
	}
	nodes := map[string]deploymentResourceSnapshot{}
	names := map[string]string{}
	cores := map[string]int{}
	for id, node := range state.Nodes {
		names[id] = node.Name
		cores[id] = node.CPU
		snapshot, err := m.readDeploymentResources(id)
		if err != nil {
			snapshot.Error = "资源数据暂不可读"
		}
		containerSnapshot, containerErr := m.readDeploymentResources("container:" + id)
		if node.localProcess() {
			snapshot.Containers = m.processMetrics(r.Context())
		} else if containerErr == nil {
			snapshot.Containers = containerSnapshot.Containers
		}
		nodes[id] = snapshot
	}
	writeJSON(w, 200, map[string]any{"nodes": nodes, "names": names, "cores": cores, "traffic": m.deploymentRequestMetrics(), "thresholds": deploymentResourceRules(state.ResourcePolicy), "channel": state.ResourcePolicy.Channel, "defaultChannel": m.selectedAlertChannel("").ID})
}

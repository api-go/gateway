package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/api-go/file"
	"github.com/api-go/log/collector"
	"github.com/api-go/safe"
)

type collectorRuntime struct {
	Directory string
	History   []deploymentMonitorPoint
	State     string
	Node      string
	Address   string
	Apps      []string
}

func (m *Manager) logCollectorRuntime(ctx context.Context, state deploymentState, settings deploymentLogCollector) collectorRuntime {
	result := collectorRuntime{State: "disabled", Node: settings.Policy.Node, Directory: collectorStorageDirectory}
	if settings.Policy.Node == "" {
		return result
	}
	result.State = "starting"
	result.History = m.collectorHealth(settings.Policy.Node)
	node, found := state.Nodes[settings.Policy.Node]
	if !found {
		result.State = "unavailable"
		return result
	}
	if node.Name != "" {
		result.Node = node.Name
	}
	result.Address = logCollectorURL(node)
	if node.localProcess() {
		result.Directory = m.localLogDir()
	}
	if settings.Owner == "" {
		return result
	}
	_, read, err := m.logCollectorCredentials(settings.Secret)
	if err != nil {
		result.State = "unavailable"
		return result
	}
	token := safe.NewSafeBufAndErase([]byte(read))
	defer token.Close()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	summary, err := (collector.Client{URL: result.Address, Token: token}).Summary(ctx)
	if err != nil {
		result.State = "unavailable"
		return result
	}
	result.State = "running"
	result.Apps = summary.Apps
	return result
}

func certificateUrgency(expires string, now time.Time) string {
	end, err := time.Parse(time.RFC3339, expires)
	if err != nil {
		return ""
	}
	left := end.Sub(now)
	switch {
	case left <= 0:
		return "expired"
	case left <= 10*24*time.Hour:
		return "critical"
	case left <= 30*24*time.Hour:
		return "warning"
	default:
		return ""
	}
}

func (m *Manager) selectedAlertChannel(id string) AlertChannel {
	m.mu.Lock()
	defer m.mu.Unlock()
	if id != "" {
		return m.state.AlertChannels[id]
	}
	var list []AlertChannel
	for _, channel := range m.state.AlertChannels {
		if channel.Enabled {
			list = append(list, channel)
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Name == list[j].Name {
			return list[i].ID < list[j].ID
		}
		return list[i].Name < list[j].Name
	})
	if len(list) > 0 {
		return list[0]
	}
	return AlertChannel{}
}

func (m *Manager) sendCertificateAlerts(ctx context.Context) error {
	return m.withDeploymentLease(ctx, "certificate-alert-lease", func(ctx context.Context) error {
		channel := m.selectedAlertChannel("")
		now := time.Now()
		if !channel.Enabled || alertQuiet(channel, now) {
			return nil
		}
		for _, cert := range m.monitoredCertificates() {
			level := certificateUrgency(cert.Info.Expires, now)
			if level == "" {
				continue
			}
			key := fmt.Sprintf("%x", sha256.Sum256([]byte(cert.ID+"\n"+cert.Info.Expires+"\n"+level+"\n"+channel.ID)))
			path := filepath.Join(m.config.DataDir, "certificate-alerts", key)
			if m.rd != nil {
				sent := m.rd.Do("EXISTS", m.deploymentRedisKey("certificate-alert:"+key))
				if sent.Error != nil {
					return sent.Error
				}
				if sent.Bool() {
					continue
				}
			} else if file.Exists(path) {
				continue
			}
			title := map[string]string{"warning": "预警", "critical": "报警", "expired": "已过期"}[level]
			if err := m.SendAlert(ctx, channel, AlertEvent{Kind: "certificate", HostID: cert.ID, Domain: strings.Join(cert.Domains, ", "), State: title, Reason: "证书到期时间 " + cert.Info.Expires, Time: now}); err != nil {
				return err
			}
			if m.rd != nil {
				if err := m.rd.Do("SET", m.deploymentRedisKey("certificate-alert:"+key), "1", "EX", 365*86400).Error; err != nil {
					return err
				}
			} else if err := file.Write(path, "sent"); err != nil {
				return err
			}
		}
		return nil
	})
}

func (m *Manager) handleOperationalStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "method not allowed", 405)
		return
	}
	state, _, err := m.deploymentOverview()
	if err != nil {
		http.Error(w, "status unavailable", 503)
		return
	}
	settings, _, _ := m.loadLogCollector()
	runtime := m.logCollectorRuntime(r.Context(), state, settings)
	counts := map[string]map[string]int{
		"nodes": {}, "hosts": {}, "certificates": {}, "logs": {}, "deployment": {}, "instances": {},
	}
	alerts := map[string]int{"nodes": 0, "hosts": 0, "deployment": 0, "monitor": 0, "logs": 0, "certificates": 0}
	for id := range state.Nodes {
		snapshot, err := m.readDeploymentResources(id)
		if err != nil {
			continue
		}
		for _, point := range snapshot.Metrics {
			if point.Level != "" {
				counts["nodes"][id]++
				alerts["nodes"]++
			}
		}
	}
	hosts, _ := m.monitorStatuses(nil)
	for id, status := range hosts {
		if !status.ConfigurationOK || (status.Monitoring && !status.Stale && status.Last != nil && !status.Last.OK) {
			counts["hosts"][id] = 1
			alerts["hosts"]++
		}
	}
	now := time.Now()
	for _, cert := range m.monitoredCertificates() {
		level := certificateUrgency(cert.Info.Expires, now)
		if level != "" {
			counts["certificates"][cert.ID] = 1
			alerts["certificates"]++
		}
	}
	deploymentAlerts := make(map[string][]string)
	for id, app := range state.Apps {
		logAlert := m.applicationLogAlertActive(id, app)
		if logAlert {
			counts["logs"][id] = 1
			alerts["logs"]++
			deploymentAlerts[id] = append(deploymentAlerts[id], "应用日志错误达到告警阈值")
		}
		if n := len(deploymentAlerts[id]); n > 0 {
			counts["deployment"][id] = n
			alerts["deployment"] += n
		}
	}
	collectorUnavailable := runtime.State == "unavailable"
	if collectorUnavailable {
		counts["deployment"]["log-collector"]++
		alerts["logs"]++
		alerts["deployment"]++
	}
	alerts["monitor"] = alerts["hosts"] + alerts["certificates"] + alerts["logs"] + alerts["nodes"]
	if snapshot := m.readDeploymentInstanceSnapshot(); snapshot != nil && time.Since(snapshot.At) <= 2*time.Minute {
		addFailures := func(id string, health deploymentInstanceHealth) {
			failed := max(health.Expected, len(health.Checks))
			for _, check := range health.Checks {
				if check.OK {
					failed--
				}
			}
			if failed > 0 {
				counts["instances"][id] = failed
				alerts["monitor"] += failed
			}
		}
		for id, health := range snapshot.Apps {
			if app, ok := state.Apps[id]; ok && app.Revision == health.Revision {
				addFailures(id, health)
				if failed := counts["instances"][id]; failed > 0 {
					counts["deployment"][id] += failed
					alerts["deployment"] += failed
					for _, check := range health.Checks {
						if check.OK {
							continue
						}
						reason := check.Error
						if check.Status != 0 {
							reason = fmt.Sprintf("HTTP %d", check.Status)
						}
						if reason == "" {
							reason = "未收到有效响应"
						}
						deploymentAlerts[id] = append(deploymentAlerts[id], fmt.Sprintf("实例探测失败 · %s · %s · %d ms", strings.TrimSpace(check.InstanceID+" "+check.Address), reason, check.DurationMS))
					}
					if missing := health.Expected - len(health.Checks); missing > 0 {
						deploymentAlerts[id] = append(deploymentAlerts[id], fmt.Sprintf("%d 个预期实例缺少探测结果", missing))
					}
				}
			}
		}
		if snapshot.Collector != nil {
			name := "log-collector"
			if _, exists := snapshot.Apps[name]; exists {
				name += " (internal)"
			}
			if collectorUnavailable {
				counts["instances"][name] = 1
			} else {
				addFailures(name, *snapshot.Collector)
			}
		}
	}
	writeJSON(w, 200, map[string]any{"nodes": len(state.Nodes), "applications": len(runtime.Apps), "alerts": alerts, "alertCounts": counts, "deploymentAlerts": deploymentAlerts, "collectorUnavailable": collectorUnavailable})
}

func (m *Manager) monitoredCertificates() []CertificateRecord {
	list := m.Certificates()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, record := range m.state.Hosts {
		host := record.Current
		if host == nil || !host.Enabled || (host.HTTPS.Mode != "upload" && host.HTTPS.Mode != "auto") {
			continue
		}
		info := m.certificateInfoLocked(record)
		if info.Expires != "" {
			list = append(list, CertificateRecord{ID: "host-" + host.ID, Domains: host.Domains, Info: info})
		}
	}
	return list
}

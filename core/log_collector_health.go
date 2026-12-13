package gateway

import (
	"context"
	"net/http"
	"path/filepath"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

func (m *Manager) collectorHealthPath() string {
	return filepath.Join(m.config.DataDir, "deployment", "collector-health.json")
}

type collectorHealthHistory struct {
	Node   string
	Points []deploymentMonitorPoint
}

func (m *Manager) collectorHealth(node string) []deploymentMonitorPoint {
	var value collectorHealthHistory
	var raw []byte
	if m.rd != nil {
		data := m.rd.Do("GET", m.deploymentRedisKey("collector-health"))
		if data.Error != nil {
			return nil
		}
		raw = []byte(data.String())
	} else {
		raw, _ = file.ReadBytes(m.collectorHealthPath())
	}
	if len(raw) == 0 || cast.UnmarshalJSON(raw, &value) != nil || value.Node != node {
		return nil
	}
	return value.Points
}

func (m *Manager) recordCollectorHealth(ctx context.Context, state deploymentState, value deploymentLogCollector) {
	node, ok := state.Nodes[value.Policy.Node]
	if !ok || value.Owner == "" {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(probe, http.MethodGet, logCollectorURL(node)+"/healthz", nil)
	healthy := false
	if err == nil {
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if response, err := client.Do(request); err == nil {
			_ = response.Body.Close()
			healthy = response.StatusCode == http.StatusOK
		}
	}
	if ctx.Err() != nil {
		return
	}
	points := append([]deploymentMonitorPoint{{Time: time.Now(), OK: healthy}}, m.collectorHealth(value.Policy.Node)...)
	data, err := cast.ToJSONBytes(collectorHealthHistory{Node: value.Policy.Node, Points: points[:min(len(points), 5)]})
	if err != nil {
		return
	}
	if m.rd != nil {
		m.rd.Do("SET", m.deploymentRedisKey("collector-health"), string(data), "EX", 86400)
	} else {
		_ = file.WriteBytes(m.collectorHealthPath(), data)
	}
}

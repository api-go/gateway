package gateway

import (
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

// Keep the lightweight newest-first summary used by the topology view.
func (m *Manager) saveCollectorHealth(health deploymentInstanceHealth) {
	points := make([]deploymentMonitorPoint, 0, len(health.Recent))
	for i := len(health.Recent) - 1; i >= 0; i-- {
		round := health.Recent[i]
		points = append(points, deploymentMonitorPoint{Time: time.UnixMilli(round.UnixMS), OK: len(round.Checks) == 1 && round.Checks[0].OK})
	}
	data, err := cast.ToJSONBytes(collectorHealthHistory{Node: health.Revision, Points: points})
	if err != nil {
		return
	}
	if m.rd != nil {
		m.rd.Do("SET", m.deploymentRedisKey("collector-health"), string(data), "EX", 86400)
	} else {
		_ = file.WriteBytes(m.collectorHealthPath(), data)
	}
}

package gateway

import (
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

type resourceHistoryInterval struct{ Seconds, Slots int64 }

var resourceHistoryIntervals = map[string]resourceHistoryInterval{
	"minute": {60, 120},
	"hour":   {3600, 48},
	"day":    {86400, 30},
}

type resourceHistoryBucket struct {
	At      int64
	Metrics map[string]float64
}

func (m *Manager) resourceHistoryKey(id, period string, at int64) string {
	interval := resourceHistoryIntervals[period]
	return id + "-" + period + "-" + cast.String(at/interval.Seconds%interval.Slots)
}

func (m *Manager) resourceHistoryFile(key string) string {
	return filepath.Join(m.config.DataDir, "deployment", "resource-history-"+key+".json")
}

func (m *Manager) loadResourceHistory(keys []string) ([]resourceHistoryBucket, error) {
	var values []string
	if m.rd != nil {
		args := make([]any, len(keys))
		for i, key := range keys {
			args[i] = m.deploymentRedisKey("resource-history:" + key)
		}
		result := m.rd.Do("MGET", args...)
		if result.Error != nil {
			return nil, result.Error
		}
		values = result.Strings()
	} else {
		for _, key := range keys {
			raw, err := file.Read(m.resourceHistoryFile(key))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			values = append(values, raw)
		}
	}
	buckets := make([]resourceHistoryBucket, len(values))
	for i, raw := range values {
		if raw == "" {
			continue
		}
		bucket, err := cast.FromJSON[resourceHistoryBucket](raw)
		if err != nil {
			return nil, err
		}
		buckets[i] = bucket
	}
	return buckets, nil
}

func (m *Manager) saveResourceHistory(id string, snapshot deploymentResourceSnapshot) error {
	current := map[string]float64{}
	for _, point := range snapshot.Metrics {
		switch point.Metric {
		case "net":
			current["wan-rate"] = point.RateMbps
			if point.Known {
				current["wan"] = point.Percent
			}
		case "io-read", "io-write":
			current[point.Metric] = point.RateMiB
		default:
			if point.Known {
				current[point.Metric] = max(current[point.Metric], point.Percent)
			}
		}
	}
	keys := make([]string, 0, len(resourceHistoryIntervals))
	times := make([]int64, 0, len(resourceHistoryIntervals))
	ttl := make([]int64, 0, len(resourceHistoryIntervals))
	for period, interval := range resourceHistoryIntervals {
		at := snapshot.At.Unix() / interval.Seconds * interval.Seconds
		keys = append(keys, m.resourceHistoryKey(id, period, at))
		times = append(times, at)
		ttl = append(ttl, interval.Seconds*interval.Slots)
	}
	buckets, err := m.loadResourceHistory(keys)
	if err != nil {
		return err
	}
	for i, bucket := range buckets {
		if bucket.At > times[i] {
			continue
		}
		if bucket.At != times[i] || bucket.Metrics == nil {
			bucket = resourceHistoryBucket{times[i], map[string]float64{}}
		}
		for metric, value := range current {
			bucket.Metrics[metric] = max(bucket.Metrics[metric], value)
		}
		raw, err := cast.ToJSONBytes(bucket)
		if err != nil {
			return err
		}
		if m.rd != nil {
			err = m.rd.Do("SET", m.deploymentRedisKey("resource-history:"+keys[i]), string(raw), "EX", ttl[i]).Error
		} else {
			err = privateWrite(m.resourceHistoryFile(keys[i]), raw)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) deploymentResourceHistory(id, period string, now time.Time) ([]resourceHistoryBucket, error) {
	interval := resourceHistoryIntervals[period]
	end := now.Unix() / interval.Seconds * interval.Seconds
	start := end - (interval.Slots-1)*interval.Seconds
	keys := make([]string, interval.Slots)
	for i := range keys {
		keys[i] = m.resourceHistoryKey(id, period, start+int64(i)*interval.Seconds)
	}
	buckets, err := m.loadResourceHistory(keys)
	if err != nil {
		return nil, err
	}
	for i := range buckets {
		at := start + int64(i)*interval.Seconds
		if buckets[i].At != at {
			buckets[i] = resourceHistoryBucket{At: at}
		}
	}
	return buckets, nil
}

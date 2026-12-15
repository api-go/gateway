package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/log/collector"
	"github.com/api-go/safe"
)

func (m *Manager) refreshLogApplications(w http.ResponseWriter) {
	state, _, err := m.loadDeployments()
	value, _, settingsErr := m.loadLogCollector()
	if err != nil || settingsErr != nil || value.Policy.Node == "" {
		http.Error(w, "log collector is not enabled", 409)
		return
	}
	queued, failed := []string{}, map[string]string{}
	for app, release := range state.Releases {
		if len(release.Nodes) == 0 {
			continue
		}
		if err := m.scheduleDeployment(deploymentPublishInput{ID: app, refresh: true}); err != nil {
			failed[app] = err.Error()
		} else {
			queued = append(queued, app)
		}
	}
	writeJSON(w, 200, map[string]any{"queued": queued, "failed": failed})
}

func (m *Manager) recentApplicationLogs(w http.ResponseWriter, r *http.Request, key *APIKey) {
	q := r.URL.Query()
	app := q.Get("app")
	state, _, err := m.loadDeployments()
	value, _, settingsErr := m.loadLogCollector()
	if err != nil || settingsErr != nil {
		http.Error(w, "collector settings unavailable", 503)
		return
	}
	field, valueFilter := q.Get("field"), q.Get("value")
	var scope []string
	if field == "traceid" {
		app = ""
		for id, application := range state.Apps {
			if key == nil || m.keyAllowsApplicationLogs(*key, application) {
				scope = append(scope, id)
			}
		}
		if len(scope) == 0 {
			writeJSON(w, 200, collector.RecentResult{Events: []collector.RecentEvent{}})
			return
		}
	} else {
		application, ok := state.Apps[app]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if key != nil && !m.keyAllowsApplicationLogs(*key, application) {
			http.Error(w, "permission denied", 403)
			return
		}
	}
	node, ok := state.Nodes[value.Policy.Node]
	if !ok {
		http.Error(w, "log collector disabled", 409)
		return
	}
	level, search := q.Get("level"), q.Get("q")
	limit := cast.Int(q.Get("limit"))
	if q.Get("limit") == "" {
		limit = 100
	}
	from, to := cast.Int64(q.Get("from")), cast.Int64(q.Get("to"))
	if date := q.Get("date"); date != "" || (q.Get("from") == "" && q.Get("to") == "") {
		if date == "" {
			date = time.Now().Format(time.DateOnly)
		}
		from, to, err = collector.LocalDayRange(date)
		if err != nil {
			http.Error(w, "invalid log date", http.StatusBadRequest)
			return
		}
	}
	if (level != "" && level != "warning" && level != "error") || len(search) > 256 || !collector.ValidLogFieldFilter(field, valueFilter) || !collector.ValidRecentRange(from, to) || from == 0 || limit < 1 || limit > collector.MaxRecentLogs {
		http.Error(w, "invalid log query", 400)
		return
	}
	_, read, err := m.logCollectorCredentials(value.Secret)
	if err != nil {
		http.Error(w, "collector credentials unavailable", 503)
		return
	}
	token := safe.NewSafeBufAndErase([]byte(read))
	defer token.Close()
	c := collector.Client{URL: logCollectorURL(node), Token: token}
	if strings.HasSuffix(r.URL.Path, "/tail") {
		filters := url.Values{"app": {app}, "scope": scope, "level": {level}, "q": {search}, "field": {field}, "value": {valueFilter}, "from": {cast.String(from)}, "to": {cast.String(to)}}
		m.forwardApplicationLogTail(w, r, c, filters)
		return
	}
	result, err := c.RecentScoped(r.Context(), app, level, search, limit, from, to, field, valueFilter, scope, q.Get("mode") == "raw")
	if err != nil {
		var remote collector.HTTPError
		if errors.As(err, &remote) && remote.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "log search is busy", http.StatusTooManyRequests)
			return
		}
		http.Error(w, "log collector unavailable", 503)
		return
	}
	writeJSON(w, 200, result)
}

func (m *Manager) forwardApplicationLogTail(w http.ResponseWriter, r *http.Request, c collector.Client, filters url.Values) {
	response, err := c.Tail(r.Context(), filters, r.Header.Get("Last-Event-ID"))
	if err != nil {
		var upstream collector.HTTPError
		if errors.As(err, &upstream) && (upstream.Status == 400 || upstream.Status == 429) {
			http.Error(w, "collector rejected log stream", upstream.Status)
		} else {
			http.Error(w, "log collector unavailable", 503)
		}
		return
	}
	forwardCollectorStream(w, response)
}

func forwardCollectorStream(w http.ResponseWriter, response *http.Response) {
	defer response.Body.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	controller := http.NewResponseController(w)
	buf := make([]byte, 16<<10)
	for {
		n, readErr := response.Body.Read(buf)
		if n > 0 {
			if err := controller.SetWriteDeadline(time.Now().Add(25 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return
			}
			if _, err := w.Write(buf[:n]); err != nil || controller.Flush() != nil {
				return
			}
		}
		if readErr != nil {
			return
		}
	}
}

type deploymentLogAlertState struct {
	Window, Sent      int64
	Failures, Healthy int
	Active, Notified  bool
}

func (state *deploymentLogAlertState) advance(window int64, rule deploymentLogRule, errorCount int) {
	if window <= state.Window {
		return
	}
	if state.Window != window-rule.Interval {
		state.Failures, state.Healthy = 0, 0
	}
	state.Window = window
	if errorCount >= rule.Errors {
		state.Healthy = 0
		state.Failures = min(state.Failures+1, rule.Failures)
		if state.Failures >= rule.Failures {
			state.Active = true
		}
	} else {
		state.Failures = 0
		state.Healthy = min(state.Healthy+1, rule.Recoveries)
		if state.Healthy >= rule.Recoveries {
			state.Active = false
		}
	}
}

func (m *Manager) evaluateLogAlerts(ctx context.Context, state deploymentState, config deploymentLogCollector) {
	now := time.Now()
	for id, app := range state.Apps {
		if ctx.Err() != nil {
			return
		}
		rule := app.LogAlert.normal()
		if rule.Disabled {
			continue
		}
		channel := m.selectedAlertChannel(rule.Channel)
		key, filename := m.applicationLogAlertPaths(id, rule)
		current, err := m.readApplicationLogAlert(key, filename)
		if err != nil {
			continue
		}
		to := now.Unix()/rule.Interval*rule.Interval - rule.Interval
		if current.Window == to && current.Active == current.Notified && (!current.Active || channel.RepeatSeconds <= 0 || now.Unix()-current.Sent < int64(channel.RepeatSeconds)) {
			continue
		}
		result, err := m.logCollectorEvents(ctx, state, config, id, to-rule.Interval, to, rule.Interval, 0)
		if err != nil || result.LastSeen < now.Unix()-30 {
			continue
		}
		count := 0
		if len(result.Buckets) > 0 {
			count = result.Buckets[0].Error
		}
		current.advance(to, rule, count)
		repeat := current.Active && channel.RepeatSeconds > 0 && now.Unix()-current.Sent >= int64(channel.RepeatSeconds)
		if channel.Enabled && !alertQuiet(channel, now) && (current.Active != current.Notified || repeat) {
			level := "恢复"
			if current.Active {
				level = "报警"
			}
			reason := fmt.Sprintf("应用 %s 的日志报警状态已更新，最近周期共 %d 条错误。", id, count)
			if err := m.SendAlert(ctx, channel, AlertEvent{Kind: "application-log", HostID: id, Domain: id, State: level, Reason: reason, Time: now}); err == nil {
				current.Notified, current.Sent = current.Active, now.Unix()
			}
		}
		data, err := cast.ToJSONBytes(current)
		if err != nil {
			continue
		}
		if m.rd != nil {
			m.rd.Do("SET", key, string(data))
		} else {
			_ = file.WriteBytes(filename, data)
		}
	}
}

func (m *Manager) applicationLogAlertPaths(id string, rule deploymentLogRule) (string, string) {
	suffix := id + "-" + rule.Channel + "-" + cast.String(rule.Interval)
	return m.deploymentRedisKey("log-alert-state:" + id + ":" + rule.Channel + ":" + cast.String(rule.Interval)), filepath.Join(m.config.DataDir, "deployment", "log-alerts", suffix+".json")
}
func (m *Manager) readApplicationLogAlert(key, filename string) (deploymentLogAlertState, error) {
	var current deploymentLogAlertState
	var raw []byte
	if m.rd != nil {
		result := m.rd.Do("GET", key)
		if result.Error != nil {
			return current, result.Error
		}
		raw = []byte(result.String())
	} else {
		var err error
		raw, err = file.ReadBytes(filename)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return current, err
		}
	}
	if len(raw) > 0 {
		err := cast.UnmarshalJSON(raw, &current)
		return current, err
	}
	return current, nil
}
func (m *Manager) applicationLogAlertActive(id string, app deploymentApp) bool {
	rule := app.LogAlert.normal()
	if rule.Disabled {
		return false
	}
	key, path := m.applicationLogAlertPaths(id, rule)
	state, err := m.readApplicationLogAlert(key, path)
	return err == nil && state.Active
}

func (m *Manager) handleCallTopology(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	state, _, err := m.loadDeployments()
	settings, _, settingsErr := m.loadLogCollector()
	if err != nil || settingsErr != nil {
		http.Error(w, "collector settings unavailable", http.StatusServiceUnavailable)
		return
	}
	node, enabled := state.Nodes[settings.Policy.Node]
	if !enabled || len(state.Apps) == 0 {
		writeJSON(w, http.StatusOK, collector.CallTopology{})
		return
	}
	_, read, err := m.logCollectorCredentials(settings.Secret)
	if err != nil {
		http.Error(w, "collector credentials unavailable", http.StatusServiceUnavailable)
		return
	}
	token := safe.NewSafeBufAndErase([]byte(read))
	defer token.Close()
	apps := make([]string, 0, len(state.Apps))
	for id := range state.Apps {
		apps = append(apps, id)
	}
	client := collector.Client{URL: logCollectorURL(node), Token: token}
	if r.URL.Path == "/api/log-collector/topology-stream" {
		response, err := client.StreamTopology(r.Context(), apps)
		if err != nil {
			http.Error(w, "call topology stream unavailable", http.StatusServiceUnavailable)
			return
		}
		forwardCollectorStream(w, response)
		return
	}
	end := time.Now().Unix() + 1
	collectorStarted := time.Now()
	result, err := client.CallTopology(r.Context(), apps, end-300, end)
	w.Header().Set("Server-Timing", "setup;dur="+cast.String(collectorStarted.Sub(started).Milliseconds())+", collector;dur="+cast.String(time.Since(collectorStarted).Milliseconds()))
	if err != nil {
		http.Error(w, "call statistics unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (m *Manager) handleLogIndexRebuild(w http.ResponseWriter, r *http.Request) {
	var from, to int64
	if r.Method == http.MethodPost {
		type rebuildRange struct {
			From, To int64
			Date     string
		}
		input, err := deploymentInput[rebuildRange](w, r)
		if err == nil && input.Date != "" {
			input.From, input.To, err = collector.LocalDayRange(input.Date)
		}
		if err != nil || input.From <= 0 || !collector.ValidRecentRange(input.From, input.To) || input.To-input.From < 22*3600 || input.From > time.Now().Unix() {
			http.Error(w, "invalid log date", http.StatusBadRequest)
			return
		}
		from, to = input.From, input.To
	}
	state, _, err := m.loadDeployments()
	settings, _, settingsErr := m.loadLogCollector()
	if err != nil || settingsErr != nil {
		http.Error(w, "collector settings unavailable", http.StatusServiceUnavailable)
		return
	}
	node, enabled := state.Nodes[settings.Policy.Node]
	if !enabled || settings.Policy.Index.Mode == "off" {
		http.Error(w, "search index disabled", http.StatusConflict)
		return
	}
	write, read, err := m.logCollectorCredentials(settings.Secret)
	if err != nil {
		http.Error(w, "collector credentials unavailable", http.StatusServiceUnavailable)
		return
	}
	if from != 0 {
		read = write
	}
	token := safe.NewSafeBufAndErase([]byte(read))
	defer token.Close()
	client := collector.Client{URL: logCollectorURL(node), Token: token}
	status, err := client.Rebuild(r.Context(), from, to)
	if err != nil {
		var remote collector.HTTPError
		if errors.As(err, &remote) && remote.Status == http.StatusConflict {
			http.Error(w, "index rebuild already running or disabled", http.StatusConflict)
			return
		}
		http.Error(w, "index rebuild unavailable", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/log"
	"github.com/api-go/log/collector"
	"github.com/api-go/safe"
)

const collectorPort = "18182"
const collectorStorageDirectory = "/home/docker/.gateway-logs"

type deploymentLogPolicy struct {
	Index    collector.IndexPolicy
	Node     string
	Interval int64
	Channel  string
	Warnings int
	Errors   int
}

type deploymentLogCollector struct {
	Policy deploymentLogPolicy
	Owner  string
	Secret string
}

func (value deploymentLogPolicy) interval() int64 {
	if value.Interval == 0 {
		return 60
	}
	return value.Interval
}

func (m *Manager) logCollectorCredentials(sealed string) (write, read string, err error) {
	secret, err := m.open(sealed)
	if err != nil {
		return "", "", err
	}
	defer safe.ZeroMemory(secret)
	return hex.EncodeToString(secret), fmt.Sprintf("%x", sha256.Sum256(append([]byte("log-query-v1"), secret...))), nil
}

func logCollectorURL(node deploymentNode) string {
	return "http://" + net.JoinHostPort(deploymentNodeHost(node), collectorPort)
}

func (m *Manager) setDeploymentLogEnvironment(env map[string]string, app deploymentApp) error {
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	value, _, err := m.loadLogCollector()
	if err != nil {
		return err
	}
	if value.Policy.Node == "" {
		return nil
	}
	node, ok := state.Nodes[value.Policy.Node]
	if !ok {
		return errors.New("log collector node unavailable")
	}
	token, _, err := m.logCollectorCredentials(value.Secret)
	if err != nil {
		return err
	}
	env["LOG_COLLECTOR_URL"] = logCollectorURL(node)
	root := safe.NewSafeBufAndErase([]byte(token))
	defer root.Close()
	credential := collector.WriteCredential(root, app.ID)
	defer credential.Close()
	plain := credential.Open()
	defer plain.Close()
	env["LOG_COLLECTOR_TOKEN"] = string(plain.Data)
	env["LOG_COLLECTOR_APP"] = app.ID
	return nil
}

var collectorBinaryHash = sync.OnceValues(func() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	fp, err := file.Open(path)
	if err != nil {
		return "", err
	}
	defer fp.Close()
	h := sha256.New()
	_, err = io.Copy(h, fp)
	return hex.EncodeToString(h.Sum(nil)), err
})

func (m *Manager) reconcileLogCollector(ctx context.Context, state deploymentState, value deploymentLogCollector) error {
	if value.Owner == "" && value.Policy.Node == "" {
		return nil
	}
	if value.Owner == "" {
		return m.changeLogCollector(m.deploymentLeaseID, func(latest *deploymentLogCollector) error {
			if latest.Policy != value.Policy || latest.Owner != "" {
				return errDeploymentStateConflict
			}
			latest.Owner = value.Policy.Node
			return nil
		})
	}
	node, ok := state.Nodes[value.Owner]
	if !ok {
		return errors.New("log collector owner unavailable")
	}
	if node.localProcess() {
		if value.Policy.Node != "" {
			if value.Owner != value.Policy.Node {
				return errors.New("stop collector before moving")
			}

			return m.startLocalLogs(value)
		}
		m.localLogs.Lock()
		m.localLogs.stop()
		m.localLogs.Unlock()
		return m.changeLogCollector(m.deploymentLeaseID, func(latest *deploymentLogCollector) error {
			if latest.Owner != value.Owner || latest.Policy.Node != "" {
				return errDeploymentStateConflict
			}
			latest.Owner = ""
			return nil
		})
	}
	name := fmt.Sprintf("gateway-log-collector-%x", sha256.Sum256([]byte(m.config.Prefix)))[:30]
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	sshClient, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return err
	}
	defer sshClient.Close()
	stop := context.AfterFunc(ctx, func() { _ = sshClient.Close() })
	defer stop()
	if value.Policy.Node == "" {
		if err := deploymentExec(sshClient, nil, "sh", "-ec", `if docker container inspect "$1" >/dev/null 2>&1; then docker rm -f "$1" >/dev/null; fi`, "sh", name); err != nil {
			return err
		}
		return m.changeLogCollector(m.deploymentLeaseID, func(latest *deploymentLogCollector) error {
			if latest.Owner != value.Owner || latest.Policy.Node != "" {
				return errDeploymentStateConflict
			}
			latest.Owner = ""
			return nil
		})
	}
	if value.Policy.Node != value.Owner {
		return errors.New("log collector must be stopped before moving")
	}
	// Preserve the deployed executable across changes of Gateway leadership.
	// The pinned local copy remains in use until a new explicit configuration.
	address := net.JoinHostPort(deploymentNodeHost(node), collectorPort)
	indexPolicy, err := cast.ToJSON(value.Policy.Index)
	if err != nil {
		return err
	}
	zone, zoneFile := gatewayLogTimezone()
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte("daily-index-v18-call-topology-detail\n"+zone+"\n"+address+"\n"+collectorStorageDirectory+"\n"+value.Secret+"\n"+indexPolicy)))
	status, err := collectDeploymentResources(ctx, node, signer,
		"docker container inspect --format '{{.State.Running}} {{index .Config.Labels \"gateway.collector\"}}' "+deploymentQuote(name)+" 2>/dev/null || true")
	if err != nil || strings.TrimSpace(status) == "true "+fingerprint {
		return err
	}
	digest, err := collectorBinaryHash()
	if err != nil {
		return err
	}
	path, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := file.Open(path)
	if err != nil {
		return err
	}
	defer binary.Close()
	const install = `umask 077
dir="$HOME/.gateway-deployment/$1"
mkdir -p "$dir"
if [ ! -x "$dir/$2" ]; then
  temp=$(mktemp "$dir/.binary.XXXXXX")
  trap 'rm "$temp" 2>/dev/null || true' EXIT
  cat > "$temp"
  printf '%s  %s\n' "$2" "$temp" | sha256sum -c - >/dev/null
  chmod 755 "$temp"
  mv "$temp" "$dir/$2"
else
  cat >/dev/null
fi`
	if err := deploymentExec(sshClient, binary, "sh", "-ec", install, "sh", name, digest); err != nil {
		return err
	}
	write, read, err := m.logCollectorCredentials(value.Secret)
	if err != nil {
		return err
	}
	payload := []byte("TZ=" + zone + "\nLOG_COLLECTOR_TOKEN=" + write + "\nLOG_COLLECTOR_READ_TOKEN=" + read + "\nLOG_COLLECTOR_LISTEN=" + address + "\nLOG_COLLECTOR_DIRECTORY=/data\nLOG_COLLECTOR_INDEX=" + indexPolicy + "\n")
	defer safe.ZeroMemory(payload)
	const start = `umask 077
dir="$HOME/.gateway-deployment/$1"
envfile=$(mktemp "$dir/.env.XXXXXX")
trap 'rm "$envfile"' EXIT
cat > "$envfile"
image=gateway-log-collector-runtime:1
if ! docker image inspect "$image" >/dev/null 2>&1; then
  tar -cf - --files-from /dev/null | docker import - "$image" >/dev/null
fi
data="$4"
mkdir -p "$data"
test -w "$data"
data=$(readlink -f "$data")
test -d "$data"
if docker container inspect "$1" >/dev/null 2>&1; then docker rm -f "$1" >/dev/null; fi
docker run -d --name "$1" --restart unless-stopped --network host --label "gateway.collector=$3" \
  --env-file "$envfile" --mount "type=bind,src=$5,dst=/etc/localtime,readonly" --mount "type=bind,src=$data,dst=/data" --mount "type=bind,src=$dir/$2,dst=/gateway,readonly" \
  "$image" /gateway log-collector >/dev/null`
	return deploymentExec(sshClient, bytes.NewReader(payload), "sh", "-ec", start, "sh", name, digest, fingerprint, collectorStorageDirectory, zoneFile)
}

func (m *Manager) handleLogCollector(w http.ResponseWriter, r *http.Request) {
	switch {
	case (r.Method == http.MethodGet || r.Method == http.MethodPost) && r.URL.Path == "/api/log-collector/rebuild":
		m.handleLogIndexRebuild(w, r)
	case r.Method == http.MethodGet && (r.URL.Path == "/api/log-collector/topology" || r.URL.Path == "/api/log-collector/topology-stream"):
		m.handleCallTopology(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/log-collector":
		state, _, err := m.loadDeployments()
		if err != nil {
			http.Error(w, "collector configuration unavailable", 503)
			return
		}
		value, _, err := m.loadLogCollector()
		if err != nil {
			http.Error(w, "collector configuration unavailable", 503)
			return
		}
		zoneName, _ := gatewayLogTimezone()
		writeJSON(w, 200, map[string]any{"policy": value.Policy, "owner": value.Owner, "nodes": state.Nodes, "apps": logCollectorAppNames(state), "runtime": m.logCollectorRuntime(r.Context(), state, value), "date": time.Now().Format(time.DateOnly), "timeZone": zoneName})
	case r.Method == http.MethodPost && r.URL.Path == "/api/log-collector":
		policy, err := deploymentInput[deploymentLogPolicy](w, r)
		if err != nil || !policy.Index.Valid() || policy.interval() < 60 || policy.interval() > 86400 || policy.interval()%60 != 0 || policy.Warnings < 0 || policy.Errors < 0 {
			http.Error(w, "invalid collector settings", 400)
			return
		}
		state, _, err := m.loadDeployments()
		if err != nil {
			http.Error(w, "deployment configuration unavailable", 503)
			return
		}
		err = m.changeLogCollector("", func(value *deploymentLogCollector) error {
			if policy.Node != "" {
				if _, ok := state.Nodes[policy.Node]; !ok {
					return errors.New("unknown collector node")
				}
				if value.Owner != "" && value.Owner != policy.Node {
					return errors.New("stop the current collector before moving")
				}
				if value.Secret == "" {
					raw := safe.MakeSafeToken(32)
					defer safe.ZeroMemory(raw)
					var err error
					value.Secret, err = m.seal(raw)
					if err != nil {
						return err
					}
				}
			}
			value.Policy = policy
			return nil
		})
		if err != nil {
			http.Error(w, err.Error(), 409)
			return
		}
		writeJSON(w, 200, policy)
	case r.Method == http.MethodPost && r.URL.Path == "/api/log-collector/refresh":
		m.refreshLogApplications(w)
	case r.Method == http.MethodGet && (r.URL.Path == "/api/log-collector/recent" || r.URL.Path == "/api/log-collector/tail"):
		m.recentApplicationLogs(w, r, nil)
	case r.Method == http.MethodGet && r.URL.Path == "/api/log-collector/events":
		state, _, err := m.loadDeployments()
		if err != nil {
			http.Error(w, "collector configuration unavailable", 503)
			return
		}
		q := r.URL.Query()
		app := q.Get("app")
		if _, exists := state.Apps[app]; !exists {
			http.Error(w, "unknown application", 404)
			return
		}
		value, _, err := m.loadLogCollector()
		if err != nil {
			http.Error(w, "collector configuration unavailable", 503)
			return
		}
		result, err := m.logCollectorEvents(r.Context(), state, value, app, cast.Int64(q.Get("from")), cast.Int64(q.Get("to")), state.Apps[app].LogAlert.normal().Interval, 100)
		if err != nil {
			http.Error(w, "log collector unavailable", 503)
			return
		}
		writeJSON(w, 200, result)
	default:
		http.Error(w, "method not allowed", 405)
	}
}

func logCollectorAppNames(state deploymentState) map[string]string {
	apps := make(map[string]string, len(state.Apps))
	for id, app := range state.Apps {
		apps[id] = app.Service
	}
	return apps
}

func (m *Manager) logCollectorEvents(ctx context.Context, state deploymentState, value deploymentLogCollector, app string, from, to, interval int64, limit int) (collector.EventResult, error) {
	node, ok := state.Nodes[value.Policy.Node]
	if !ok {
		return collector.EventResult{}, errors.New("collector disabled")
	}
	_, read, err := m.logCollectorCredentials(value.Secret)
	if err != nil {
		return collector.EventResult{}, err
	}
	token := safe.NewSafeBufAndErase([]byte(read))
	defer token.Close()
	client := collector.Client{URL: logCollectorURL(node), Token: token}
	return client.Events(ctx, app, from, to, interval, limit)
}

func (m *Manager) runLogCollectorWorker(ctx context.Context) error {
	return m.withDeploymentLease(ctx, "log-collector-lease", func(ctx context.Context) error {
		state, _, err := m.loadDeployments()
		if err != nil {
			return err
		}
		m.runLogCollectorMaintenance(ctx, state)
		return nil
	})
}

func (m *Manager) runLogCollectorMaintenance(ctx context.Context, state deploymentState) {
	value, _, err := m.loadLogCollector()
	if err != nil {
		log.Warning("log collector settings unavailable", "error", err.Error())
		return
	}
	if err := m.reconcileLogCollector(ctx, state, value); err != nil {
		log.Warning("log collector deployment unavailable", "error", err.Error())
		return
	}
	if value.Policy.Node != "" {
		m.evaluateLogAlerts(ctx, state, value)
	}
}

// Keep collector policy separate from application state so older Gateway
// binaries can still publish applications during a rolling Gateway upgrade.
func (m *Manager) loadLogCollector() (deploymentLogCollector, string, error) {
	var value deploymentLogCollector
	var raw string
	if m.rd != nil {
		result := m.rd.Do("GET", m.deploymentRedisKey("log-collector"))
		if result.Error != nil {
			return value, "", result.Error
		}
		raw = result.String()
	} else {
		var err error
		raw, err = file.Read(filepath.Join(m.config.DataDir, "deployment", "log-collector.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return value, "", err
		}
	}
	if raw == "" {
		return value, raw, nil
	}
	err := cast.UnmarshalJSON([]byte(raw), &value)
	return value, raw, err
}

func (m *Manager) changeLogCollector(lease string, change func(*deploymentLogCollector) error) error {
	m.deploymentMu.Lock()
	defer m.deploymentMu.Unlock()
	for range 8 {
		value, previous, err := m.loadLogCollector()
		if err != nil {
			return err
		}
		if err := change(&value); err != nil {
			return err
		}
		data, err := cast.ToJSONBytes(value)
		if err != nil {
			return err
		}
		if m.rd != nil {
			key := m.deploymentRedisKey("log-collector")
			script, args := stateCAS, []any{1, key, previous, string(data)}
			if lease != "" {
				script = deploymentOwnedCAS
				args = []any{2, key, m.deploymentRedisKey("log-collector-lease"), previous, string(data), lease}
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
		dir := filepath.Join(m.config.DataDir, "deployment")
		if err := file.Mkdir(dir); err != nil {
			return err
		}
		fp, err := os.CreateTemp(dir, ".log-collector-*")
		if err != nil {
			return err
		}
		defer os.Remove(fp.Name())
		_, writeErr := fp.Write(data)
		if err := errors.Join(writeErr, fp.Sync(), fp.Close()); err != nil {
			return err
		}
		return file.Move(fp.Name(), filepath.Join(dir, "log-collector.json"))
	}
	return errDeploymentStateConflict
}

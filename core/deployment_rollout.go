package gateway

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/gateway/core/internal/health"
	"github.com/api-go/safe"
	"github.com/api-go/service"
	"golang.org/x/crypto/ssh"
)

func (app deploymentApp) validate() error {
	if err := app.validateProcess(); err != nil {
		return err
	}
	rule := app.LogAlert.normal()
	if rule.Interval < 60 || rule.Interval > 3600 || rule.Interval%60 != 0 || rule.Errors < 1 || rule.Errors > 100000 || rule.Failures < 1 || rule.Failures > 20 || rule.Recoveries < 1 || rule.Recoveries > 20 {
		return errors.New("invalid application log alert rule")
	}
	if !deploymentNameValid(app.ID) || app.Image == "" || strings.HasPrefix(app.Image, "-") ||
		strings.ContainsAny(app.Image, " \t\n\r\x00") ||
		(app.Tag != "" && !deploymentNameValid(app.Tag)) || app.Replicas < 0 || app.Replicas > 100 ||
		(app.Pinned && app.Replicas > 1) {
		return errors.New("invalid deployment application")
	}
	if app.CPUMilli < 0 || app.CPUMilli > 1000000 || app.MemoryMiB < 0 || app.MemoryMiB > 10000000 {
		return errors.New("invalid Docker CPU or memory quota")
	}
	if app.MaxReplicas < 0 || app.MaxReplicas > 100 ||
		(app.MaxReplicas > 0 && app.MaxReplicas < app.Replicas) || app.Concurrency < 0 || app.Concurrency > 100000 {
		return errors.New("invalid instance range or target concurrency")
	}
	if app.MaxReplicas > app.Replicas && (app.Replicas < 1 || app.Pinned || !deploymentNameValid(app.Service)) {
		return errors.New("variable instance counts require a Discover service and at least one instance")
	}
	if app.StartTimeout < 0 || app.StartTimeout > 300 || app.DrainTimeout < 0 || app.DrainTimeout > 300 {
		return errors.New("deployment timeouts must be at most 300 seconds")
	}
	if app.ID == ingressCaller || app.Service == ingressCaller {
		return errors.New("reserved ingress caller identity")
	}
	for caller, level := range app.Callers {
		if !deploymentNameValid(caller) || caller == app.ID || caller == app.Service || level < 1 {
			return errors.New("invalid service caller or authorization level")
		}
	}
	ports := map[int]bool{}
	for _, port := range app.Ports {
		if (port.Container == 0) != (app.Ports[0].Container == 0) {
			return errors.New("use either direct listener ports or explicit host:container mappings")
		}
		if port.Host < 1 || port.Host > 65535 || port.Container < 0 || port.Container > 65535 || ports[port.Host] {
			return errors.New("invalid or duplicate Docker port")
		}
		ports[port.Host] = true
	}
	switch app.HealthProtocol {
	case "", "http":
	case "tcp":
		if app.HealthURL != "" {
			return errors.New("TCP health checks use a port, not a URL")
		}
		if app.Replicas != 0 && app.HealthPort == 0 && len(app.Ports) == 0 {
			return errors.New("TCP health checks require a health port or published port")
		}
	default:
		return errors.New("invalid health protocol")
	}
	if app.Replicas != 0 && app.HealthPort == 0 && len(app.Ports) == 0 && app.HealthURL == "" && app.Service == "" {
		return errors.New("deployment requires an instance health port")
	}
	if app.HealthPort < 0 || app.HealthPort > 65535 {
		return errors.New("invalid instance health port")
	}
	for _, mount := range app.Mounts {
		if filepath.Clean(mount.Target) == "/app/env.yaml" && strings.TrimSpace(app.Files["env.yaml"]) != "" && !app.EnvTemplate {
			return errors.New("remove the /app/env.yaml bind mount before publishing Gateway-managed env.yaml")
		}
		if (!mount.ReadOnly && !app.Pinned) || !filepath.IsAbs(mount.Source) || !filepath.IsAbs(mount.Target) ||
			strings.ContainsAny(mount.Source+mount.Target, ",\x00\n") ||
			mount.Target == "/" || mount.Target == "/app" || mount.Target == "/config" || mount.Target == "/logs" {
			return errors.New("local mounts require absolute paths; writable mounts require a single pinned instance")
		}
	}
	for name := range app.Files {
		if !deploymentFilePathValid(name) || strings.ContainsAny(name, ":\r\n") {
			return errors.New("invalid application configuration path")
		}
	}
	return nil
}

type deploymentPublishInput struct {
	refresh             bool
	ID                  string
	App                 *deploymentApp
	Rollback            string
	ExistingServiceRoot string
}

func (m *Manager) scheduleDeployment(input deploymentPublishInput) error {
	id := input.ID
	if input.App != nil && id == "" {
		id = input.App.ID
	}
	var previous *deploymentRelease
	revision := fmt.Sprintf("%x", safe.MakeSafeToken(10))
	err := m.changeDeployments(func(state *deploymentState) error {
		app, ok := state.Apps[id]
		previous = nil
		last := state.Releases[id]
		if input.refresh {
			if !last.Done || last.Error != "" || len(last.Nodes) == 0 {
				return errors.New("application has no completed running release")
			}
			app, ok = last.App, true
			previous = &last
		}
		if input.App != nil && input.App.ID == id && input.Rollback == "" {
			app, ok = *input.App, true
		}
		if input.Rollback != "" {
			ok = false
			for _, entry := range state.ReleaseHistory[id] {
				if entry.Done && entry.App.Revision == input.Rollback {
					previous = &entry
					app, ok = entry.App, true
					break
				}
			}
		}
		if !ok {
			return errors.New("deployment application not found")
		}
		if len(last.Nodes) > 0 && (last.App.Image == "process") != (app.Image == "process") {
			return errors.New("scale to zero before switching runtime")
		}
		if previous == nil {
			var err error
			app, err = deploymentPreserveRegistryFile(state.Apps[id], app)
			if err != nil {
				return err
			}
		}
		if err := app.validate(); err != nil {
			return err
		}
		if last.ScalePending != nil || last.App.Revision != "" && !last.Done && last.Error == "" {
			return errors.New("deployment is already running")
		}
		if app.MaxReplicas > app.Replicas {
			for other, release := range state.Releases {
				if other != id && release.App.Service == app.Service && len(release.Nodes) > 0 {
					return errors.New("autoscaling requires a dedicated Discover service")
				}
			}
		}
		ids := append([]string(nil), app.Nodes...)
		count := app.Replicas
		if input.refresh {
			ids = nil
			for _, node := range last.Nodes {
				ids = append(ids, node.ID)
			}
			count = len(ids)
		}
		if len(ids) == 0 && !app.Pinned {
			for nodeID, n := range state.Nodes {
				if n.localProcess() {
					continue
				}
				ids = append(ids, nodeID)
			}
			sort.Slice(ids, func(i, j int) bool {
				left, right := state.Nodes[ids[i]], state.Nodes[ids[j]]
				if left.CPU != right.CPU {
					return left.CPU > right.CPU
				}
				if left.MemoryKiB != right.MemoryKiB {
					return left.MemoryKiB > right.MemoryKiB
				}
				return ids[i] < ids[j]
			})
		}
		instanceNames := m.rd == nil
		if m.rd != nil {
			samples, complete := m.deploymentScaleSamples()
			instanceNames = complete
			for _, sample := range samples {
				instanceNames = instanceNames && sample.InstanceIdentity
			}
		}
		if !instanceNames {
			for _, node := range last.Nodes {
				if node.InstanceID != "" {
					return errors.New("update all Gateway members before changing an instance-managed deployment")
				}
			}
		}
		// Discover instances on dynamic ports can start alongside the previous release.
		// Keep fixed-port slots in place so Docker can reuse their host ports.
		overlap := instanceNames && app.discoverHealth() && !app.Pinned
		slots := map[string][]deploymentNode{}
		for _, node := range last.Nodes {
			slots[node.ID] = append(slots[node.ID], node)
		}
		seen := map[string]bool{}
		var candidates []deploymentNode
		for _, nodeID := range ids {
			node, ok := state.Nodes[nodeID]
			if !ok || (seen[nodeID] && !input.refresh) {
				return errors.New("unknown or duplicate deployment node")
			}
			if seen[nodeID] {
				continue
			}
			seen[nodeID] = true
			if node.localProcess() && app.Image != "process" {
				return errors.New("Docker applications require Docker nodes")
			}
			if !deploymentHasCapacity(*state, app, node) {
				continue
			}
			if node.Fingerprint == "" {
				return errors.New("verify the Docker node SSH fingerprint before publishing")
			}
			candidates = append(candidates, node)
		}
		repeat := instanceNames && app.discoverHealth() && !app.Pinned && app.MaxReplicas <= app.Replicas
		nodes := make([]deploymentNode, 0, count)
		copies := map[string]int{}
		seen = map[string]bool{}
		for len(nodes) < count {
			before := len(nodes)
			for _, candidate := range candidates {
				if len(nodes) == count {
					break
				}
				copied := copies[candidate.ID]
				reserved := copied + 1
				if overlap {
					reserved += len(slots[candidate.ID])
				}
				if !deploymentHasSlots(*state, app, candidate, reserved) {
					continue
				}
				node := candidate
				if !overlap && copied < len(slots[node.ID]) {
					node.InstanceID = slots[node.ID][copied].InstanceID
				} else if instanceNames {
					node.InstanceID = service.IDMaker.Get(10)
				}
				nodes = append(nodes, node)
				seen[node.ID] = true
				copies[node.ID]++
			}
			if !repeat || len(nodes) == before {
				break
			}
		}
		if len(nodes) != count {
			return errors.New("insufficient Docker capacity for requested replicas")
		}
		for _, node := range nodes {
			if app.discoverHealth() {
				continue
			}
			if _, err := app.healthAddress(node); err != nil {
				return err
			}
		}
		if m.rd != nil {
			for _, previous := range append(append([]deploymentNode(nil), last.Previous...), last.Nodes...) {
				if seen[previous.ID] {
					continue
				}
				samples, complete := m.deploymentScaleSamples()
				if !complete {
					return errors.New("Gateway traffic snapshots are incomplete; retry the publication")
				}
				for _, sample := range samples {
					if !sample.RolloutDrain {
						return errors.New("moving instances requires every active Gateway to support rollout draining")
					}
				}
				break
			}
		}
		if input.ExistingServiceRoot != "" {
			if previous != nil || input.App == nil || len(nodes) == 0 {
				return errors.New("service root import requires a new running release with application configuration")
			}
			if err := importDeploymentServiceRoot(state, app, input.ExistingServiceRoot); err != nil {
				return err
			}
		}
		var serviceConfig string
		if previous != nil {
			serviceConfig = previous.ServiceConfig
		} else if len(nodes) > 0 {
			var err error
			serviceConfig, err = m.deploymentCredentialConfig(state, app)
			if err != nil {
				return err
			}
		}
		if m.rd != nil && len(nodes) > 0 {
			samples, complete := m.deploymentScaleSamples()
			if !complete {
				return errors.New("Gateway deployment capabilities are temporarily unavailable; retry the publication")
			}
			for _, sample := range samples {
				if !sample.EnvironmentRollout || !sample.DefaultFileLogs {
					return errors.New("update all active Gateways before publishing with managed environment and default file logs")
				}
			}
		}
		if last.Done && last.App.Revision != "" {
			state.ReleaseHistory[id] = append(state.ReleaseHistory[id], last)
			state.trimHistory(id, m.config.VersionRetentionCount)
		}
		var retired []deploymentNode
		for _, node := range last.Retired {
			if !seen[node.ID] {
				retired = append(retired, node)
			}
		}
		app.Revision = ""
		if !input.refresh {
			state.Apps[id] = app
		}
		app.Revision = revision
		state.Releases[id] = deploymentRelease{Started: time.Now(), App: app, Nodes: nodes, ServiceConfig: serviceConfig, Previous: append(last.Previous, last.Nodes...), Retired: retired}
		return nil
	})
	if err == nil && m.rd != nil {
		m.rd.Do("PUBLISH", m.deploymentRedisKey("notify"), id)
	}
	return err
}

func (app deploymentApp) discoverHealth() bool {
	return app.HealthProtocol != "tcp" && len(app.Ports) == 0 && app.HealthPort == 0 && app.Service != "" &&
		(app.HealthURL == "" || strings.HasPrefix(app.HealthURL, "/") && !strings.HasPrefix(app.HealthURL, "//"))
}

func (app deploymentApp) healthAddress(node deploymentNode) (string, error) {
	host, _, _ := net.SplitHostPort(node.Address)
	port := app.HealthPort
	if port == 0 && len(app.Ports) != 0 {
		port = app.Ports[0].Host
	}
	authority := net.JoinHostPort(host, cast.String(port))
	if app.HealthProtocol == "tcp" {
		if host == "" || port < 1 || port > 65535 {
			return "", errors.New("invalid TCP health address")
		}
		return authority, nil
	}
	path := app.HealthURL
	if path == "" {
		path = "/healthz"
	}
	if strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "//") {
		if port == 0 {
			return "", errors.New("relative instance health URL requires a published port")
		}
		path = "http://" + authority + path
	} else {
		path = strings.ReplaceAll(path, "{address}", authority)
	}
	target, err := url.Parse(path)
	if err != nil || target.User != nil || target.Hostname() != host || target.Fragment != "" ||
		(target.Scheme != "http" && target.Scheme != "https") ||
		(target.Port() != "" && cast.Int(target.Port()) <= 0) {
		return "", errors.New("health URL must point directly to the Docker node")
	}
	return target.String(), nil
}

func deploymentSSH(ctx context.Context, node deploymentNode, signer ssh.Signer) (*ssh.Client, error) {
	conn, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", node.Address)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	config := &ssh.ClientConfig{
		User: "docker", Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if ssh.FingerprintSHA256(key) != node.Fingerprint {
				return errors.New("Docker node SSH fingerprint changed")
			}
			return nil
		},
	}
	transport, chans, reqs, err := ssh.NewClientConn(conn, node.Address, config)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(transport, chans, reqs), nil
}

func deploymentExec(sshClient *ssh.Client, input io.Reader, args ...string) error {
	session, err := sshClient.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	session.Stdin = input
	for idx := range args {
		args[idx] = deploymentQuote(args[idx])
	}
	var stderr bytes.Buffer
	session.Stderr = &deploymentOutput{buffer: &stderr}
	if err := session.Run(strings.Join(args, " ")); err != nil {
		return fmt.Errorf("remote deployment command: %w: %s", err, stderr.String())
	}
	return nil
}

type deploymentOutput struct {
	buffer *bytes.Buffer
	limit  int
}

func (o *deploymentOutput) Write(data []byte) (int, error) {
	limit := o.limit
	if limit == 0 {
		limit = 4096
	}
	if remaining := limit - o.buffer.Len(); remaining > 0 {
		_, _ = o.buffer.Write(data[:min(len(data), remaining)])
	}
	return len(data), nil
}

func (m *Manager) deploymentBundle(app deploymentApp, output io.Writer) error {
	return m.writeDeploymentBundle(app, output, "")
}
func (m *Manager) writeDeploymentBundle(app deploymentApp, output io.Writer, skip string) error {
	archive := tar.NewWriter(output)
	useArtifactEnv := false
	if app.Tag != "" {
		root := m.deploymentVersionDir(app.ID, app.Tag)
		err := fs.WalkDir(os.DirFS(root), ".", func(name string, entry fs.DirEntry, err error) error {
			_, configFile := app.Files[name]
			if err != nil || entry.IsDir() || name == skip {
				return err
			}
			if name == "env.yaml" && app.EnvTemplate {
				useArtifactEnv = true
			} else if configFile {
				return err
			}
			f, err := file.Open(filepath.Join(root, filepath.FromSlash(name)))
			if err != nil {
				return err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return err
			}
			if !info.Mode().IsRegular() {
				return errors.New("deployment bundle requires regular files")
			}
			if err := archive.WriteHeader(&tar.Header{Name: "app/" + name, Size: info.Size(), Mode: int64(info.Mode().Perm()), ModTime: info.ModTime()}); err != nil {
				return err
			}
			_, err = io.Copy(archive, f)
			return err
		})
		if err != nil {
			return err
		}
	}

	for name, value := range app.Files {
		if name == "env.yaml" && useArtifactEnv {
			continue
		}
		if app.Tag != "" {
			if err := archive.WriteHeader(&tar.Header{Name: "app/" + name, Size: int64(len(value)), Mode: 0644}); err != nil {
				return err
			}
			if _, err := io.WriteString(archive, value); err != nil {
				return err
			}
			continue
		}
		if err := archive.WriteHeader(&tar.Header{Name: "config/" + name, Size: int64(len(value)), Mode: 0644}); err != nil {
			return err
		}
		if _, err := io.WriteString(archive, value); err != nil {
			return err
		}
	}
	return archive.Close()
}

func deploymentContainerName(app string, node deploymentNode) string {
	if node.InstanceID == "" {
		return "gateway-" + app
	}
	return app + "-" + node.InstanceID
}

func deploymentInstanceDirectory(app, revision string, node deploymentNode) string {
	base := ".gateway-deployment/" + app
	if node.InstanceID != "" {
		base += "/" + node.InstanceID
	}
	return base + "/" + revision
}

func (m *Manager) rolloutDeploymentNode(ctx context.Context, signer ssh.Signer, app deploymentApp, placement *deploymentNode) error {
	node := *placement
	client, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()

	if app.Image == "process" {
		return m.remoteProcess(ctx, client, app, placement)
	}
	name := deploymentContainerName(app.ID, node)
	dir := deploymentInstanceDirectory(app.ID, app.Revision, node)
	reader, writer := io.Pipe()
	defer reader.Close()
	go func() { _ = writer.CloseWithError(m.deploymentBundle(app, writer)) }()
	stage := `set -eu
dir="$HOME/$1"
if [ -d "$dir" ]; then cat >/dev/null; exit; fi
parent="${dir%/*}"
mkdir -p "$parent/logs"
temp="$(mktemp -d "$parent/.stage-XXXXXX")"
trap 'rm -rf "$temp"' EXIT HUP INT TERM
mkdir "$temp/app" "$temp/config"
tar -xf - -C "$temp"
mv -T "$temp" "$dir"
`
	if err := deploymentExec(client, reader, "sh", "-c", stage, "stage", dir); err != nil {
		return err
	}
	var previousEndpoints map[string]bool
	if app.discoverHealth() && node.InstanceID == "" {
		endpoints, err := m.deploymentDiscoverEndpoints(app.Service, node)
		if err != nil {
			return err
		}
		// Keep the pre-start snapshot across Gateway failover and retries.
		// A healthy endpoint already on this host cannot pass this revision's probe.
		snapshot := `"$HOME"/` + deploymentQuote(dir+"/.previous-endpoints")
		command := "snapshot=" + snapshot + `; if [ ! -e "$snapshot" ]; then printf %s ` +
			deploymentQuote(strings.Join(endpoints, "\n")) + ` > "$snapshot.tmp" && mv "$snapshot.tmp" "$snapshot" || exit; fi; cat "$snapshot"`
		previous, err := collectDeploymentResources(ctx, node, signer, command)
		if err != nil {
			return err
		}
		previousEndpoints = make(map[string]bool)
		for _, endpoint := range strings.Fields(previous) {
			previousEndpoints[endpoint] = true
		}
	}
	args := []string{"--name", name, "--label", "gateway.revision=" + app.Revision,
		"--label", "gateway.app=" + app.ID, "--label", "gateway.instance=" + node.InstanceID}
	if app.Tag != "" {
		args = append([]string{"--gateway-code", "--workdir", "/app"}, args...)
		hasRuntimeMount := false
		for _, mount := range app.Mounts {
			if filepath.Clean(mount.Target) == "/app/.run" {
				hasRuntimeMount = true
				break
			}
		}
		if !hasRuntimeMount {
			args = append(args, "--tmpfs", "/app/.run:rw,nosuid,nodev,mode=0755")
		}
	}
	if app.CPUMilli > 0 {
		args = append(args, "--cpus", fmt.Sprintf("%d.%03d", app.CPUMilli/1000, app.CPUMilli%1000))
	}
	if app.MemoryMiB > 0 {
		memory := fmt.Sprintf("%dm", app.MemoryMiB)
		args = append(args, "--memory", memory, "--memory-swap", memory)
	}
	args = append(args, "--restart", "unless-stopped")
	args = append(args, m.dockerDNSArgs()...)
	host, _, _ := net.SplitHostPort(node.Address)
	args = append(args, "-e", "DEPLOYMENT_NODE_IP="+host)
	if node.InstanceID != "" {
		args = append(args, "-e", "DEPLOYMENT_INSTANCE_ID="+node.InstanceID)
	}
	mapped := len(app.Ports) != 0 && app.Ports[0].Container != 0
	if len(app.Ports) != 0 {
		listener := app.Ports[0].Host
		if mapped {
			listener = app.Ports[0].Container
		}
		args = append(args, "-e", "DEPLOYMENT_INSTANCE_PORT="+cast.String(listener))
	}
	if mapped {
		for _, port := range app.Ports {
			args = append(args, "-p", fmt.Sprintf("%d:%d", port.Host, port.Container))
		}
	} else {
		args = append(args, "--network", "host")
	}
	_, zoneFile := gatewayLogTimezone()
	args = append(args, "--mount", "type=bind,src="+zoneFile+",dst=/etc/localtime,readonly", "-e", "TZ=:/etc/localtime")
	for _, mount := range app.Mounts {
		flag := "type=bind,src=" + mount.Source + ",dst=" + mount.Target
		if mount.ReadOnly {
			flag += ",readonly"
		}
		args = append(args, "--mount", flag)
	}
	args = append(args, app.Image)
	args = append(args, app.Command...)
	activate := []string{"sh", "-c", deploymentActivate, "activate", name, app.Revision, dir}
	if app.Tag == "" && len(app.Files) > 0 {
		activate = append(activate, app.Image)
	} else {
		activate = append(activate, "")
	}
	if app.Service != "" {
		args = append([]string{"--gateway-calls"}, args...)
	}
	var envReader io.Reader
	if app.runtimeEnv != nil {
		env := app.runtimeEnv.Open()
		defer env.Close()
		envReader = bytes.NewReader(env.Data)
	}
	if err := deploymentExec(client, envReader, append(activate, args...)...); err != nil {
		return err
	}
	endpoint, err := m.waitDeploymentHealth(ctx, app, node, previousEndpoints)
	if err != nil {
		if ctx.Err() == nil {
			if rollback := deploymentExec(client, nil, "sh", "-c", deploymentRestore, "restore", name, app.Revision); rollback != nil {
				return errors.Join(err, rollback)
			}
		}
		return err
	}
	placement.Endpoint = endpoint
	return deploymentExec(client, nil, "sh", "-c", deploymentCleanup, "cleanup", name)
}

const deploymentActivate = `set -eu
name=$1; revision=$2; dir=$3; config_image=$4; shift 4
cd "$HOME/$dir"
old="$name-previous"
calls=0
if [ "$1" = "--gateway-calls" ]; then calls=1; shift; fi
if [ -n "$config_image" ]; then
  docker image inspect "$config_image" >/dev/null 2>&1 || docker pull "$config_image" >/dev/null
  workdir="$(docker image inspect --format '{{.Config.WorkingDir}}' "$config_image")"
  workdir="${workdir%/}"
  find "$PWD/config" -type f -print > "$PWD/.config-files"
  while IFS= read -r source; do
    target="$workdir/${source#"$PWD/config/"}"
    set -- -v "$source:$target:ro" "$@"
  done < "$PWD/.config-files"
fi
current="$(docker inspect --format '{{index .Config.Labels "gateway.revision"}}' "$name" 2>/dev/null || true)"
if [ "$current" = "$revision" ]; then
  docker start "$name" >/dev/null
  exit
fi
if [ -n "$current" ]; then
  if docker inspect "$old" >/dev/null 2>&1; then docker rm -f "$old" >/dev/null; fi
  docker rename "$name" "$old"
fi
if docker inspect "$old" >/dev/null 2>&1; then docker stop "$old" >/dev/null; fi
if [ "$1" = "--gateway-code" ]; then shift; mkdir -p "$PWD/app/.run"; set -- -v "$PWD/app:/app:ro" "$@"; fi
umask 077
if [ "$calls" = 1 ]; then
  mkdir -p .managed/calls
  chmod 700 .managed
  chmod 2777 .managed/calls
  set -- -v "$PWD/.managed/calls:/run/gateway-calls" -e GATEWAY_CALLS_SOCKET=container "$@"
fi
envfile="$(mktemp "$PWD/.env.XXXXXX")"
trap 'rm "$envfile"' EXIT
cat > "$envfile"
if [ -s "$envfile" ]; then set -- --env-file "$envfile" "$@"; fi
if ! docker run -d -v "$PWD/../logs:/logs" "$@"; then
  docker rm -f "$name" >/dev/null 2>&1 || true
  if docker inspect "$old" >/dev/null 2>&1; then
    docker rename "$old" "$name"
    docker start "$name" >/dev/null
  fi
  exit 1
fi
`

const deploymentRestore = `set -eu
name=$1; expected=$2; old="$name-previous"
current="$(docker inspect --format '{{index .Config.Labels "gateway.revision"}}' "$name" 2>/dev/null || true)"
[ "$current" = "$expected" ] || exit 0
docker rm -f "$name" >/dev/null
if docker inspect "$old" >/dev/null 2>&1; then
  docker rename "$old" "$name"
  docker start "$name" >/dev/null
fi
`

const deploymentCleanup = `old="$1-previous"
if docker inspect "$old" >/dev/null 2>&1; then docker rm -f "$old" >/dev/null; fi
`

func (m *Manager) deploymentDiscoverEndpoints(name string, node deploymentNode) ([]string, error) {
	services, err := m.RegistryServices()
	if err != nil {
		return nil, err
	}
	host := deploymentNodeHost(node)
	var addresses []string
	for _, service := range services {
		if service.Name != name {
			continue
		}
		for _, instance := range service.Nodes {
			ip, _, err := net.SplitHostPort(instance.Address)
			if err == nil && ip == host {
				addresses = append(addresses, instance.Address)
			}
		}
	}
	return addresses, nil
}

func (m *Manager) waitDeploymentHealth(ctx context.Context, app deploymentApp, node deploymentNode, previousEndpoints map[string]bool) (string, error) {
	seconds := app.StartTimeout
	if seconds == 0 {
		seconds = 60
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	retry := time.NewTicker(time.Second)
	defer retry.Stop()
	host, _, _ := net.SplitHostPort(node.Address)
	endpoint := node.Address
	for {
		probes := []deploymentApp{app}
		if app.discoverHealth() {
			probes = nil
			services, _ := m.RegistryServices()
			for _, service := range services {
				if service.Name != app.Service {
					continue
				}
				for _, instance := range service.Nodes {
					ip, port, err := net.SplitHostPort(instance.Address)
					if err != nil || !instance.Alive || ip != host || (node.InstanceID == "" && previousEndpoints[instance.Address]) {
						continue
					}
					probe := app
					probe.HealthPort = cast.Int(port)
					probes = append(probes, probe)
				}
			}
		}
		for _, probe := range probes {
			var err error
			endpoint, err = probe.healthAddress(node)
			if err != nil {
				continue
			}
			if app.HealthProtocol == "tcp" {
				if health.TCP(ctx, endpoint, 3*time.Second) {
					return "", nil
				}
				continue
			}
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
			if err != nil {
				continue
			}
			if app.discoverHealth() && node.InstanceID != "" {
				request.Header.Set("X-Gateway-Instance-Probe", "1")
			}
			response, err := client.Do(request)
			if err != nil {
				continue
			}
			_ = response.Body.Close()
			if response.StatusCode >= 200 && response.StatusCode < 300 {
				if app.discoverHealth() && node.InstanceID != "" {
					if response.Header.Get("X-Gateway-Instance") != node.InstanceID {
						continue
					}
					return net.JoinHostPort(host, cast.String(probe.HealthPort)), nil
				}
				return "", nil
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("instance heartbeat failed at %s: %w", endpoint, ctx.Err())
		case <-retry.C:
		}
	}
}

func (m *Manager) deploymentRemoveNode(ctx context.Context, signer ssh.Signer, app deploymentApp, node deploymentNode) error {
	if node.localProcess() {
		m.stopProcess(app.ID, "")
		return nil
	}
	client, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	if app.Image == "process" {
		return deploymentExec(client, nil, "sh", "-c", processRemove, "stop", app.ID, "")
	}
	return deploymentExec(client, nil, "sh", "-c", `timeout=$1; shift
for name in "$@"; do
  if docker inspect "$name" >/dev/null 2>&1; then
    docker stop -t "$timeout" "$name" >/dev/null && docker rm "$name" >/dev/null || exit
  fi
done`, "remove", cast.String(app.drainSeconds()), deploymentContainerName(app.ID, node), deploymentContainerName(app.ID, node)+"-previous")
}

// A newer explicit release may have acquired this node while the drain was
// waiting. Match the revision and remove by container ID to protect its container.
func (m *Manager) stopDrainedDeployment(ctx context.Context, signer ssh.Signer, app deploymentApp, node deploymentNode) error {
	if node.localProcess() {
		m.stopProcess(app.ID, app.Revision)
		return nil
	}
	client, err := deploymentSSH(ctx, node, signer)
	if err != nil {
		return err
	}
	defer client.Close()
	stop := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stop()
	if app.Image == "process" {
		return deploymentExec(client, nil, "sh", "-c", processRemove, "stop", app.ID, app.Revision)
	}
	return deploymentExec(client, nil, "sh", "-c", `set -eu
container="$(docker inspect --format '{{.Id}} {{index .Config.Labels "gateway.revision"}}' "$1" 2>/dev/null || true)"
[ "${container#* }" = "$2" ] || exit 0
id="${container%% *}"
docker stop -t 20 "$id" >/dev/null
docker rm "$id" >/dev/null
`, "drain", deploymentContainerName(app.ID, node), app.Revision)
}

func (app deploymentApp) drainSeconds() int {
	if app.DrainTimeout > 0 {
		return app.DrainTimeout
	}
	return 30
}

package gateway

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/api-go/cast"
	"github.com/api-go/file"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"path/filepath"
	"strings"
	"time"
)

// A private working directory survives package replacements. A single atomic
// symlink selects the executable, configuration and environment as one revision.
const processSession = `set -eu
umask 077
export XDG_RUNTIME_DIR="/run/user/$(id -u)"
export DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus"
base="$HOME/.gateway-process/$1"
unit="gateway-$1.service"
ctl(){ systemctl --user "$@"; }
ctl show-environment >/dev/null || { echo "User systemd unavailable. Check loginctl enable-linger for the deployment account." >&2; exit 1; }
`
const processStage = processSession + `
mkdir -p "$base/work/logs" "$HOME/.config/systemd/user"
cd "$base"
if test -d "$2"; then cat >/dev/null; exit; fi
tmp=$(mktemp -d .stage-XXXXXX)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/app"
tar -xzf - -C "$tmp"
if test -n "$4"; then
 cp "current/app/$3" "$tmp/app/$3"
 test "$(sha256sum < "$tmp/app/$3" | cut -d ' ' -f1)" = "$4"
fi
test -x "$tmp/app/$3" || { echo "ZIP entry missing or not executable. Check executable bit and noexec on deployment home." >&2; exit 1; }
mv -T "$tmp" "$2"
`
const processActivate = processSession + `
cd "$base"
exec 9>lock
flock -w 10 9
old=$(readlink current || :)
if [ "$old" != "$2" ]; then printf '%s' "$old" > "$2/previous"; fi
cat > "$2/unit" <<END
# Gateway managed $1
[Unit]
Description=Gateway application $1
[Service]
Type=exec
WorkingDirectory=%h/.gateway-process/$1/work
ExecStart=/bin/sh %h/.gateway-process/$1/current/launch
Restart=$3
RestartSec=2
TimeoutStopSec=$4
KillMode=control-group
UMask=0077
[Install]
WantedBy=default.target
END
file="$HOME/.config/systemd/user/$unit"
if test -e "$file" && ! grep -qxF "# Gateway managed $1" "$file"; then exit 1; fi
ln -sfn "$2" next
mv -Tf next current
cp current/unit "$file.new"
mv -f "$file.new" "$file"
ctl daemon-reload
ctl enable "$unit"
ctl reset-failed "$unit" 2>/dev/null || :
ctl restart "$unit"
`
const processRestore = processSession + `
cd "$base"
exec 9>lock
flock -w 10 9
test "$(readlink current || :)" = "$2" || exit 0
prev=$(cat "$2/previous")
if test -n "$prev"; then
 ln -sfn "$prev" next
 mv -Tf next current
 cp current/unit "$HOME/.config/systemd/user/$unit"
 ctl daemon-reload
 ctl reset-failed "$unit" 2>/dev/null || :
ctl restart "$unit"
else
 ctl disable --now "$unit"
 rm -f current "$HOME/.config/systemd/user/$unit"
 ctl daemon-reload
fi
`
const processRemove = processSession + `
test -L "$base/current" || exit 0
cd "$base"
exec 9>lock
flock -w 10 9
if test -n "$2"; then test "$(readlink current)" = "$2" || exit 0; fi
ctl disable --now "$unit"
rm -f current "$HOME/.config/systemd/user/$unit"
ctl daemon-reload
`

func remoteLaunch(app deploymentApp, node deploymentNode) (string, error) {
	host, _, err := net.SplitHostPort(node.Address)
	if err != nil || !deploymentNameValid(app.ID) || !deploymentNameValid(app.Revision) || len(app.Command) == 0 {
		return "", errors.New("invalid process deployment")
	}
	var b strings.Builder
	b.WriteString(`set -eu
dir="$HOME/.gateway-process/` + app.ID + "/" + app.Revision + `/app"
if test -f "$dir/env.yaml"; then
 if test -e env.yaml && ! grep -q '^# Managed by Gateway\.$' env.yaml; then exit 1; fi
 { echo '# Managed by Gateway.'; cat "$dir/env.yaml"; } > .env.new
 mv -f .env.new env.yaml
elif test -f env.yaml && grep -q '^# Managed by Gateway\.$' env.yaml; then rm -f env.yaml; fi
`)
	env := app.Files["process.env"]
	if app.runtimeEnv != nil {
		v := app.runtimeEnv.Open()
		defer v.Close()
		env += "\n" + string(v.Data)
	}
	env += "\nDEPLOYMENT_NODE_IP=" + host + "\nDEPLOYMENT_INSTANCE_ID=" + node.InstanceID
	if len(app.Ports) > 0 {
		env += "\nDEPLOYMENT_INSTANCE_PORT=" + cast.String(app.Ports[0].Host)
	}
	if app.Service != "" {
		env += "\nGATEWAY_CALLS_SOCKET=1"
	}
	if app.CPUMilli > 0 {
		env += "\nGOMAXPROCS=" + cast.String((app.CPUMilli+999)/1000)
	}
	if app.MemoryMiB > 0 {
		env += "\nGOMEMLIMIT=" + cast.String(app.MemoryMiB) + "MiB"
	}
	for _, line := range strings.Split(env, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" || strings.Trim(k, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_") != "" || k[0] >= '0' && k[0] <= '9' {
			return "", errors.New("invalid environment key")
		}
		b.WriteString("export " + k + "=" + deploymentQuote(v) + "\n")
	}
	b.WriteString("export FILE=\"$PWD/logs/service.log\" LOG_FILE=\"$PWD/logs/service.log\"\nexec \"$dir/\"" + deploymentQuote(strings.TrimPrefix(app.Command[0], "./")))
	for _, arg := range app.Command[1:] {
		b.WriteString(" " + deploymentQuote(arg))
	}
	return b.String() + " >>logs/console.log 2>&1\n", nil
}
func (m *Manager) remoteProcess(ctx context.Context, client *ssh.Client, app deploymentApp, node *deploymentNode) error {
	source, _, e := net.SplitHostPort(client.LocalAddr().String())
	if e != nil {
		return e
	}
	launch, e := remoteLaunch(app, *node)
	launch = "export DEPLOYMENT_GATEWAY_IP=" + deploymentQuote(source) + "\n" + launch
	if e != nil {
		return e
	}
	entry := strings.TrimPrefix(app.Command[0], "./")
	f, e := file.Open(filepath.Join(m.deploymentVersionDir(app.ID, app.Tag), entry))
	if e != nil {
		return e
	}
	hash := sha256.New()
	_, e = io.Copy(hash, f)
	info, statErr := f.Stat()
	f.Close()
	if e != nil || statErr != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return errors.New("invalid executable in deployment ZIP")
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	skip := ""
	if deploymentExec(client, nil, "sh", "-c", `set -eu; cd "$HOME/.gateway-process/$1/current/app";test -x "$2";test "$(sha256sum < "$2" | cut -d ' ' -f1)" = "$3"`, "cache", app.ID, entry, digest) == nil {
		skip = entry
	} else {
		digest = ""
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		zip, _ := gzip.NewWriterLevel(writer, gzip.BestSpeed)
		err := m.writeDeploymentBundle(app, zip, skip)
		err = errors.Join(err, zip.Close())
		writer.CloseWithError(err)
		done <- err
	}()
	e = deploymentExec(client, reader, "sh", "-c", processStage, "stage", app.ID, app.Revision, entry, digest)
	reader.Close()
	if err := <-done; e == nil {
		e = err
	}
	if e != nil {
		return e
	}
	if e = deploymentExec(client, strings.NewReader(launch), "sh", "-c", `set -eu;umask 077;cd "$HOME/.gateway-process/$1/$2"; cat > launch.new; mv -f launch.new launch`, "launch", app.ID, app.Revision); e != nil {
		return e
	}
	restart := "no"
	if app.AutoRestart {
		restart = "always"
	}
	e = deploymentExec(client, nil, "sh", "-c", processActivate, "activate", app.ID, app.Revision, restart, cast.String(app.drainSeconds()))
	if e == nil {
		node.Endpoint, e = m.waitDeploymentHealth(ctx, app, *node, nil)
	}
	if e != nil {
		deadline := time.AfterFunc(25*time.Second, func() { client.Close() })
		defer deadline.Stop()
		return errors.Join(e, deploymentExec(client, nil, "sh", "-c", processRestore, "restore", app.ID, app.Revision))
	}
	return nil
}

// Port selection is a preflight, never a reservation. Startup and health checks
// remain authoritative if another process races the bind.
func (m *Manager) availableProcessPort(ctx context.Context, id string, port int) (int, error) {
	state, _, err := m.loadDeployments()
	if err != nil {
		return 0, err
	}
	n, ok := state.Nodes[id]
	if !ok || n.Fingerprint == "" || port != 0 && (port < 1024 || port > 65535) {
		return 0, errors.New("invalid host or port")
	}
	if n.localProcess() {
		l, e := net.Listen("tcp", "127.0.0.1:"+cast.String(port))
		if e != nil {
			return 0, e
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port, nil
	}
	signer, e := m.deploymentSigner(state)
	if e != nil {
		return 0, e
	}
	cmd := processSession + "python3 -c " + deploymentQuote(`import socket,sys
with socket.socket() as s:
 s.bind(("",int(sys.argv[1])))
 print(s.getsockname()[1])`) + " " + cast.String(port)
	// Supply a constant label for the session's deployment directory.
	raw, e := collectDeploymentResources(ctx, n, signer, "set -- probe\n"+cmd)
	got := cast.Int(strings.TrimSpace(raw))
	if e != nil || got < 1024 || got > 65535 || port != 0 && port != got {
		return 0, errors.New("check SSH, user systemd, python3 and port availability")
	}
	return got, nil
}

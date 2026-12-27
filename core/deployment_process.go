package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

const processNodeID = "gw-local"

func (n deploymentNode) localProcess() bool {
	return n.ID == processNodeID && n.Address == "127.0.0.1:0" && n.Fingerprint == "local-process"
}
func (app deploymentApp) validateProcess() error {
	if app.Image != "process" {
		return nil
	}
	if app.Tag == "" || !app.Pinned || len(app.Nodes) != 1 || app.Nodes[0] != processNodeID || len(app.Command) == 0 || !deploymentNameValid(strings.TrimPrefix(app.Command[0], "./")) || len(app.Mounts) > 0 || app.Service != "" || app.MaxReplicas > 1 {
		return errors.New("local process requires a ZIP, a root executable and a single pinned local node")
	}
	for _, p := range app.Ports {
		if p.Container != 0 {
			return errors.New("local processes use direct listener ports")
		}
	}
	for name := range app.Files {
		if name != "process.env" {
			return errors.New("only process.env is supported as local process configuration")
		}
	}
	return nil
}

type managedProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	release deploymentRelease
}
type processSet struct {
	sync.Mutex
	closed  bool
	running map[string]*managedProcess
	retries map[string]time.Time
}

func (p *managedProcess) alive() bool {
	if p == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}
func (p *managedProcess) stop() {
	if !p.alive() {
		return
	}
	_ = p.cmd.Process.Signal(os.Interrupt)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(min(15, p.release.App.drainSeconds()))*time.Second)
	defer cancel()
	select {
	case <-p.done:
	case <-ctx.Done():
		_ = p.cmd.Process.Kill()
		<-p.done
	}
}
func (s *processSet) close() {
	s.Lock()
	defer s.Unlock()
	s.closed = true
	var wg sync.WaitGroup
	for _, p := range s.running {
		wg.Go(p.stop)
	}
	wg.Wait()
}
func (m *Manager) stopProcess(id, revision string) {
	s := &m.processes
	s.Lock()
	defer s.Unlock()
	p := s.running[id]
	if p == nil || revision != "" && p.release.App.Revision != revision {
		return
	}
	p.stop()
	delete(s.running, id)
}
func (m *Manager) processCommand(app deploymentApp, node deploymentNode) (*exec.Cmd, error) {
	if m.rd != nil || !node.localProcess() || app.Image != "process" || app.validate() != nil {
		return nil, errors.New("invalid process placement")
	}
	root, e := filepath.Abs(m.deploymentVersionDir(app.ID, app.Tag))
	if e != nil {
		return nil, e
	}
	path := filepath.Join(root, strings.TrimPrefix(app.Command[0], "./"))
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return nil, errors.New("missing or non-executable ZIP entry")
	}
	dir, e := filepath.Abs(filepath.Join(m.config.DataDir, "processes", app.ID))
	if e != nil {
		return nil, e
	}
	if e = os.MkdirAll(dir, 0700); e != nil {
		return nil, e
	}
	if e = file.Mkdir(filepath.Join(dir, "logs")); e != nil {
		return nil, e
	}
	cmd := exec.Command(path, app.Command[1:]...)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "HOME=" + dir, "DEPLOYMENT_NODE_IP=127.0.0.1", "DEPLOYMENT_INSTANCE_ID=" + node.InstanceID}
	if len(app.Ports) > 0 {
		cmd.Env = append(cmd.Env, "DEPLOYMENT_INSTANCE_PORT="+cast.String(app.Ports[0].Host))
	}
	for _, line := range strings.Split(app.Files["process.env"], "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok || key == "" || strings.ContainsAny(key, " \t\r\x00") {
			return nil, errors.New("invalid process.env")
		}
		cmd.Env = append(cmd.Env, line)
	}
	if app.runtimeEnv != nil {
		v := app.runtimeEnv.Open()
		defer v.Close()
		cmd.Env = append(cmd.Env, strings.Split(strings.TrimSpace(string(v.Data)), "\n")...)
	}
	logPath := filepath.Join(dir, "logs", "service.log")
	cmd.Env = append(cmd.Env, "FILE="+logPath, "LOG_FILE="+logPath)
	if app.CPUMilli > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GOMAXPROCS=%d", (app.CPUMilli+999)/1000))
	}
	if app.MemoryMiB > 0 {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GOMEMLIMIT=%dMiB", app.MemoryMiB))
	}
	return cmd, nil
}
func (m *Manager) launchProcess(ctx context.Context, r deploymentRelease, node *deploymentNode) error {
	app, e := m.deploymentRuntimeApp(r)
	if e != nil {
		return e
	}
	if app.runtimeEnv != nil {
		defer app.runtimeEnv.Close()
	}
	cmd, e := m.processCommand(app, *node)
	if e != nil {
		return e
	}
	out, e := os.OpenFile(filepath.Join(cmd.Dir, "logs", "console.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if e != nil {
		return e
	}
	defer out.Close()
	cmd.Stdout = out
	cmd.Stderr = out
	if e = cmd.Start(); e != nil {
		return e
	}
	cmd.Env = nil
	p := &managedProcess{cmd: cmd, done: make(chan struct{}), release: r}
	go func() { _ = cmd.Wait(); close(p.done) }()
	probe, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.done:
			cancel()
		case <-probe.Done():
		}
	}()
	endpoint, e := m.waitDeploymentHealth(probe, app, *node, nil)
	if e != nil || !p.alive() {
		p.stop()
		return errors.New("process failed health check; inspect application logs")
	}
	node.Endpoint = endpoint
	p.release.Nodes = []deploymentNode{*node}
	if m.processes.running == nil {
		m.processes.running = map[string]*managedProcess{}
	}
	m.processes.running[app.ID] = p
	return nil
}
func (m *Manager) rolloutProcess(ctx context.Context, r deploymentRelease, node *deploymentNode) error {
	s := &m.processes
	s.Lock()
	defer s.Unlock()
	if s.closed {
		return errors.New("manager closed")
	}
	old := s.running[r.App.ID]
	if old.alive() && old.release.App.Revision == r.App.Revision {
		if len(old.release.Nodes) == 1 {
			node.Endpoint = old.release.Nodes[0].Endpoint
		}
		return nil
	}
	if old == nil || !old.alive() {
		for _, port := range r.App.Ports {
			l, e := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port.Host))
			if e != nil {
				return e
			}
			l.Close()
		}
	}
	old.stop()
	if e := m.launchProcess(ctx, r, node); e != nil {
		if old != nil {
			prev := *node
			return errors.Join(e, m.launchProcess(ctx, old.release, &prev))
		}
		return e
	}
	return nil
}
func (m *Manager) restoreProcesses(ctx context.Context, state deploymentState) {
	if m.rd != nil {
		return
	}
	for id, r := range state.Releases {
		if !r.Done || r.Error != "" || r.App.Image != "process" || len(r.Nodes) != 1 || !r.Nodes[0].localProcess() {
			continue
		}
		s := &m.processes
		s.Lock()
		p := s.running[id]
		start := !s.closed && !p.alive() && (p == nil || r.App.AutoRestart) && time.Now().After(s.retries[id])
		if start {
			if s.retries == nil {
				s.retries = map[string]time.Time{}
			}
			s.retries[id] = time.Now().Add(15 * time.Second)
		}
		s.Unlock()
		if start {
			n := r.Nodes[0]
			_ = m.rolloutProcess(ctx, r, &n)
		}
	}
}
func (m *Manager) processMetrics(ctx context.Context) []deploymentContainerMetrics {
	s := &m.processes
	s.Lock()
	defer s.Unlock()
	var rows []deploymentContainerMetrics
	for id, p := range s.running {
		row := deploymentContainerMetrics{App: id, ID: cast.String(p.cmd.Process.Pid), Running: p.alive()}
		if row.Running {
			out, err := exec.CommandContext(ctx, "ps", "-p", row.ID, "-o", "%cpu=,rss=").Output()
			if fields := strings.Fields(string(out)); err == nil && len(fields) == 2 {
				cpu, mem := cast.Float64(fields[0]), cast.Float64(fields[1])*1024
				row.CPUPercent = &cpu
				row.MemoryBytes = &mem
			}
		}
		rows = append(rows, row)
	}
	return rows
}
func localResourceData(ctx context.Context) (string, error) {
	if runtime.GOOS == "linux" {
		b, e := exec.CommandContext(ctx, "sh", "-c", deploymentResourceCommands).Output()
		return string(b), e
	}
	if runtime.GOOS != "darwin" {
		return "", errors.New("host metrics unavailable")
	}
	b, e := exec.CommandContext(ctx, "sh", "-c", `ps -A -o %cpu= | awk -v cpus="$(sysctl -n hw.logicalcpu)" '{total+=$1} END {print "load",total/cpus}'
vm_stat | awk -v total="$(sysctl -n hw.memsize)" 'NR==1{size=$8} /^Pages free:|^Pages speculative:/{free+=$NF} END{print "memory",100*(1-free*size/total),int((total-free*size)/1024)}'
df -Pk . | awk 'NR==2{print "disk",$5,$3,$6}' | tr -d '%'`).Output()
	return string(b), e
}

var localMemoryKiB = sync.OnceValue(func() int64 {
	if runtime.GOOS == "darwin" {
		v, _ := exec.Command("sysctl", "-n", "hw.memsize").Output()
		return cast.Int64(strings.TrimSpace(string(v))) / 1024
	}
	if runtime.GOOS == "linux" {
		v, _ := file.Read("/proc/meminfo")
		fields := strings.Fields(v)
		if len(fields) > 1 && fields[0] == "MemTotal:" {
			return cast.Int64(fields[1])
		}
	}
	return 0
})

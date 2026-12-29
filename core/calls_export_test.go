package gateway

import (
	"context"
	"github.com/api-go/service/credential"
	"golang.org/x/crypto/ssh"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (m *Manager) TestLocalCaller(ctx context.Context, dir string) (func(bool), error) {
	root, e := credential.NewRoot(deploymentConfigAES.Load())
	if e != nil {
		return nil, e
	}
	sealed, e := m.seal([]byte("service:\n  AccessTokenRoot: " + root + "\n  AccessTokenCallers:\n    caller: 1\n"))
	if e != nil {
		return nil, e
	}
	node := deploymentNode{ID: processNodeID, Address: "127.0.0.1:0", Fingerprint: "local-process"}
	r := deploymentRelease{Done: true, Nodes: []deploymentNode{node}, App: deploymentApp{ID: "a", Service: "caller"}}
	target := deploymentRelease{Done: true, Nodes: r.Nodes, App: deploymentApp{ID: "b", Service: "target"}, ServiceConfig: sealed}
	state := deploymentState{Releases: map[string]deploymentRelease{"a": r}}
	proc, e := os.FindProcess(os.Getpid())
	if e != nil {
		return nil, e
	}
	local := &Manager{config: Config{DataDir: dir}, key: m.key}
	local.processes.running = map[string]*managedProcess{"a": {release: r, cmd: &exec.Cmd{Process: proc}, done: make(chan struct{})}}
	if e = os.MkdirAll(filepath.Join(dir, "processes", "a"), 0700); e != nil {
		return nil, e
	}
	return func(on bool) {
		if on {
			state.Releases["b"] = target
		} else {
			delete(state.Releases, "b")
		}
		local.syncLocalCalls(ctx, state)
	}, nil
}

func (m *Manager) TestRemoteGrantBatch(ctx context.Context, send func(string, []byte) error) error {
	root, e := credential.NewRoot(deploymentConfigAES.Load())
	if e != nil {
		return e
	}
	sealed, e := m.seal([]byte("service:\n  AccessTokenRoot: " + root + "\n  AccessTokenCallers:\n    caller: 1\n"))
	if e != nil {
		return e
	}
	nodes := []deploymentNode{{ID: "one", InstanceID: "a"}, {ID: "two", InstanceID: "b"}}
	r := deploymentRelease{Done: true, Nodes: nodes, App: deploymentApp{ID: "src", Service: "caller", Revision: "one"}}
	state := deploymentState{Releases: map[string]deploymentRelease{"src": r, "dst": {Done: true, Nodes: nodes[:1], App: deploymentApp{ID: "dst"}, ServiceConfig: sealed}}}
	batch := func() error {
		return m.remoteCallBatch(ctx, state, func(_ context.Context, r deploymentRelease, n deploymentNode, raw []byte) error {
			return send(n.InstanceID, raw)
		})
	}
	if e = batch(); e != nil {
		return e
	}
	if e = batch(); e != nil {
		return e
	}
	delete(state.Releases, "dst")
	return batch()
}

func SSHDeliveryForTest(ctx context.Context, addr, fp string, signer ssh.Signer) error {
	n := deploymentNode{Address: addr, Fingerprint: fp, InstanceID: "test"}
	conn, e := deploymentSSH(ctx, n, signer)
	if e != nil {
		return e
	}
	defer conn.Close()
	return deploymentExec(conn, strings.NewReader("fixture-body"), "sh", "-c", remoteCallScript, "calls", deploymentInstanceDirectory("demo", "r1", n), deploymentContainerName("demo", n), "r1")
}

func InstallProcessConfigForTest(dir string, files map[string]string) error {
	return installProcessConfig(dir, deploymentApp{Files: files})
}

func RemoteNativeTestScripts() ([]string, error) {
	app := deploymentApp{ID: "demo", Revision: "r1", Image: "process", Tag: "first", Pinned: true, Nodes: []string{"remote"}, Command: []string{"./server", "a b", "arg'$HOME"}, Files: map[string]string{"process.env": "EXAMPLE=sample"}, Ports: []deploymentPort{{Host: 19876}}}
	if err := app.validate(); err != nil {
		return nil, err
	}
	launch, err := remoteLaunch(app, deploymentNode{Address: "192.0.2.1:22"})
	return []string{launch, processStage, processActivate, processRestore, processRemove}, err
}

package gateway

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"sync"
	"time"

	"github.com/api-go/safe"
	"github.com/api-go/service"
	"golang.org/x/crypto/ssh"
)

type remoteCallKey struct{ id, revision, instance, address, fingerprint, caller string }
type remoteCallState struct {
	roots   map[string]string
	refresh time.Time
	retry   time.Time
}

func (m *Manager) syncRemoteCalls(ctx context.Context) error {
	return m.withDeploymentLease(ctx, "managed-calls-lease", func(ctx context.Context) error {
		state, _, err := m.loadDeployments()
		if err != nil || state.Key == "" {
			return err
		}
		var signer ssh.Signer
		var once sync.Once
		return m.remoteCallBatch(ctx, state, func(ctx context.Context, r deploymentRelease, n deploymentNode, raw []byte) error {
			once.Do(func() { signer, err = m.deploymentSigner(state) })
			if err != nil {
				return err
			}
			client, e := deploymentSSH(ctx, n, signer)
			if e != nil {
				return e
			}
			defer client.Close()
			stop := context.AfterFunc(ctx, func() { client.Close() })
			defer stop()
			if r.App.Image == "process" {
				return deploymentExec(client, bytes.NewReader(raw), "sh", "-c", processSession+`
 cd "$base"
 exec 9>lock
 flock -w 3 9
 test "$(readlink current)" = "$2"
 pid=$(ctl show "$unit" -p MainPID --value)
 cd work
 test -S ".calls-$pid"
 code=$(curl -q --noproxy '*' --max-time 3 --silent --unix-socket "./.calls-$pid" -X PUT --data-binary @- -o /dev/null -w '%{http_code}' http://localhost/calls)
 test "$code" = 204`, "calls", r.App.ID, r.App.Revision)
			}
			return deploymentExec(client, bytes.NewReader(raw), "sh", "-c", remoteCallScript, "calls", deploymentInstanceDirectory(r.App.ID, r.App.Revision, n), deploymentContainerName(r.App.ID, n), r.App.Revision)
		})
	})
}

// Only send a snapshot to the exact deployed instance and revision. Credentials
// travel on SSH stdin. Never use DNS/Discover records as management addresses.
const remoteCallScript = `set -eu
cd "$HOME/$1/.managed/calls"
test "$(docker inspect --format '{{index .Config.Labels "gateway.revision"}}' "$2")" = "$3"
test -S control.sock
code=$(curl -q --noproxy '*' --max-time 3 --silent --unix-socket ./control.sock -X PUT --data-binary @- -o /dev/null -w '%{http_code}' http://localhost/calls)
test "$code" = 204`

func (m *Manager) remoteCallBatch(ctx context.Context, state deploymentState, send func(context.Context, deploymentRelease, deploymentNode, []byte) error) error {
	s := &m.processes
	s.grantMu.Lock()
	defer s.grantMu.Unlock()
	grants, ok := m.localGrants(state)
	if !ok {
		return errors.New("invalid published grants")
	}
	next := map[remoteCallKey]*remoteCallState{}
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	var failures sync.Once
	var result error
	for id, r := range state.Releases {
		if !r.Done || r.Error != "" || r.App.Service == "" {
			continue
		}
		for _, n := range r.Nodes {
			if n.localProcess() {
				continue
			}
			key := remoteCallKey{id, r.App.Revision, n.InstanceID, n.Address, n.Fingerprint, r.App.Service}
			if next[key] != nil {
				continue
			}
			old := s.remote[key]
			if old == nil {
				old = &remoteCallState{}
			}
			next[key] = old
			roots := grants[r.App.Service]
			if time.Now().Before(old.retry) || time.Now().Before(old.refresh) && maps.Equal(roots, old.roots) {
				continue
			}
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				wg.Wait()
				return ctx.Err()
			}
			wg.Go(func() {
				defer func() { <-slots }()
				ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
				defer cancel()
				if e := sendRemoteTokens(ctx, r, n, roots, send); e != nil {
					old.retry = time.Now().Add(10 * time.Second)
					failures.Do(func() { result = errors.New("remote managed call delivery pending retry") })
					return
				}
				old.roots = maps.Clone(roots)
				old.refresh = time.Now().Add(time.Minute)
			})
		}
	}
	wg.Wait()
	s.remote = next
	return result
}
func sendRemoteTokens(ctx context.Context, r deploymentRelease, n deploymentNode, roots map[string]string, send func(context.Context, deploymentRelease, deploymentNode, []byte) error) error {
	tokens := map[string]string{}
	aes := deploymentConfigAES.Load()
	for name, root := range roots {
		if aes == nil {
			return errors.New("missing config AES")
		}
		token, e := deploymentCallerToken(&deploymentState{}, aes, root, r.App.Service, name)
		if e != nil {
			return e
		}
		tokens[name] = token
	}
	raw, e := service.EncodeManagedCalls(r.App.Service, tokens)
	if e != nil {
		return e
	}
	defer safe.ZeroMemory(raw)
	return send(ctx, r, n, raw)
}

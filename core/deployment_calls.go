package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"

	"github.com/api-go/discover"
	"github.com/api-go/log"
	"github.com/api-go/safe"
	"github.com/api-go/service"
	"github.com/api-go/service/credential"
)

type localGrant struct {
	sealed, root string
	callers      map[string]any
}

// Read grants from the published, sealed release. Draft changes must never
// authorize a running process. Keep the last snapshot during a target rollout.
func (m *Manager) localGrants(state deploymentState) (map[string]map[string]string, bool) {
	cache := map[string]localGrant{}
	grants := map[string]map[string]string{}
	for id, r := range state.Releases {
		if !r.Done || r.Error != "" {
			history := state.ReleaseHistory[id]
			if len(history) == 0 {
				continue
			}
			r = history[len(history)-1]
			if !r.Done || r.Error != "" {
				continue
			}
		}
		if len(r.Nodes) == 0 || r.ServiceConfig == "" {
			continue
		}
		grant := m.processes.grantCache[id]
		if grant.sealed != r.ServiceConfig {
			raw, e := m.open(r.ServiceConfig)
			if e != nil {
				return nil, false
			}
			doc, e := readDeploymentYAML(string(raw))
			safe.ZeroMemory(raw)
			if e != nil {
				return nil, false
			}
			svc, e := deploymentYAMLMap(doc, "service")
			if e != nil {
				return nil, false
			}
			root, _ := deploymentYAMLValue(svc, "AccessTokenRoot").(string)
			callers, _ := deploymentYAMLValue(svc, "AccessTokenCallers").(map[string]any)
			grant = localGrant{r.ServiceConfig, root, callers}
		}
		cache[id] = grant
		root, callers := grant.root, grant.callers
		name := deploymentServiceName(r.App)
		for caller, value := range callers {
			level, ok := value.(int)
			if !ok || level <= 0 || root == "" {
				return nil, false
			}
			if grants[caller] == nil {
				grants[caller] = map[string]string{}
			}
			if prev := grants[caller][name]; prev != "" && prev != root {
				return nil, false
			}
			grants[caller][name] = root
		}
	}
	m.processes.grantCache = cache
	return grants, true
}

func (m *Manager) syncLocalCalls(ctx context.Context, state deploymentState) {
	m.processes.grantMu.Lock()
	defer m.processes.grantMu.Unlock()
	grants, ok := m.localGrants(state)
	if !ok && !m.processes.grantError {
		log.Warning("local grant configuration invalid; preserving active calls")
	}
	m.processes.grantError = !ok
	if !ok {
		return
	}
	if !m.updateIngressCalls(grants[ingressCaller]) {
		log.Warning("gateway inbound service grants unavailable")
	}
	if m.rd != nil {
		return
	}
	s := &m.processes
	s.Lock()
	running := maps.Clone(s.running)
	s.Unlock()
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for id, p := range running {
		r := state.Releases[id]
		if !p.alive() || !r.Done || r.Error != "" || r.App.Service == "" || r.App.Revision != p.release.App.Revision || len(r.Nodes) != 1 || !r.Nodes[0].localProcess() {
			continue
		}
		socket := filepath.Join(m.config.DataDir, "processes", id, fmt.Sprintf(".calls-%d", p.cmd.Process.Pid))
		if info, e := os.Lstat(socket); e != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm()&0077 != 0 {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			p.pushCalls(ctx, socket, r.App.Service, grants[r.App.Service])
		})
	}
	wg.Wait()
}

func (p *managedProcess) pushCalls(ctx context.Context, socket, caller string, roots map[string]string) {

	desired := map[string]string{}
	for target, root := range roots {
		desired[target] = fmt.Sprintf("%x", sha256.Sum256([]byte(root)))
	}
	if p.appliedCalls != nil && maps.Equal(p.appliedCalls, desired) {
		return
	}
	tokens := map[string]string{}
	aes := deploymentConfigAES.Load()
	for target, root := range roots {
		if aes == nil {
			return
		}
		token, e := deploymentCallerToken(&deploymentState{}, aes, root, caller, target)
		if e != nil {
			return
		}
		tokens[target] = token
	}
	err := service.PushLocalCalls(ctx, socket, caller, tokens)
	if err != nil && !p.callFailed {
		log.Warning("local call update pending retry", "service", caller)
	}
	p.callFailed = err != nil
	if err == nil {
		p.appliedCalls = desired
	}
}

// Reserved caller for this gateway's Discover reverse proxy. Use the same
// service credential and hot-update path as deployed callers.
const ingressCaller = "gateway-ingress"

func (m *Manager) updateIngressCalls(roots map[string]string) bool {
	if maps.Equal(roots, m.ingressRoots) {
		return true
	}
	set := map[string]string{}
	var remove []string
	for target, root := range roots {
		if m.ingressRoots[target] == root {
			continue
		}
		token, e := credential.Derive(deploymentConfigAES.Load(), root, ingressCaller, target)
		if e != nil {
			return false
		}
		scheme := "http:"
		// Respect the configured reverse proxy deadline for managed Discover
		// targets as well as direct origins. Leave the SDK default when unset.
		if m.server != nil && m.server.Config.RedirectTimeout > 0 {
			scheme = fmt.Sprintf("http:%dms:", m.server.Config.RedirectTimeout)
		}
		set[target] = scheme + string(token)
		safe.ZeroMemory(token)
	}
	for target := range m.ingressRoots {
		if roots[target] == "" {
			remove = append(remove, target)
		}
	}
	if discover.UpdateCalls(set, remove) != nil {
		return false
	}
	m.ingressRoots = maps.Clone(roots)
	return true
}

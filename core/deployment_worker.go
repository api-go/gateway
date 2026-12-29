package gateway

import (
	"context"
	"errors"
	"os"
	"sort"
	"time"

	"github.com/api-go/file"
)

const renewDeploymentLease = `
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call('EXPIRE', KEYS[1], 20)`

const claimDeploymentLease = `
local current = redis.call('GET', KEYS[1])
if current and current ~= ARGV[1] then return 0 end
redis.call('SET', KEYS[1], ARGV[1], 'EX', 20)
return 1`

func (m *Manager) runDeploymentWorker(ctx context.Context) error {
	return m.withDeploymentLease(ctx, "rollout-lease", m.runDeploymentStep)
}

// In clustered mode only a lease holder may run the task and commit progress.
func (m *Manager) withDeploymentLease(ctx context.Context, name string, run func(context.Context) error) error {
	if m.rd != nil {
		key := m.deploymentRedisKey(name)
		token := m.deploymentLeaseID
		claim := m.rd.Do("EVAL", claimDeploymentLease, 1, key, token)
		if claim.Error != nil || !claim.Bool() {
			return claim.Error
		}
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			renew := time.NewTicker(5 * time.Second)
			defer renew.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-renew.C:
					result := m.rd.Do("EVAL", renewDeploymentLease, 1, key, token)
					if result.Error != nil || !result.Bool() {
						cancel()
						return
					}
				}
			}
		}()
		defer func() {
			cancel()
			<-done
		}()
		return run(ctx)
	}
	return run(ctx)
}

func (m *Manager) runDeploymentStep(ctx context.Context) error {
	state, _, err := m.loadDeployments()
	if err != nil {
		return err
	}
	if state.Key == "" {
		return nil
	}
	m.restoreProcesses(ctx, state)
	if m.rd == nil {
		m.syncLocalCalls(ctx, state)
	}
	ids := make([]string, 0, len(state.Releases))
	for id, release := range state.Releases {
		if !release.Done && release.Error == "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		release := state.Releases[id]
		if err := ctx.Err(); err != nil {
			return err
		}
		if release.App.Tag != "" && len(release.Nodes) != 0 {
			ready, err := m.deploymentReadyForRollout(release.App)
			if err != nil {
				return err
			}
			if !ready {
				continue
			}
		}
		before := release
		stepErr := m.applyDeploymentStep(ctx, state, &release)
		if stepErr == nil && release.Finished == before.Finished && release.Done == before.Done &&
			len(release.Previous) == len(before.Previous) && release.DrainStartedAt == before.DrainStartedAt {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if stepErr != nil {
			release.Error = stepErr.Error()
		}
		return m.changeDeploymentsOwned(m.deploymentLeaseID, func(latest *deploymentState) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if latest.Releases[id].App.Revision != release.App.Revision {
				return errDeploymentStateConflict
			}
			latest.Releases[id] = release
			return nil
		})
	}
	return m.reconcileDeploymentScale(ctx, state)
}

func (m *Manager) deploymentReadyForRollout(app deploymentApp) (bool, error) {
	if m.rd != nil {
		id := app.ID + "/" + app.Tag
		threshold := m.rd.Do("GET", m.deploymentRedisKey("required:"+id))
		if threshold.Error != nil || threshold.Int() == 0 {
			return false, threshold.Error
		}
		replicas := m.rd.Do("SCARD", m.deploymentRedisKey("ready:"+id))
		if replicas.Error != nil || replicas.Int() < threshold.Int() {
			return false, replicas.Error
		}
		local := m.rd.Do("SISMEMBER", m.deploymentRedisKey("ready:"+id), m.config.NodeID)
		if local.Error != nil || !local.Bool() {
			return false, local.Error
		}
	}
	dir, err := file.Open(m.deploymentVersionDir(app.ID, app.Tag))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, dir.Close()
}

func (m *Manager) applyDeploymentStep(ctx context.Context, state deploymentState, release *deploymentRelease) error {
	signer, err := m.deploymentSigner(state)
	if err != nil {
		return err
	}
	if release.Finished < len(release.Nodes) {
		if n := &release.Nodes[release.Finished]; n.localProcess() {
			if e := m.rolloutProcess(ctx, *release, n); e != nil {
				return e
			}
			release.Finished++
			return nil
		}
		app, err := m.deploymentRuntimeApp(*release)
		if err != nil {
			return err
		}
		if app.runtimeEnv != nil {
			defer app.runtimeEnv.Close()
		}
		if err := m.rolloutDeploymentNode(ctx, signer, app, &release.Nodes[release.Finished]); err != nil {
			return err
		}
		release.Finished++
		return nil
	}
	selected := map[string]bool{}
	for _, node := range release.Nodes {
		selected[node.Address+"/"+node.InstanceID] = true
	}
	for len(release.Previous) > 0 && selected[release.Previous[0].Address+"/"+release.Previous[0].InstanceID] {
		release.Previous = release.Previous[1:]
	}
	if len(release.Previous) == 0 {
		release.DrainStartedAt = 0
		release.Done = true
		return nil
	}
	now := time.Now()
	if release.DrainStartedAt == 0 {
		release.DrainStartedAt = now.Unix()
		return nil
	}
	node := release.Previous[0]
	app := release.App
	service := app.Service
	if service == "" {
		service = app.ID
	}
	key := service + "@" + deploymentRouteTarget(node)
	samples, complete := m.deploymentScaleSamples()
	if !complete {
		return nil
	}
	expired := now.Unix()-release.DrainStartedAt >= int64(app.drainSeconds())
	for _, sample := range samples {
		if sample.Drains[key] != app.Revision || !expired && sample.Active[key] > 0 {
			return nil
		}
	}
	if err := m.deploymentRemoveNode(ctx, signer, app, node); err != nil {
		return err
	}
	release.Previous = release.Previous[1:]
	return nil
}

package gateway

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

func (s *deploymentState) trimHistory(id string, limit int) bool {
	history := s.ReleaseHistory[id]
	cut := len(history) - limit
	if cut <= 0 {
		return false
	}
	s.retireTags(id, history[:cut], time.Now())
	s.ReleaseHistory[id] = history[cut:]
	return true
}

// Apply a reduced limit to idle applications using the same CAS as publication.
func (m *Manager) trimExistingHistory() error {
	unchanged := errors.New("history already within limit")
	err := m.changeDeployments(func(state *deploymentState) error {
		changed := false
		for id := range state.ReleaseHistory {
			if state.trimHistory(id, m.config.VersionRetentionCount) {
				changed = true
			}
		}
		if !changed {
			return unchanged
		}
		return nil
	})
	if err == unchanged {
		return nil
	}
	return err
}

// Persist eviction with the history edit so a restart cannot lose the
// cleanup request. Retain recent events for peers that are temporarily offline.
func (s *deploymentState) retireTags(id string, dropped []deploymentRelease, now time.Time) {
	if s.RetiredTags == nil {
		s.RetiredTags = map[string]map[string]int64{}
	}
	for app, tags := range s.RetiredTags {
		for tag, at := range tags {
			if at < now.Add(-7*24*time.Hour).UnixNano() {
				delete(tags, tag)
			}
		}
		if len(tags) == 0 {
			delete(s.RetiredTags, app)
		}
	}
	for _, r := range dropped {
		if r.App.Tag == "" {
			continue
		}
		if s.RetiredTags[id] == nil {
			s.RetiredTags[id] = map[string]int64{}
		}
		s.RetiredTags[id][r.App.Tag] = now.UnixNano()
	}
}

func artifactEntries(dir string) ([]file.FileInfo, error) {
	info, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid artifact directory")
	}
	return file.ReadDir(dir)
}

// Recheck live references before removing retired versions and their chunks.
func (m *Manager) pruneArtifacts(ctx context.Context) error {
	if err := m.trimExistingHistory(); err != nil {
		return err
	}
	m.deploymentMu.Lock()
	defer m.deploymentMu.Unlock()
	m.artifactMu.Lock()
	defer m.artifactMu.Unlock()
	state, raw, err := m.loadDeployments()
	if err != nil {
		return err
	}
	keep := map[string]bool{}
	mark := func(a deploymentApp) { keep[a.ID+"/"+a.Tag] = true }
	for _, a := range state.Apps {
		mark(a)
	}
	for _, r := range state.Releases {
		mark(r.App)
	}
	for _, history := range state.ReleaseHistory {
		for _, r := range history {
			mark(r.App)
		}
	}
	m.processes.Lock()
	for _, p := range m.processes.running {
		if p != nil {
			mark(p.release.App)
		}
	}
	m.processes.Unlock()
	expired := map[string]string{}
	root := m.deploymentVersionDir("", "")
	apps, err := artifactEntries(root)
	if err != nil {
		return err
	}
	for _, app := range apps {
		if !app.IsDir || !deploymentNameValid(app.Name) {
			continue
		}
		tags, e := artifactEntries(app.FullName)
		if e != nil {
			return e
		}
		history := state.ReleaseHistory[app.Name]
		for _, tag := range tags {
			if !tag.IsDir || !deploymentNameValid(tag.Name) {
				continue
			}
			id := app.Name + "/" + tag.Name
			// Older installations have no explicit retirement records.
			old := len(history) >= m.config.VersionRetentionCount && tag.ModTime < history[0].Started.Unix()
			if at := state.RetiredTags[app.Name][tag.Name]; at > 0 {
				info, e := os.Lstat(tag.FullName)
				if e != nil {
					return e
				}
				old = info.IsDir() && info.ModTime().UnixNano() <= at
			}
			if old && !keep[id] {
				expired[id] = tag.FullName
			} else {
				keep[id] = true
			}
		}
	}
	chunks := map[string]bool{}
	packages, err := artifactEntries(m.packageDir())
	if err != nil {
		return err
	}
	manifests := map[string]deploymentVersion{}
	for _, entry := range packages {
		if err = ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir || !deploymentDigestValid(entry.Name) {
			continue
		}
		data, e := file.ReadBytes(entry.FullName)
		if e != nil {
			return e
		}
		v, e := cast.FromJSON[deploymentVersion](data)
		if e != nil || !v.FullArchive || v.validate() != nil {
			return errors.New("invalid deployment package during retention")
		}
		manifests[entry.FullName] = v
		// Also recover a retired manifest if its tree is already missing.
		id := v.App + "/" + v.Tag
		if at := state.RetiredTags[v.App][v.Tag]; at > 0 && !keep[id] && entry.ModTime < time.Unix(0, at).Unix() && expired[id] == "" {
			expired[id] = entry.FullName
		}
	}
	if m.rd != nil {
		if err = m.pruneQueuedVersions(ctx, raw, keep, expired, chunks); err != nil {
			return err
		}
	}
	for path, v := range manifests {
		id := v.App + "/" + v.Tag
		if expired[id] != "" && !keep[id] {
			if err = file.Remove(path); err != nil {
				return err
			}
		} else {
			for _, digest := range v.Chunks {
				chunks[digest] = true
			}
		}
	}
	for id, path := range expired {
		if err = ctx.Err(); err != nil {
			return err
		}
		if !keep[id] {
			if err = file.Remove(path); err != nil {
				return err
			}
		}
	}
	entries, err := artifactEntries(m.deploymentChunkPath(""))
	if err != nil {
		return err
	}
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir || !deploymentDigestValid(entry.Name) || chunks[entry.Name] || entry.ModTime >= cutoff {
			continue
		}
		if m.rd != nil {
			if err = m.rd.Do("SREM", m.deploymentRedisKey("chunk:"+entry.Name), m.config.NodeID).Error; err != nil {
				return err
			}
		}
		if err = file.Remove(entry.FullName); err != nil {
			return err
		}
	}
	return nil
}

// Compare both the deployment configuration and ordered queue before
// retiring manifests. A concurrent append may introduce a new delta base.
const retireVersions = `
if (redis.call('GET',KEYS[1]) or '') ~= ARGV[1] then return 0 end
local ids=redis.call('LRANGE',KEYS[2],0,-1)
if #ids ~= tonumber(ARGV[2]) then return 0 end
for i,id in ipairs(ids) do if id ~= ARGV[i+2] then return 0 end end
for i=#ids+3,#ARGV do
 local id=ARGV[i]
 redis.call('LREM',KEYS[2],0,id)
 redis.call('DEL',KEYS[3]..id,KEYS[4]..id,KEYS[5]..id)
end
return 1`

func (m *Manager) pruneQueuedVersions(ctx context.Context, raw string, keep map[string]bool, expired map[string]string, chunks map[string]bool) error {
	key := m.deploymentRedisKey
	list := m.rd.Do("LRANGE", key("versions"), 0, -1)
	if list.Error != nil {
		return list.Error
	}
	ids := list.Strings()
	args := []any{retireVersions, 5, key("configuration"), key("versions"), key("version:"), key("ready:"), key("required:"), raw, len(ids)}
	versions := map[string]deploymentVersion{}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		args = append(args, id)
		data := m.rd.Do("GET", key("version:"+id))
		if data.Error != nil {
			return data.Error
		}
		v, e := cast.FromJSON[deploymentVersion](data.String())
		if e != nil || v.validate() != nil || id != v.App+"/"+v.Tag {
			return errors.New("invalid queued deployment version")
		}
		versions[id] = v
		if expired[id] == "" {
			keep[id] = true
		}
	}
	for id := range keep {
		for v := versions[id]; v.Base != ""; {
			base := v.App + "/" + v.Base
			if keep[base] {
				break
			}
			keep[base] = true
			v = versions[base]
		}
	}
	for id, v := range versions {
		if !keep[id] {
			args = append(args, id)
			continue
		}
		for _, digest := range v.Chunks {
			chunks[digest] = true
		}
	}
	result := m.rd.Do("EVAL", args...)
	if result.Error != nil {
		return result.Error
	}
	if !result.Bool() {
		return errDeploymentStateConflict
	}
	return nil
}

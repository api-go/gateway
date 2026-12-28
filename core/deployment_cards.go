package gateway

import "crypto/sha256"

type deploymentOverviewCache struct {
	digest [sha256.Size]byte
	state  deploymentState
}

func (s deploymentState) overview() deploymentState {
	view := deploymentState{Apps: s.Apps, Nodes: s.Nodes, Relations: s.Relations, Releases: s.Releases, ResourcePolicy: s.ResourcePolicy}
	for id, a := range view.Apps {
		view.Apps[id] = deploymentApp{ID: a.ID, Service: a.Service, Replicas: a.Replicas, Revision: a.Revision, LogAlert: a.LogAlert, Callers: a.Callers}
	}
	for id, r := range view.Releases {
		r.ServiceConfig = ""
		r.App = deploymentApp{ID: r.App.ID, Revision: r.App.Revision, Replicas: r.App.Replicas, Tag: r.App.Tag}
		view.Releases[id] = r
	}
	return view
}

// The overview never sends commands, files, credentials or full release history.
func deploymentCards(state deploymentState, health map[string]deploymentInstanceHealth, discover map[string][]RegistryNode, registryError string, runtime collectorRuntime) map[string]any {
	type card struct {
		ID, Service string
		Callers     map[string]int
		Replicas    int
	}
	apps := make(map[string]card, len(state.Apps))
	releases := make(map[string]map[string]any, len(state.Releases))
	checks := make(map[string]any, len(health))
	for id, app := range state.Apps {
		apps[id] = card{id, app.Service, app.Callers, app.Replicas}
		r, ok := state.Releases[id]
		if !ok {
			continue
		}
		endpoints := make([]string, 0, len(r.Nodes))
		for _, node := range r.Nodes {
			if node.Endpoint != "" {
				endpoints = append(endpoints, node.Endpoint)
			}
		}
		releases[id] = map[string]any{"app": map[string]string{"revision": r.App.Revision, "tag": r.App.Tag}, "started": r.Started, "done": r.Done, "error": r.Error, "finished": r.Finished, "endpoints": endpoints, "stopped": r.Done && r.Error == "" && len(r.Nodes) == 0 && len(r.Previous) == 0 && len(r.Retired) == 0 && r.ScalePending == nil && r.App.Replicas == 0}
		if r.Error != "" {
			releases[id]["nodes"] = r.Nodes
		}
		if h, ok := health[id]; ok && r.Done && r.Error == "" && r.App.Revision == h.Revision && len(r.Nodes) > 0 {
			checks[id] = map[string]any{"revision": h.Revision, "expected": h.Expected, "checks": h.Checks, "recent": h.Recent[max(0, len(h.Recent)-5):]}
		}
	}
	return map[string]any{"apps": apps, "releases": releases, "nodes": state.Nodes, "relations": state.Relations, "discover": discover, "discoverError": registryError, "instanceHealth": checks, "collector": runtime}
}

func deploymentVersions(state deploymentState, id string) []map[string]any {
	release, ok := state.Releases[id]
	if !ok {
		return nil
	}
	entries := state.ReleaseHistory[id]
	versions := make([]map[string]any, 0, len(entries)+1)
	for _, entry := range append(entries[:len(entries):len(entries)], release) {
		versions = append(versions, map[string]any{"revision": entry.App.Revision, "tag": entry.App.Tag, "image": entry.App.Image, "started": entry.Started, "done": entry.Done, "error": entry.Error})
	}
	return versions
}

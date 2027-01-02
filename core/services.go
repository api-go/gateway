package gateway

import (
	"github.com/api-go/discover"
	"sort"
	"strings"
)

type ServiceStatus struct {
	Name  string
	Nodes []string
}

// Services lists named upstreams referenced by configuration, with discovered node addresses.
func (m *Manager) Services() []ServiceStatus {
	m.mu.Lock()
	names := map[string]bool{}
	add := func(target string) {
		if app, _, ok := discover.ParseTarget(target); ok {
			names[app] = true
			names[target] = true
		}
	}
	for _, r := range m.state.Streams {
		if r.Current != nil && r.Current.Enabled {
			if r.Current.Target != "" {
				add(r.Current.Target)
			} else {
				target := r.Current.App
				if r.Current.Port != "" {
					target += ":" + r.Current.Port
				}
				add(target)
			}
		}
	}
	addForward := func(f *ForwardConfig) {
		if f == nil || !f.Enabled {
			return
		}
		add(f.Backend)
		add(f.DefaultTarget)
		for _, r := range f.Rules {
			add(r.Target)
		}

	}
	addForward(&m.state.Forward)
	for _, record := range m.state.Hosts {
		hosts := []Host{record.Draft}
		if record.Current != nil {
			hosts = append(hosts, *record.Current)
		}
		for _, host := range hosts {
			addForward(host.Forward)
			for _, rule := range host.Proxies {
				name := rule.ToApp
				if rule.To != "" && !strings.Contains(rule.To, "://") {
					name, _, _ = strings.Cut(rule.To, "/")
				}
				if name != "" && !strings.Contains(name, "://") {
					names[name] = true
				}
			}
		}
	}
	m.mu.Unlock()
	if registered, err := m.registryView(); err == nil {
		for _, item := range registered {
			if !item.Self && deploymentNameValid(item.Name) {
				names[item.Name] = true
			}
		}
	}
	result := make([]ServiceStatus, 0, len(names))
	for name := range names {
		nodes := discover.GetAppNodes(name)
		addresses := make([]string, 0, len(nodes))
		for address := range nodes {
			addresses = append(addresses, address)
		}
		sort.Strings(addresses)
		result = append(result, ServiceStatus{Name: name, Nodes: addresses})
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Name < result[j].Name })
	return result
}

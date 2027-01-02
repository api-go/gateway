package gateway

import (
	"errors"
	"fmt"
	"github.com/api-go/discover"
	"github.com/api-go/js"
	"github.com/api-go/service"
	"net/http"
	"net/url"
	"strings"
)

// ForwardRule chooses a configured proxy, never an origin supplied by a
// client or a script. A path is meaningful only for visible HTTP requests.
type ForwardRule struct {
	Path, Target string
	Match        *service.ProxyMatch
	Disabled     bool
}

func validDirection(d string) bool { return d == "" || d == "both" || d == "forward" || d == "reverse" }
func applies(d string, forward bool) bool {
	return d == "" || d == "both" || forward && d == "forward" || !forward && d == "reverse"
}
func (h Host) accessRules(forward bool) []ACLRule {
	var rows []ACLRule
	for _, r := range h.ACL {
		if applies(r.Direction, forward) {
			rows = append(rows, r)
		}
	}
	return rows
}
func (h Host) quotas(forward bool) []LimitRule {
	var rows []LimitRule
	for _, r := range h.Limits {
		if applies(r.Direction, forward) {
			rows = append(rows, r)
		}
	}
	return rows
}

func (h Host) forwardSettings() ForwardConfig {
	f := *h.Forward
	if f.serviceRoutes() {
		f.ACL = h.accessRules(true)
		f.Limits = h.quotas(true)
		f.DefaultAction = h.ForwardDefaultAction
		if f.DefaultAction == "" {
			f.DefaultAction = "deny"
		}
	}
	return f
}
func (f ForwardConfig) serviceRoutes() bool { return f.DefaultTarget != "" || len(f.Rules) > 0 }

func compileProxyMatch(spec service.ProxyMatch) (service.ProxyPredicate, error) {
	if err := validateACLGrant(ACLGrant{Conditions: spec.Conditions, Script: spec.Script, TimeoutMS: spec.TimeoutMS}, true); err != nil {
		return nil, err
	}
	usesPath := false
	for _, c := range spec.Conditions {
		if c.Source == "path" {
			usesPath = true
		}
		if c.Source == "header" && (strings.EqualFold(c.Name, "Proxy-Authorization") || strings.EqualFold(c.Name, "Access-Token") || isForwardContext(c.Name)) {
			return nil, errors.New("proxy credentials cannot select a route")
		}
	}
	matcher, err := aclMatcher("route", spec.Conditions)
	if err != nil {
		return nil, err
	}
	var pool *js.Pool
	if spec.Script != "" {
		pool = js.NewPool()
		if err := pool.Define("acl", spec.Script, 1); err != nil {
			return nil, err
		}
	}
	return func(r *service.Request) (bool, error) {
		if usesPath && r.Method == http.MethodConnect || !matcher.matches(r) {
			return false, nil
		}
		if pool == nil {
			return true, nil
		}
		ok, reason := aclScript(r, pool, spec.TimeoutMS)
		if reason != "" {
			return false, errors.New("proxy rule script failed")
		}
		return ok, nil
	}, nil
}

// A bare authority with a numeric port remains compatible with previous
// configurations. Named ports are parsed before URLs, including dotted apps.
func proxyTarget(raw string) (app, scheme, address string, ok bool) {
	if _, _, valid := discover.ParseTarget(raw); valid {
		return raw, "http", "", true
	}
	if forwardEndpoint(raw) {
		return "", "http", raw, true
	}
	u, e := url.Parse(raw)
	if e != nil || u == nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" || u.ForceQuery || (u.Scheme != "http" && u.Scheme != "https") || !forwardEndpoint(u.Host) {
		return "", "", "", false
	}
	return "", u.Scheme, u.Host, true
}

type proxyChoice struct {
	target string
	match  service.ProxyPredicate
}

func compileForwardRoutes(f ForwardConfig) ([]proxyChoice, error) {
	if len(f.Rules) > 1000 {
		return nil, errors.New("too many forward rules")
	}
	var routes []proxyChoice
	for i, r := range f.Rules {
		if _, _, _, ok := proxyTarget(r.Target); !ok {
			return nil, fmt.Errorf("invalid forward target in rule %d", i+1)
		}
		var spec service.ProxyMatch
		if r.Match != nil {
			spec = *r.Match
		}
		if r.Path != "" {
			if !strings.HasPrefix(r.Path, "/") {
				return nil, errors.New("forward path must start with /")
			}
			c := MatchCondition{Source: "path", Operator: "equals", Value: r.Path}
			if strings.HasSuffix(c.Value, "/*") {
				c.Operator = "prefix"
				c.Value = strings.TrimSuffix(c.Value, "*")
			}
			spec.Conditions = append(append([]MatchCondition{}, spec.Conditions...), c)
		}
		match, e := compileProxyMatch(spec)
		if e != nil {
			return nil, e
		}
		if !r.Disabled {
			routes = append(routes, proxyChoice{r.Target, match})
		}
	}
	if f.DefaultTarget != "" {
		if _, _, _, ok := proxyTarget(f.DefaultTarget); !ok {
			return nil, errors.New("invalid default proxy target")
		}
		routes = append(routes, proxyChoice{target: f.DefaultTarget})
	}
	return routes, nil
}
func selectForward(routes []proxyChoice, r *service.Request) (string, error) {
	for _, route := range routes {
		if route.match == nil {
			return route.target, nil
		}
		ok, e := route.match(r)
		if e != nil {
			return "", e
		}
		if ok {
			return route.target, nil
		}
	}
	return "", nil
}

func relayCredentials(w http.ResponseWriter, values []string) (string, bool) {
	if len(values) == 0 {
		return "", true
	}
	if len(values) != 1 || len(values[0]) > 8192 || strings.ContainsAny(values[0], "\r\n") {
		w.WriteHeader(400)
		return "", false
	}
	return values[0], true
}

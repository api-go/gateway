package gateway

import (
	"bufio"
	"context"
	"errors"
	"github.com/api-go/cast"
	"github.com/api-go/service"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/api-go/discover"
)

func forwardEndpoint(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || strings.Trim(port, "0123456789") != "" || len(port) > 5 {
		return false
	}
	n := cast.Int(port)
	if n < 1 || n > 65535 {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsUnspecified() && !ip.IsMulticast()
	}
	return !strings.ContainsAny(host, "*:") && validDomain(strings.ToLower(strings.TrimSuffix(host, ".")))
}

type proxyAttemptKey struct{}
type proxyAttempt struct {
	address  string
	response *http.Response
}

func validateForward(h ForwardConfig) error {
	if !h.Enabled {
		return nil
	}
	if !forwardEndpoint(h.Backend) && !deploymentNameValid(h.Backend) {
		return errors.New("forward proxy requires an application name or host:port")
	}
	return nil
}

// The configured upstream is itself an HTTP proxy. Never dial a client-supplied target.
func forwardHandler(h ForwardConfig) http.Handler {
	proxy := func(r *http.Request) (*url.URL, error) {
		target := r.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
		return &url.URL{Scheme: "http", Host: target.address}, nil
	}
	transport := &http.Transport{Proxy: proxy, DisableCompression: true, IdleConnTimeout: 60 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext}
	plain := &httputil.ReverseProxy{Transport: transport, ModifyResponse: func(res *http.Response) error {
		res.Request.Context().Value(proxyAttemptKey{}).(*proxyAttempt).response = res
		return nil
	}, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.Header.Del("Proxy-Authorization")
		p.Out.Header.Del("Proxy-Connection")
		p.Out.Header.Del("Access-Token")
	}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		// The global gate checks access before selecting an upstream.
		if !h.Enabled || r.ProtoMajor != 1 {
			http.Error(w, "proxy denied", 403)
			return
		}
		if r.Method == http.MethodConnect {
			if !forwardEndpoint(r.Host) || r.URL.Host != r.Host || r.URL.Path != "" || r.URL.RawQuery != "" || r.ContentLength != 0 || len(r.TransferEncoding) > 0 {
				http.Error(w, "invalid tunnel", 400)
				return
			}
		} else if r.URL.Scheme != "http" || r.URL.User != nil || r.URL.Host != r.Host || !forwardEndpointWithDefault(r.Host) {
			http.Error(w, "invalid proxy target", 400)
			return
		}
		attempt := &proxyAttempt{address: h.Backend}
		if deploymentNameValid(h.Backend) {
			client := &discover.AppClient{App: h.Backend, Method: r.Method, Path: r.URL.Path}
			if !client.CheckApp(client.App) {
				http.Error(w, "proxy service unavailable", 503)
				return
			}
			node := client.Next(client.App, r)
			if node == nil {
				http.Error(w, "no proxy instance available", 503)
				return
			}
			start := time.Now()
			defer func() { gatewayBalancer.Response(client, node, nil, attempt.response, time.Since(start)) }()
			attempt.address = node.Addr
		}
		if !forwardEndpoint(attempt.address) {
			http.Error(w, "invalid backend", 502)
			return
		}
		if local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && local.String() == attempt.address {
			http.Error(w, "proxy loop", 508)
			return
		}
		if r.Method != http.MethodConnect {
			plain.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), proxyAttemptKey{}, attempt)))
			return
		}
		upstream, e := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(r.Context(), "tcp", attempt.address)
		if e != nil {
			http.Error(w, "backend unavailable", 502)
			return
		}
		defer upstream.Close()
		cancel := context.AfterFunc(r.Context(), func() { upstream.Close() })
		defer cancel()
		upstream.SetDeadline(time.Now().Add(10 * time.Second))
		_, e = io.WriteString(upstream, "CONNECT "+r.Host+" HTTP/1.1\r\nHost: "+r.Host+"\r\n\r\n")
		if e != nil {
			http.Error(w, "backend unavailable", 502)
			return
		}
		in := bufio.NewReader(upstream)
		response, e := http.ReadResponse(in, r)
		attempt.response = response
		if e != nil || response.StatusCode != 200 {
			http.Error(w, "backend refused tunnel", 502)
			return
		}
		client, out, e := http.NewResponseController(w).Hijack()
		if e != nil {
			http.Error(w, "upgrade unavailable", 502)
			return
		}
		defer client.Close()
		upstream.SetDeadline(time.Time{})
		client.SetDeadline(time.Time{})
		if _, e = out.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); e != nil || out.Flush() != nil {
			return
		}
		done := make(chan struct{})
		go func() { defer close(done); io.Copy(upstream, out.Reader); upstream.Close() }()
		io.Copy(client, in)
		client.Close()
		upstream.Close()
		<-done
	})
}

func forwardEndpointWithDefault(host string) bool {
	if strings.HasSuffix(host, "]") || !strings.Contains(host, ":") {
		host += ":80"
	}
	return forwardEndpoint(host)
}

type ForwardConfig struct {
	Revision                    int64
	Enabled                     bool
	Backend                     string
	DisableHTTP, DisableConnect bool
	DefaultAction               string
	ACL                         []ACLRule
	Limits                      []LimitRule
}

func (m *Manager) prepareForward(f ForwardConfig) (func(*service.Request, *service.Response) bool, error) {
	if err := validateForward(f); err != nil {
		return nil, err
	}
	if f.Enabled && f.DisableHTTP && f.DisableConnect {
		return nil, errors.New("select HTTP or CONNECT")
	}
	acl, err := compileACL(f.ACL, f.DefaultAction)
	if err != nil {
		return nil, err
	}
	var limits []*compiledLimit
	for _, rule := range f.Limits {
		c, e := compileLimit(rule)
		if e != nil {
			return nil, e
		}
		if rule.Enabled && c.rule.Scope == "cluster" && m.rd == nil {
			return nil, errors.New("cluster limit requires Redis")
		}
		limits = append(limits, c)
	}
	if !f.Enabled {
		return nil, nil
	}
	proxy := forwardHandler(f)
	return func(r *service.Request, w *service.Response) bool {
		tunnel := r.Method == http.MethodConnect
		if tunnel && f.DisableConnect || !tunnel && f.DisableHTTP {
			w.WriteHeader(403)
			return true
		}
		event := func(id, kind, action string) {
			m.runtimeEvent(Event{Time: time.Now(), Type: kind, HostID: "@forward", RuleID: id, Action: action, Version: f.Revision})
		}
		d := acl.evaluate(r, func(d ACLDecision) { event(d.RuleID, "acl", "observe") })
		if !d.Allowed {
			event(d.RuleID, "acl", "reject")
			w.WriteHeader(403)
			return true
		}
		for _, l := range m.limiter.evaluate("@forward", limits, r, time.Now()) {
			if l.Allowed {
				continue
			}
			if l.Observed {
				event(l.RuleID, "limit", "observe")
				continue
			}
			event(l.RuleID, "limit", "reject")
			writeLimitResponse(w, l)
			return true
		}
		r.Request.Header.Del("X-Discover-From-App")
		r.Request.Header.Del("X-Discover-From-Node")
		r.Request.Header.Del("X-User-Id")
		if m.deploymentRouting.Load() != nil {
			r.Request = r.WithContext(context.WithValue(r.Context(), deploymentRoutingKey{}, m))
		}
		proxy.ServeHTTP(w.Writer, r.Request)
		return true
	}, nil
}

func (m *Manager) SaveForward(f ForwardConfig, actor string) (ForwardConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		return ForwardConfig{}, err
	}
	if f.Revision != m.state.Forward.Revision {
		return ForwardConfig{}, ErrConflict
	}
	f.Revision++
	next := cloneState(m.state)
	next.Forward = f
	next = cloneState(next)
	if _, err := m.prepareForward(next.Forward); err != nil {
		return ForwardConfig{}, err
	}
	next.Forward.ACL, _ = orderedACL(next.Forward.ACL)
	addAudit(&next, Event{Type: "forward", Action: "save", Actor: actor})
	if err := m.saveLocked(next); err != nil {
		return ForwardConfig{}, err
	}
	f.ACL, _ = orderedACL(f.ACL)
	return f, m.applyLocked()
}

func (m *Manager) forwardAPI(w http.ResponseWriter, r *http.Request, actor string) {
	var f ForwardConfig
	var err error
	switch r.Method {
	case "GET":
		err = m.Reconcile()
		m.mu.Lock()
		f = m.state.Forward
		m.mu.Unlock()
	case "POST":
		if err = readJSON(w, r, &f); err == nil {
			f, err = m.SaveForward(f, actor)
		}
	default:
		http.Error(w, "method not allowed", 405)
		return
	}
	if err != nil {
		code := 400
		if errors.Is(err, ErrConflict) {
			code = 409
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, 200, f)
}

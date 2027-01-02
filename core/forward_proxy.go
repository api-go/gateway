package gateway

import (
	"bufio"
	"context"
	"crypto/tls"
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
	address, scheme, service, credential string
	node                                 *discover.NodeInfo
	challenges                           []string
	response                             *http.Response
}

func validateForward(h ForwardConfig) error {
	if !h.Enabled {
		return nil
	}
	if h.serviceRoutes() {
		if h.AuthApp != "" || h.AuthBackends != "" || h.Backend != "" || h.DisableHTTP || h.DisableConnect {
			return errors.New("new forward routes cannot use legacy proxy options")
		}
		_, err := compileForwardRoutes(h)
		return err
	}
	if _, _, _, ok := proxyTarget(h.Backend); !ok {
		return errors.New("forward proxy requires an application name or host:port")
	}
	return nil
}

// The configured upstream is itself an HTTP proxy. Never dial a client-supplied target.
func forwardHandler(h ForwardConfig) func(http.ResponseWriter, *http.Request, string, []string) {
	proxy := func(r *http.Request) (*url.URL, error) {
		target := r.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
		return &url.URL{Scheme: target.scheme, Host: target.address}, nil
	}
	transport := &http.Transport{Proxy: proxy, DisableCompression: true, IdleConnTimeout: 60 * time.Second, ResponseHeaderTimeout: 30 * time.Second, DisableKeepAlives: true, TLSHandshakeTimeout: 5 * time.Second, DialContext: dialForward}
	plain := &httputil.ReverseProxy{Transport: captureChallenge{transport}, ModifyResponse: func(res *http.Response) error {
		attempt := res.Request.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
		attempt.response = res
		if res.StatusCode == 407 {
			res.Header["Proxy-Authenticate"] = attempt.challenges
			res.Header.Set("Cache-Control", "no-store")
		}
		return nil
	}, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.Header.Del("Proxy-Authorization")
		p.Out.Header.Del("Proxy-Connection")
		p.Out.Header.Del("Access-Token")
		stripForwardContext(p.Out.Header)
		attempt := p.In.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
		if attempt.credential != "" {
			p.Out.Header.Set("Proxy-Authorization", attempt.credential)
		}
	}}
	return func(w http.ResponseWriter, r *http.Request, backend string, credentials []string) {

		// The proxy gate checks access before selecting an upstream.
		h2 := r.ProtoMajor == 2 && h.serviceRoutes() && r.TLS != nil && r.Header.Get(":protocol") == ""
		if !h.Enabled || r.ProtoMajor != 1 && !h2 {
			http.Error(w, "proxy denied", 403)
			return
		}
		if r.Method == http.MethodConnect {
			// An open HTTP/2 DATA stream has no declared content length.
			invalidLength := r.ContentLength != 0 && !(h2 && r.ContentLength == -1)
			if !forwardEndpoint(r.Host) || r.URL.Host != r.Host || r.URL.Path != "" || r.URL.RawQuery != "" || invalidLength || len(r.TransferEncoding) > 0 {
				http.Error(w, "invalid tunnel", 400)
				return
			}
		} else if r.URL.Scheme != "http" || r.URL.User != nil || r.URL.Host != r.Host || !forwardEndpointWithDefault(r.Host) {
			http.Error(w, "invalid proxy target", 400)
			return
		}
		// Original backend-only configurations never relayed credentials.
		// Only an explicit Host service route opts in to proxy authentication.
		var credential string
		if h.serviceRoutes() {
			var ok bool
			credential, ok = relayCredentials(w, credentials)
			if !ok {
				return
			}
		}
		app, scheme, addr, ok := proxyTarget(backend)
		if !ok {
			w.WriteHeader(502)
			return
		}
		attempt := &proxyAttempt{address: addr, service: app, credential: credential, scheme: scheme}
		if app != "" {
			client := &discover.AppClient{App: backend, Method: r.Method, Path: r.URL.Path}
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
			attempt.node = node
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
		dialCtx, stopDial := context.WithTimeout(context.WithValue(r.Context(), proxyAttemptKey{}, attempt), 5*time.Second)
		upstream, e := dialForward(dialCtx, "tcp", attempt.address)
		if e == nil && attempt.scheme == "https" {
			host, _, _ := net.SplitHostPort(attempt.address)
			t := tls.Client(upstream, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
			e = t.HandshakeContext(dialCtx)
			if e != nil {
				upstream.Close()
			} else {
				upstream = t
			}
		}
		stopDial()
		if e != nil {
			http.Error(w, "backend unavailable", 502)
			return
		}
		defer upstream.Close()
		cancel := context.AfterFunc(r.Context(), func() { upstream.Close() })
		defer cancel()
		upstream.SetDeadline(time.Now().Add(10 * time.Second))
		extra := ""
		if credential != "" {
			extra = "Proxy-Authorization: " + credential + "\r\n"
		}
		_, e = io.WriteString(upstream, "CONNECT "+r.Host+" HTTP/1.1\r\nHost: "+r.Host+"\r\n"+extra+"\r\n")
		if e != nil {
			http.Error(w, "backend unavailable", 502)
			return
		}
		in := bufio.NewReader(upstream)
		response, e := http.ReadResponse(in, r)
		attempt.response = response
		if e != nil {
			http.Error(w, "backend refused tunnel", 502)
			return
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			code := response.StatusCode
			if code == 407 && h.serviceRoutes() {
				w.Header()["Proxy-Authenticate"] = response.Header.Values("Proxy-Authenticate")
				w.Header().Set("Cache-Control", "no-store")
			}
			if !h.serviceRoutes() || code < 400 || code > 599 {
				code = 502
			}
			w.WriteHeader(code)
			return
		}
		if h2 {
			tunnelHTTP2(w, r, upstream, in)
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
	}
}

func forwardEndpointWithDefault(host string) bool {
	if strings.HasSuffix(host, "]") || !strings.Contains(host, ":") {
		host += ":80"
	}
	return forwardEndpoint(host)
}

type ForwardConfig struct {
	Rules                          []ForwardRule
	DefaultTarget                  string
	Revision                       int64
	Enabled                        bool
	Backend, AuthApp, AuthBackends string
	DisableHTTP, DisableConnect    bool
	DefaultAction                  string
	ACL                            []ACLRule
	Limits                         []LimitRule
}

func (f ForwardConfig) needsAuthMigration() bool {
	return f.AuthApp != "" || f.AuthBackends != ""
}

// Client-supplied forwarding context must never stand in for service
// authentication. Reserve X-Forward-Context and its namespaced variants.
func isForwardContext(name string) bool {
	const suffix = "-Forward-Context"
	return len(name) > len(suffix) && strings.EqualFold(name[:2], "X-") && strings.EqualFold(name[len(name)-len(suffix):], suffix)
}

func stripForwardContext(headers http.Header) {
	for name := range headers {
		if isForwardContext(name) {
			delete(headers, name)
		}
	}
}

type forwardGate func(*service.Request, *service.Response) bool

// WebSocket extended CONNECT is a reverse request with its own routing.
func explicitProxyRequest(r *http.Request) bool {
	if r.Method == http.MethodConnect {
		return r.ProtoMajor != 2 || r.Header.Get(":protocol") != "websocket"
	}
	return r.URL.IsAbs()
}

// CONNECT authority and the absolute request URI identify the destination,
// never the proxy. Only the outer TLS SNI selects the published proxy Host.
func (a *activeHosts) proxyFor(t *tls.ConnectionState) forwardGate {
	if a == nil {
		return nil
	}
	if a.forward != nil {
		return a.forward
	}
	if t == nil || t.ServerName == "" {
		return nil
	}
	name := strings.ToLower(strings.TrimSuffix(t.ServerName, "."))
	if !validDomain(name) || strings.ContainsAny(name, "*:") || net.ParseIP(name) != nil {
		return nil
	}
	if gate, ok := a.forwardByName[name]; ok {
		return gate
	}
	for {
		_, suffix, ok := strings.Cut(name, ".")
		if !ok {
			return nil
		}
		if gate, ok := a.forwardByName["*."+suffix]; ok {
			return gate
		}
		name = suffix
	}
}

func validateHostForward(host Host) error {
	f := host.forwardSettings()
	if f.serviceRoutes() && (len(host.Forward.ACL) > 0 || len(host.Forward.Limits) > 0 || host.Forward.DefaultAction != "") {
		return errors.New("configure ACL and limits on the Host")
	}
	if f.Enabled {
		if host.HTTPS.Mode == "off" {
			return errors.New("正向代理需要 HTTPS 入口")
		}
		for _, d := range host.Domains {
			if d == "*" || strings.Contains(d, ":") || net.ParseIP(strings.TrimPrefix(d, "*.")) != nil {
				return errors.New("正向代理需要可用于 TLS SNI 的域名")
			}
		}
		if f.DisableHTTP && f.DisableConnect {
			return errors.New("请至少选择一种正向代理协议")
		}
	}
	if err := validateForward(f); err != nil {
		return err
	}
	if len(f.ACL) > 100 || len(f.Limits) > 100 {
		return errors.New("too many proxy rules")
	}
	if _, err := compileACL(f.ACL, f.DefaultAction); err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, rule := range f.Limits {
		if ids[rule.ID] {
			return errors.New("duplicate proxy limit ID")
		}
		ids[rule.ID] = true
		if _, err := compileLimit(rule); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) prepareForward(f ForwardConfig, hostID string, version int64) (forwardGate, error) {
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
	if f.needsAuthMigration() {
		// Read older drafts without sending credentials to an authentication
		// callback or silently enabling an unauthenticated proxy.
		return func(_ *service.Request, w *service.Response) bool {
			w.WriteHeader(http.StatusForbidden)
			return true
		}, nil
	}
	routes, err := compileForwardRoutes(f)
	if err != nil {
		return nil, err
	}
	proxy := forwardHandler(f)
	return func(r *service.Request, w *service.Response) bool {
		// Remove hop credentials before ACLs, rate-limit keys and route
		// scripts. Only the selected proxy may receive the client credential.
		credentials := r.Request.Header.Values("Proxy-Authorization")
		r.Request.Header.Del("Proxy-Authorization")
		r.Request.Header.Del("Access-Token")
		stripForwardContext(r.Request.Header)
		tunnel := r.Method == http.MethodConnect
		if tunnel && f.DisableConnect || !tunnel && f.DisableHTTP {
			w.WriteHeader(403)
			return true
		}
		event := func(id, kind, action string) {
			m.runtimeEvent(Event{Time: time.Now(), Type: kind, HostID: hostID, RuleID: id, Action: action, Version: version})
		}
		d := acl.evaluate(r, func(d ACLDecision) { event(d.RuleID, "acl", "observe") })
		if !d.Allowed {
			event(d.RuleID, "acl", "reject")
			w.WriteHeader(403)
			return true
		}
		quotaID := "@forward/" + hostID
		if f.serviceRoutes() {
			quotaID = hostID
		}
		for _, l := range m.limiter.evaluate(quotaID, limits, r, time.Now()) {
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
		selected := f.Backend
		if f.serviceRoutes() {
			var e error
			selected, e = selectForward(routes, r)
			if e != nil || selected == "" {
				w.WriteHeader(403)
				return true
			}
		}
		proxy(service.RelayWriter(w), r.Request, selected, credentials)
		return true
	}, nil
}

func (m *Manager) SaveForward(f ForwardConfig, actor string) (ForwardConfig, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		return ForwardConfig{}, err
	}
	if f.Enabled && f.needsAuthMigration() {
		return ForwardConfig{}, errors.New("请先将身份验证迁入代理服务，再配置 Host 正向代理")
	}
	if m.state.ForwardMigrated {
		return ForwardConfig{}, errors.New("请在 Host 中配置正向代理")
	}
	if f.Revision != m.state.Forward.Revision {
		return ForwardConfig{}, ErrConflict
	}
	f.Revision++
	next := cloneState(m.state)
	next.Forward = f
	next = cloneState(next)
	if _, err := m.prepareForward(next.Forward, "@forward", next.Forward.Revision); err != nil {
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

// ReverseProxy removes hop-by-hop headers. Preserve only the proxy's own
// challenge on a 407 and restore it after the hop header scrub.
type captureChallenge struct{ base http.RoundTripper }

func (t captureChallenge) RoundTrip(r *http.Request) (*http.Response, error) {
	res, e := t.base.RoundTrip(r)
	if e == nil && res.StatusCode == 407 {
		a := r.Context().Value(proxyAttemptKey{}).(*proxyAttempt)
		a.challenges = append([]string(nil), res.Header.Values("Proxy-Authenticate")...)
	}
	return res, e
}
func dialForward(ctx context.Context, network, address string) (net.Conn, error) {
	a, ok := ctx.Value(proxyAttemptKey{}).(*proxyAttempt)
	if !ok || a.address != address {
		return nil, errors.New("unexpected proxy address")
	}
	c, e := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, address)
	if e != nil || a.node == nil {
		return c, e
	}
	s, e := a.node.OpenStream(ctx, a.service, c)
	if e != nil {
		c.Close()
	}
	return s, e
}

// A CONNECT occupies just one HTTP/2 stream. Flush the response headers
// before reading DATA and preserve client half-close for the final reply.
func tunnelHTTP2(w http.ResponseWriter, r *http.Request, upstream net.Conn, in *bufio.Reader) {
	controller := http.NewResponseController(w)
	upstream.SetDeadline(time.Time{})
	controller.SetReadDeadline(time.Time{})
	controller.SetWriteDeadline(time.Time{})
	w.WriteHeader(http.StatusOK)
	if controller.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := io.Copy(upstream, r.Body)
		if half, ok := upstream.(interface{ CloseWrite() error }); ok && err == nil {
			if half.CloseWrite() == nil {
				return
			}
		}
		upstream.Close()
	}()
	defer func() {
		upstream.Close()
		r.Body.Close()
		<-done
	}()
	buf := make([]byte, 32*1024)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			if _, e := w.Write(buf[:n]); e != nil || controller.Flush() != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

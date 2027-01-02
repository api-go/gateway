package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/api-go/discover"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/redis"
	"github.com/api-go/service"
)

func TestForwardRouteCredentialRelay(t *testing.T) {
	m, _, _ := manager(t)
	const auth = "Basic dGVzdDp0ZXN0"
	target := func(mark string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Access-Token") != "" || r.Header.Get("X-Example-Forward-Context") != "" {
				t.Error("forged identity")
			}
			if r.Header.Get("Proxy-Authorization") != auth {
				w.Header().Add("Proxy-Authenticate", "Basic realm=\"example\"")
				w.Header().Add("Proxy-Authenticate", "Bearer")
				w.WriteHeader(407)
				return
			}
			if r.Method == "CONNECT" {
				c, rw, e := http.NewResponseController(w).Hijack()
				if e != nil {
					t.Error(e)
					return
				}
				defer c.Close()
				fmt.Fprint(rw, "HTTP/1.1 200 OK\r\n\r\n"+mark)
				rw.Flush()
				return
			}
			if !r.URL.IsAbs() {
				t.Error("lost proxy URI")
			}
			w.Header().Set("X-Selected", mark)
			w.WriteHeader(204)
		}))
	}
	first, last := target("first"), target("other")
	defer first.Close()
	defer last.Close()
	reverse := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Example-Forward-Context") != "" {
			t.Error("proxy credential escaped")
		}
		w.Header().Set("X-Selected", r.URL.Path)
		w.WriteHeader(204)
	}))
	defer reverse.Close()
	h := baseHost()
	h.HTTPS.Mode = "adaptive"
	h.HTTPS.Redirect = "off"
	h.Domains = []string{"example.com"}
	h.Forward = &gateway.ForwardConfig{Enabled: true, DefaultTarget: last.URL, Rules: []gateway.ForwardRule{
		{Path: "/visible/*", Target: first.URL, Match: &service.ProxyMatch{Conditions: []gateway.MatchCondition{
			{Source: "host", Operator: "equals", Value: "example.org", AdditionalValues: []string{"api.example.org"}},
			{Source: "ip", Operator: "cidr", Value: "127.0.0.0/8"},
		}, Script: "function(r){return r.port==='80' && r.proxy==='http' && !r.headers['Proxy-Authorization']}"}},
		{Target: first.URL, Match: &service.ProxyMatch{Conditions: []gateway.MatchCondition{{Source: "host", Operator: "equals", Value: "tunnel.example.org"}, {Source: "port", Operator: "equals", Value: "443"}}}},
	}}
	h.ACL = []gateway.ACLRule{{ID: "loop", Direction: "forward", Action: "allow", Enabled: true, Conditions: []gateway.MatchCondition{{Source: "ip", Operator: "cidr", Value: "127.0.0.0/8", AdditionalValues: []string{"::1/128"}}}}}
	h.Proxies = []service.ProxyRule{{Path: "/*", To: reverse.URL + "/a/*", Match: &service.ProxyMatch{Conditions: []gateway.MatchCondition{{Source: "method", Operator: "equals", Value: "POST"}}}}, {Path: "/*", To: reverse.URL + "/b/*"}}
	savePublish(t, m, h, 0)
	site := httptest.NewTLSServer(m.Handler())
	defer site.Close()
	cfg := site.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	check := func(method, target, credential string, code int, want string) {
		t.Helper()
		conn, e := tls.Dial("tcp", site.Listener.Addr().String(), cfg)
		if e != nil {
			t.Fatal(e)
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		header := ""
		if credential != "" {
			header = "Proxy-Authorization: " + credential + "\r\n"
		}
		host := "example.com"
		if method == "CONNECT" {
			host = target
		}
		fmt.Fprintf(conn, "%s %s HTTP/1.1\r\nHost: %s\r\nX-Example-Forward-Context: forged\r\nAccess-Token: forged\r\n%sConnection: close\r\n\r\n", method, target, host, header)
		in := bufio.NewReader(conn)
		res, e := http.ReadResponse(in, nil)
		if e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != code {
			t.Fatalf("%s %s got %d want %d", method, target, res.StatusCode, code)
		}
		if code == 407 && len(res.Header.Values("Proxy-Authenticate")) != 2 {
			t.Fatal("lost challenges", method)
		}
		got := res.Header.Get("X-Selected")
		if method == "CONNECT" && code == 200 {
			b := make([]byte, len(want))
			if _, e := io.ReadFull(in, b); e != nil {
				t.Fatal(e)
			}
			got = string(b)
		}
		if got != want {
			t.Fatalf("%s %s got %q want %q", method, target, got, want)
		}
	}
	check("GET", "http://api.example.org/visible/path", "", 407, "")
	check("CONNECT", "tunnel.example.org:443", "", 407, "")
	check("GET", "http://api.example.org/visible/path", auth, 204, "first")
	check("GET", "http://other.test/visible/path", auth, 204, "other")
	check("CONNECT", "api.example.org:443", auth, 200, "other")
	check("CONNECT", "tunnel.example.org:443", auth, 200, "first")
	check("GET", "/origin", auth, 204, "/b/origin")
	check("POST", "/origin", auth, 204, "/a/origin")
}

func TestHostRouteAccessScope(t *testing.T) {
	m, _, _ := manager(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	h := baseHost()
	h.HTTPS.Mode = "adaptive"
	h.Forward = &gateway.ForwardConfig{Enabled: true, Rules: []gateway.ForwardRule{{Target: target.URL, Match: &service.ProxyMatch{Conditions: []gateway.MatchCondition{{Source: "host", Operator: "equals", Value: "ok.example"}}}}}}
	h.ACL = []gateway.ACLRule{{ID: "v6", Enabled: true, Action: "allow", Direction: "forward", Conditions: []gateway.MatchCondition{{Source: "ip", Operator: "cidr", Value: "2001:db8::/32"}}}}
	h.Limits = []gateway.LimitRule{{ID: "budget", Direction: "forward", Enabled: true, Requests: 1, PeriodSeconds: 10, GroupBy: []gateway.GroupDimension{{Source: "ip"}}}}
	rec := savePublish(t, m, h, 0)
	check := func(src, host string, code int) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		req.RemoteAddr = net.JoinHostPort(src, "5100")
		req.TLS = &tls.ConnectionState{ServerName: "example.test"}
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("from %s got %d want %d", src, w.Code, code)
		}
	}
	check("127.0.0.1", "ok.example", 403)
	check("2001:db8::1", "unknown.test", 403)
	check("2001:db8::2", "ok.example", 204)
	check("2001:db8::2", "ok.example", 429)
	h.Forward.Rules[0].Match.Script = "function(){throw Error('refuse')}"
	h.Forward.DefaultTarget = target.URL
	savePublish(t, m, h, rec.Revision)
	check("2001:db8::3", "ok.example", 403)
	h.Forward.Rules[0].Target = "app:123:port"
	if gateway.ValidateHost(h) == nil {
		t.Fatal("invalid target accepted")
	}
}

func TestLayer4SimplifiedTargets(t *testing.T) {
	m, ws, _ := managerListening(t, ":0,tcp|:0,udp")
	startStreams(t, ws)
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			io.WriteString(c, "hello")
			c.Close()
		}
	}()
	target := streamEcho(t, "[::1]:0", 'V')
	for _, b := range ws.TransportBindings() {
		_, p, _ := net.SplitHostPort(b.Address)
		key := b.Network + "/" + p
		rule := gateway.Layer4Rule{Enabled: true, Target: b.Network + "://" + target, Allow: []string{"127.0.0.1", "::1"}, Affinity: "sourceIP"}
		rec := publishStream(t, m, key, rule, 0)
		for _, ip := range []string{"127.0.0.1", "::1"} {
			c, e := net.DialTimeout(b.Network, net.JoinHostPort(ip, p), time.Second)
			if e != nil {
				t.Fatal(e)
			}
			streamCheck(t, c, 'V')
			c.Close()
		}
		if b.Network == "tcp" {
			rule.Target = "tcp://" + l.Addr().String()
			_ = publishStream(t, m, key, rule, rec.Revision)
			for _, ip := range []string{"127.0.0.1", "::1"} {
				c, e := net.DialTimeout("tcp", net.JoinHostPort(ip, p), time.Second)
				if e != nil {
					t.Fatal(e)
				}
				c.SetDeadline(time.Now().Add(time.Second))
				var buf [5]byte
				if _, e = io.ReadFull(c, buf[:]); e != nil || string(buf[:]) != "hello" {
					t.Fatal("server greeting blocked", e)
				}
				c.Close()
			}
		}
	}
	a := streamEcho(t, "127.0.0.1:0", 'a')
	b := streamEcho(t, "127.0.0.1:0", 'b')
	m2, ws2, _ := managerListening(t, "127.0.0.1:0,tcp")
	startStreams(t, ws2)
	registry, retry := streamRegistry(t)
	db := redis.GetRedis(registry, nil)
	for _, endpoint := range []string{a, b} {
		if e := db.Do("EVAL", "redis.call('HSET',KEYS[1],ARGV[1],100);return redis.call('SET',KEYS[2],'1','EX',60)", 2, "sticky-test", "sticky-test_"+endpoint, endpoint).Error; e != nil {
			t.Fatal(e)
		}
	}
	discover.Init()
	old := discover.Config
	defer func() { discover.Stop(); discover.Config = old }()
	discover.Config.Registry = registry
	discover.Config.Calls = map[string]string{"sticky-test": "http"}
	if !discover.Start("") {
		t.Fatal("registry start")
	}
	retry(func() error {
		if len(discover.GetAppNodes("sticky-test")) != 2 {
			return fmt.Errorf("test instances not ready")
		}
		return nil
	})
	addr := ws2.TransportBindings()[0].Address
	_, p, _ := net.SplitHostPort(addr)
	rule := gateway.Layer4Rule{Enabled: true, Target: "sticky-test", Allow: []string{"127.0.0.1"}, Affinity: "sourceIP"}
	publishStream(t, m2, "tcp/"+p, rule, 0)
	read := func() byte {
		c, e := net.DialTimeout("tcp", addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(time.Second))
		c.Write([]byte{0})
		var buf [1]byte
		if _, e = io.ReadFull(c, buf[:]); e != nil {
			t.Fatal(e)
		}
		return buf[0]
	}
	chosen := read()
	for i := 0; i < 6; i++ {
		if read() != chosen {
			t.Fatal("session affinity changed")
		}
	}
	removed := a
	if chosen == 'b' {
		removed = b
	}
	if e := db.Do("EVAL", "redis.call('HDEL',KEYS[1],ARGV[1]);redis.call('DEL',KEYS[2]);return redis.call('PUBLISH','CH_'..KEYS[1],ARGV[1]..' 0')", 2, "sticky-test", "sticky-test_"+removed, removed).Error; e != nil {
		t.Fatal(e)
	}
	retry(func() error {
		nodes := discover.GetAppNodes("sticky-test")
		if len(nodes) != 1 || nodes[removed] != nil {
			return fmt.Errorf("endpoint still registered")
		}
		return nil
	})
	if read() == chosen {
		t.Fatal("removed endpoint still in use")
	}
}

func TestHostNamedServiceRoutes(t *testing.T) {
	registry, retry := streamRegistry(t)
	m, ws, _ := managerListening(t, "127.0.0.1:0,http")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.IsAbs() {
			if r.Header.Get("Proxy-Authorization") != "Bearer test" {
				w.WriteHeader(407)
				return
			}
			w.WriteHeader(202)
		} else {
			if r.Header.Get("Proxy-Authorization") != "" || r.URL.Path != "/reverse" {
				t.Error("unexpected reverse request")
			}
			w.WriteHeader(204)
		}
	}))
	defer target.Close()
	primary := streamEcho(t, "127.0.0.1:0", '!')
	const app = "route.v2"
	discover.Init()
	old := discover.Config
	ws.Config.Register = registry
	ws.Config.App = "gateway-named-port-test"
	if err := ws.Start(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	defer func() { ws.Stop(context.Background()); discover.Config = old }()
	discover.Stop()
	discover.Config.Registry = registry
	discover.Config.App = app
	discover.Config.Calls = map[string]string{app: "http"}
	if !discover.StartWithServices(primary, map[string]discover.Port{"http": {Number: target.Listener.Addr().(*net.TCPAddr).Port}}) {
		t.Fatal("start")
	}
	retry(func() error {
		if len(discover.GetAppNodes(app+":http")) != 1 {
			return fmt.Errorf("missing endpoint")
		}
		return nil
	})
	host := baseHost()
	host.HTTPS.Mode = "adaptive"
	host.HTTPS.Redirect = "off"
	host.Proxies = []service.ProxyRule{{Path: "/*", To: app + ":http/*"}}
	host.Forward = &gateway.ForwardConfig{Enabled: true, DefaultTarget: app + ":http"}
	host.ForwardDefaultAction = "allow"
	savePublish(t, m, host, 0)
	for _, test := range []struct {
		url    string
		status int
	}{{"/reverse", 204}, {"http://dest.example/fwd", 202}} {
		req := httptest.NewRequest("GET", test.url, nil)
		req.TLS = &tls.ConnectionState{ServerName: "example.test"}
		if !req.URL.IsAbs() {
			req.Host = "example.test"
		}
		req.Header.Set("Proxy-Authorization", "Bearer test")
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, req)
		if w.Code != test.status {
			t.Errorf("%s got %d want %d", test.url, w.Code, test.status)
		}
	}
}

func TestProxyLegacyPathRoundTrip(t *testing.T) {
	m, _, cfg := manager(t)
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.URL.RequestURI())
	}))
	defer backend.Close()
	host := baseHost()
	host.Proxies = []service.ProxyRule{
		{Path: "/old/*", ToApp: backend.URL, ToPath: "/base/*"},
		{Path: "/id/([0-9]+)", ToApp: backend.URL, ToPath: "/user/$1"},
		{Path: "/other/*", To: backend.URL + "/static/*"},
	}
	rec := savePublish(t, m, host, 0)
	reloaded, err := gateway.NewManager(cfg, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Close()
	for path, want := range map[string]string{"/old/a?q=1": "/base/a?q=1", "/id/123": "/user/123", "/other/b": "/static/b"} {
		result, err := reloaded.Preview(gateway.PreviewInput{Host: rec.Draft, Domain: "example.test", Path: path})
		if err != nil || result.Target != backend.URL+want {
			t.Fatalf("preview %s: %s %v", path, result.Target, err)
		}
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		req.Host = "example.test"
		reloaded.Handler().ServeHTTP(w, req)
		if w.Code != 200 || w.Body.String() != want {
			t.Fatalf("forward %s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

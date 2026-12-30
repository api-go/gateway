package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	gohttp "github.com/api-go/http"
	"github.com/api-go/log"
)

func (m *Manager) configureOriginClient() {
	timeout := time.Duration(m.server.Config.RedirectTimeout) * time.Millisecond
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	client := gohttp.NewClient(timeout)
	raw := client.GetRawClient()
	raw.Jar = nil
	m.originPool = &http.Transport{Proxy: http.ProxyFromEnvironment, DialContext: guardOrigin(m.server.Config.Listen), ForceAttemptHTTP2: true, MaxIdleConns: 1024, MaxIdleConnsPerHost: 128, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second}
	raw.Transport = m.originPool
	m.server.SetProxyHTTPClient(client)
}

// Check the address selected by net.Dialer before connect, without a preflight lookup.
func guardOrigin(listen string) func(context.Context, string, string) (net.Conn, error) {
	local := map[netip.Addr]bool{}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if ip, ok := a.(*net.IPNet); ok {
			v, _ := netip.AddrFromSlice(ip.IP)
			local[v.Unmap()] = true
		}
	}
	listeners := []netip.AddrPort{}
	for _, v := range strings.Split(listen, "|") {
		a, _, _ := strings.Cut(v, ",")
		if strings.HasPrefix(a, ":") {
			a = "0.0.0.0" + a
		}
		if ap, e := netip.ParseAddrPort(a); e == nil {
			listeners = append(listeners, ap)
		}
	}
	loop := errors.New("origin resolves to local listener")
	base := net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, ControlContext: func(_ context.Context, _, addr string, _ syscall.RawConn) error {
		ap, e := netip.ParseAddrPort(addr)
		if e != nil {
			return e
		}
		ip := ap.Addr().Unmap()
		for _, l := range listeners {
			if l.Port() == ap.Port() && (l.Addr().Unmap() == ip || l.Addr().IsUnspecified() && (ip.IsLoopback() || ip.IsUnspecified() || local[ip])) {
				log.Warning("origin loop blocked", "listener", addr)
				return loop
			}
		}
		return nil
	}}
	return base.DialContext
}

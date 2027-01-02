package gateway_test

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/api-go/cast"
	gateway "github.com/api-go/gateway/core"
)

func TestLayer4WebPassthrough(t *testing.T) {
	for _, secure := range []bool{false, true} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if (r.TLS != nil) != secure || r.Host != "origin.test" || r.URL.Path != "/origin" || r.Header.Get("X-Forwarded-For") != "" {
				t.Error("not transparent")
			}
			w.WriteHeader(204)
		})
		start := httptest.NewServer
		if secure {
			start = httptest.NewTLSServer
		}
		origin := start(h)
		defer origin.Close()
		m, ws, _ := managerListening(t, "127.0.0.1:0,tcp")
		startStreams(t, ws)
		addr := ws.TransportBindings()[0].Address
		_, p, _ := net.SplitHostPort(addr)
		rule := gateway.Layer4Rule{Enabled: true, Target: origin.Listener.Addr().String(), Allow: []string{"127.0.0.1/32"}}
		// TLS is terminated by the original server, using only its test CA.
		for i := 0; i < 2; i++ {
			if i == 1 && secure {
				break
			}
			rule.SocksUDP = i == 1
			var rev int64
			if i == 1 {
				rev = m.Nodes()[0].Transports[0].Version
			}
			rec := publishStream(t, m, "tcp/"+p, rule, rev)
			if rec.Current.SocksUDP != rule.SocksUDP {
				t.Fatal("SOCKS option not persisted")
			}
			client := origin.Client()
			client.Timeout = 3 * time.Second
			client.Transport.(*http.Transport).DisableKeepAlives = true
			req, _ := http.NewRequest("GET", strings.Replace(origin.URL, rule.Target, addr, 1)+"/origin", nil)
			req.Host = "origin.test"
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 204 {
				t.Fatal(resp.StatusCode)
			}
			if secure && (resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12) {
				t.Fatal("TLS not passed through")
			}
		}
		for _, key := range []string{"tcp/80", "tcp/443"} {
			if _, err := m.ChangeLayer4(gateway.Layer4Change{Action: "preview", Key: key, Rule: rule}, "test"); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestLayer4SocksAssociation(t *testing.T) {
	for _, tc := range []struct {
		front, back string
		method      byte
	}{{"127.0.0.1:0", "[::1]:0", 2}, {"[::1]:0", "127.0.0.1:0", 0}} {
		m, ws, _ := managerListening(t, tc.front+",tcp")
		startStreams(t, ws)
		addr := ws.TransportBindings()[0].Address
		_, p, _ := net.SplitHostPort(addr)
		l, e := net.Listen("tcp", tc.back)
		if e != nil {
			t.Fatal(e)
		}
		defer l.Close()
		u, e := net.ListenUDP("udp", &net.UDPAddr{IP: l.Addr().(*net.TCPAddr).IP})
		if e != nil {
			t.Fatal(e)
		}
		defer u.Close()
		rule := gateway.Layer4Rule{Enabled: true, Target: l.Addr().String(), Allow: []string{"127.0.0.1/32", "::1/128"}, SocksUDP: true, IdleSeconds: 3}
		raw, _ := cast.ToJSON(rule)
		if !strings.Contains(raw, "socksUDP") {
			t.Fatal(raw)
		}
		if _, e := m.ChangeLayer4(gateway.Layer4Change{Key: "udp/" + p, Action: "preview", Rule: rule}, "test"); e == nil {
			t.Fatal("UDP control rule accepted")
		}
		publishStream(t, m, "tcp/"+p, rule, 0)
		c, e := net.DialTimeout("tcp", addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		upstream, e := l.Accept()
		if e != nil {
			t.Fatal(e)
		}
		defer upstream.Close()
		until := time.Now().Add(4 * time.Second)
		for _, conn := range []net.Conn{c, upstream, u} {
			conn.SetDeadline(until)
		}
		pass := func(src, dst net.Conn, b []byte) {
			t.Helper()
			for _, v := range b {
				if _, e := src.Write([]byte{v}); e != nil {
					t.Fatal(e)
				}
			}
			r := make([]byte, len(b))
			if _, err := io.ReadFull(dst, r); err != nil || !bytes.Equal(r, b) {
				t.Fatal("frame", r, err)
			}
		}
		pass(c, upstream, []byte{5, 1, tc.method})
		pass(upstream, c, []byte{5, tc.method})
		if tc.method == 2 {
			pass(c, upstream, []byte{1, 1, 'a', 1, 'b'})
			pass(upstream, c, []byte{1, 0})
		}
		pass(c, upstream, []byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
		bound := u.LocalAddr().(*net.UDPAddr).AddrPort()
		ip := bound.Addr().Unmap()
		reply := []byte{5, 0, 0, 1}
		if ip.Is6() {
			reply[3] = 4
		}
		upstream.Write(binary.BigEndian.AppendUint16(append(reply, ip.AsSlice()...), bound.Port()))
		r := bufio.NewReader(c)
		b := make([]byte, 4)
		if _, e = io.ReadFull(r, b); e != nil || b[1] != 0 {
			t.Fatal("association failed", e, b)
		}
		size := 4
		if b[3] == 4 {
			size = 16
		}
		b = make([]byte, size+2)
		if _, e = io.ReadFull(r, b); e != nil || !net.IP(b[:size]).Equal(c.RemoteAddr().(*net.TCPAddr).IP) {
			t.Fatal("wrong relay", b, e)
		}
		relay := &net.UDPAddr{IP: b[:size], Port: int(binary.BigEndian.Uint16(b[size:]))}
		client, e := net.DialUDP("udp", nil, relay)
		if e != nil {
			t.Fatal(e)
		}
		defer client.Close()
		client.SetDeadline(until)
		packet := []byte{0, 0, 0, 3, 1, 'a', 0, 53, 7, 6, 5}
		client.Write([]byte{0, 0, 1, 1, 127, 0, 0, 1, 0, 1})
		client.Write(packet)
		buf := make([]byte, 80)
		n, src, e := u.ReadFromUDP(buf)
		if e != nil || !bytes.Equal(buf[:n], packet) {
			t.Fatal("bad upstream", e)
		}
		u.WriteToUDP(packet, src)
		if n, e = client.Read(buf); e != nil || !bytes.Equal(buf[:n], packet) {
			t.Fatal("bad reply", e)
		}
		other, e := net.DialUDP("udp", nil, relay)
		if e != nil {
			t.Fatal(e)
		}
		other.Write(packet)
		other.Close()
		u.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, _, e = u.ReadFromUDP(buf); e == nil {
			t.Fatal("source port changed")
		}
		c.Close()
		if _, e = upstream.Read(buf); e != io.EOF {
			t.Fatal("association outlived control", e)
		}
		client.Write(packet)
		u.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, _, e = u.ReadFromUDP(buf); e == nil {
			t.Fatal("orphan relay")
		}
	}
}

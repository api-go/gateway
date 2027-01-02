package gateway

import (
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"

	"github.com/api-go/safe"
)

// bridgeSOCKS handles only the framing needed for UDP ASSOCIATE. HTTP and
// ordinary SOCKS CONNECT resume the transparent TCP copy without read-ahead.
// The upstream owns method selection and authentication, including failed replies.
func bridgeSOCKS(client, target net.Conn, st *streamStats, touch func(), current func() bool) bool {
	var b [258]byte
	defer safe.ZeroMemory(b[:])
	read := func(c net.Conn, n int) bool { _, e := io.ReadFull(c, b[:n]); return e == nil }
	send := func(c net.Conn, n int) bool {
		k, e := c.Write(b[:n])
		if c == target {
			st.in.Add(int64(k))
		} else {
			st.out.Add(int64(k))
		}
		return e == nil && k == n
	}
	copyN := func(dst, src net.Conn, n int) bool { return read(src, n) && send(dst, n) }
	field := func() bool { return copyN(target, client, 1) && b[0] > 0 && copyN(target, client, int(b[0])) }
	if !copyN(target, client, 1) {
		return false
	}
	if b[0] != 5 {
		return true
	}
	if !field() || !copyN(client, target, 2) || b[0] != 5 {
		return false
	}
	switch b[1] {
	case 0:
	case 2:
		if !copyN(target, client, 1) || b[0] != 1 || !field() || !field() {
			return false
		}
		safe.ZeroMemory(b[:])
		if !copyN(client, target, 2) || b[0] != 1 || b[1] != 0 {
			return false
		}
	default:
		// Other methods may add encryption/framing. Keep the stream opaque.
		return b[1] != 255
	}
	if !read(client, 3) {
		return false
	}
	if b[0] != 5 || b[1] != 3 || b[2] != 0 {
		return send(target, 3)
	}
	denied := func(code byte) bool {
		st.rejected.Add(1)
		client.Write([]byte{5, code, 0, 1, 0, 0, 0, 0, 0, 0})
		return false
	}
	want, ok := socksUDPEndpoint(client)
	peer := client.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	if !ok || (!want.Addr().IsUnspecified() && want.Addr() != peer) || !current() {
		return denied(2)
	}
	// The backend must pin packets to the gateway peer, not to the original
	// client. The original requested IP/port are enforced on the frontend.
	if _, e := target.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); e != nil || !read(target, 3) || b[0] != 5 || b[2] != 0 {
		return denied(1)
	}
	if b[1] != 0 {
		return denied(b[1])
	}
	bound, ok := socksUDPEndpoint(target)
	backend := target.RemoteAddr().(*net.TCPAddr).AddrPort().Addr().Unmap()
	if !ok || bound.Port() == 0 || (!bound.Addr().IsUnspecified() && bound.Addr() != backend) {
		return denied(2)
	}
	local := target.LocalAddr().(*net.TCPAddr)
	back, err := net.DialUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone}, net.UDPAddrFromAddrPort(netip.AddrPortFrom(backend, bound.Port())))
	if err != nil {
		return denied(1)
	}
	defer back.Close()
	local = client.LocalAddr().(*net.TCPAddr)
	front, err := net.ListenUDP("udp", &net.UDPAddr{IP: local.IP, Zone: local.Zone})
	if err != nil {
		return denied(1)
	}
	defer front.Close()
	addr := front.LocalAddr().(*net.UDPAddr).AddrPort()
	ip := addr.Addr().Unmap()
	reply := []byte{5, 0, 0, 1}
	if ip.Is6() {
		reply[3] = 4
	}
	reply = binary.BigEndian.AppendUint16(append(reply, ip.AsSlice()...), addr.Port())
	if _, err = client.Write(reply); err != nil {
		return false
	}
	touch()
	// The first valid datagram fixes the source port for this association.
	// Each direction owns a separate buffer. Either TCP close, the shared idle
	// deadline or withdrawal of the rule ends the entire association.
	var source atomic.Pointer[netip.AddrPort]
	var wg sync.WaitGroup
	closeAll := sync.OnceFunc(func() { client.Close(); target.Close(); front.Close(); back.Close() })
	for _, c := range []net.Conn{client, target} {
		wg.Go(func() { defer closeAll(); var one [1]byte; c.Read(one[:]) })
	}
	wg.Go(func() {
		defer closeAll()
		buf := make([]byte, 65535)
		for {
			n, from, e := front.ReadFromUDPAddrPort(buf)
			if e != nil || !current() {
				return
			}
			if from.Addr().Unmap() != peer || want.Port() != 0 && from.Port() != want.Port() || !socksDatagram(buf[:n]) {
				continue
			}
			if src := source.Load(); src == nil {
				source.Store(&from)
			} else if *src != from {
				continue
			}
			if _, e = back.Write(buf[:n]); e != nil {
				return
			}
			st.in.Add(int64(n))
			touch()
		}
	})
	wg.Go(func() {
		defer closeAll()
		buf := make([]byte, 65535)
		for {
			n, e := back.Read(buf)
			if e != nil || !current() {
				return
			}
			src := source.Load()
			if src == nil || !socksDatagram(buf[:n]) {
				continue
			}
			if _, e = front.WriteToUDPAddrPort(buf[:n], *src); e != nil {
				return
			}
			st.out.Add(int64(n))
			touch()
		}
	})
	wg.Wait()
	return false
}

func socksUDPEndpoint(r io.Reader) (netip.AddrPort, bool) {
	var b [18]byte
	if _, err := io.ReadFull(r, b[:1]); err != nil {
		return netip.AddrPort{}, false
	}
	n := 4
	if b[0] == 4 {
		n = 16
	} else if b[0] != 1 {
		return netip.AddrPort{}, false
	}
	if _, err := io.ReadFull(r, b[:n+2]); err != nil {
		return netip.AddrPort{}, false
	}
	ip, _ := netip.AddrFromSlice(b[:n])
	return netip.AddrPortFrom(ip.Unmap(), binary.BigEndian.Uint16(b[n:])), true
}

func socksDatagram(b []byte) bool {
	if len(b) < 4 || b[0]|b[1]|b[2] != 0 {
		return false
	}
	switch b[3] {
	case 1:
		return len(b) >= 10
	case 4:
		return len(b) >= 22
	case 3:
		return len(b) >= 7 && b[4] > 0 && len(b) >= 7+int(b[4])
	}
	return false
}

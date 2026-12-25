package health_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/api-go/gateway/core/internal/health"
)

func TestTCP(t *testing.T) {
	const ok = `PONG {"v":1,"service":"penreceiver","status":"ok"}` + "\n"
	for _, tc := range []struct {
		name, response string
		want           bool
	}{
		{"ok", ok, true},
		{"bare", "PONG\n", true},
		{"crlf", "PONG\r\n", true},
		{"plainText", "PONG ready\n", true},
		{"emptyObject", "PONG {}\n", true},
		{"wrongToken", "PONGX\n", false},
		{"notPong", "OK\n", false},
		{"emptyLine", "\n", false},
		{"nullStatus", `PONG {"status":null}` + "\n", false},
		{"unavailable", strings.Replace(ok, "ok", "unavailable", 1), false},
		{"version", strings.Replace(ok, "1", "2", 1), true},
		{"versionType", strings.Replace(ok, "1", `"1"`, 1), true},
		{"otherService", strings.Replace(ok, "penreceiver", "other", 1), true},
		{"minimal", `PONG {"status":"ok"}` + "\n", true},
		{"missingStatus", `PONG {"v":1,"service":"penreceiver"}` + "\n", true},
		{"emptyStatus", `PONG {"status":""}` + "\n", false},
		{"invalidStatus", `PONG {"status":true}` + "\n", false},
		{"missingPrefix", ok[5:], false},
		{"brokenJSON", "PONG {\n", true},
		{"noNewline", strings.TrimSpace(ok), false},
		{"oversize", "PONG " + strings.Repeat(" ", 4096) + ok[5:], false},
		{"timeout", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				c, err := l.Accept()
				if err != nil {
					t.Error(err)
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(2 * time.Second))
				line, err := bufio.NewReader(c).ReadString('\n')
				if err != nil || line != "PING\n" {
					t.Errorf("got %q %v", line, err)
					return
				}
				if tc.response == "" {
					_, _ = io.Copy(io.Discard, c)
					return
				}
				_, _ = io.WriteString(c, tc.response)
				if tc.want {
					_, _ = io.Copy(io.Discard, c)
				}
			}()
			got := health.TCP(context.Background(), l.Addr().String(), 500*time.Millisecond)
			l.Close()
			<-done
			if got != tc.want {
				t.Fatalf("got %t want %t", got, tc.want)
			}
		})
	}
}

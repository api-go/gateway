// Package health implements deployment health probes.
package health

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"time"

	"github.com/api-go/cast"
)

// TCP checks a single bounded PONG line without waiting for the server to close.
func TCP(ctx context.Context, address string, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return false
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return false
	}
	if _, err = io.WriteString(conn, "PING\n"); err != nil {
		return false
	}
	line, err := bufio.NewReaderSize(conn, 4096).ReadSlice('\n')
	if err != nil {
		return false
	}
	// A standalone PONG is sufficient for legacy responders. Only a JSON
	// object with an explicit status adds a readiness requirement.
	rest, ok := bytes.CutPrefix(line, []byte("PONG"))
	if !ok || len(rest) == 0 || !bytes.ContainsAny(rest[:1], " \t\r\n") {
		return false
	}
	payload := bytes.TrimSpace(rest)
	if len(payload) == 0 || payload[0] != '{' || !json.Valid(payload) {
		return true
	}
	pong, err := cast.FromJSON[map[string]any](payload)
	status, present := pong["status"]
	return err == nil && (!present || status == "ok")
}

package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// Cooperative local services receive the listening socket on fd 3.
// Signal readiness on fd 4, then wait for ownership of mutable state on fd 5.
type activation struct{ socket, ready, report, gate, commit *os.File }

func activated(a deploymentApp) bool {
	return len(a.Ports) == 1 && strings.Contains("\n"+a.Files["process.env"]+"\n", "\nGATEWAY_SOCKET_ACTIVATION=1\n")
}
func (x *activation) close() {
	for _, f := range []*os.File{x.socket, x.ready, x.report, x.gate, x.commit} {
		if f != nil {
			f.Close()
		}
	}
}
func (x *activation) prepare(cmd *exec.Cmd, a deploymentApp, old *managedProcess) error {
	if !activated(a) {
		return nil
	}
	if old != nil {
		x.socket = old.socket
	} else {
		l, e := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: int(a.Ports[0].Host)})
		if e != nil {
			return e
		}
		defer l.Close()
		x.socket, e = l.File()
		if e != nil {
			return e
		}
	}
	var e error
	x.ready, x.report, e = os.Pipe()
	if e != nil {
		return e
	}
	x.gate, x.commit, e = os.Pipe()
	if e != nil {
		return e
	}
	cmd.ExtraFiles = []*os.File{x.socket, x.report, x.gate}
	cmd.Env = append(cmd.Env, "GATEWAY_ACTIVATION_FD=3")
	return nil
}
func (x *activation) transfer(ctx context.Context, old *managedProcess, timeout int) error {
	if x.socket == nil {
		return nil
	}
	x.report.Close()
	x.gate.Close()
	done := make(chan error, 1)
	go func() {
		var b [1]byte
		_, e := io.ReadFull(x.ready, b[:])
		if e == nil && b[0] != 1 {
			e = errors.New("application not ready")
		}
		done <- e
	}()
	check, cancel := context.WithTimeout(ctx, time.Duration(max(5, timeout))*time.Second)
	defer cancel()
	select {
	case <-check.Done():
		return check.Err()
	case e := <-done:
		if e != nil {
			return fmt.Errorf("activation readiness: %w", e)
		}
	}
	if old != nil {
		if old.verify != nil && !old.verify() {
			return errors.New("process identity changed")
		}
		if err := old.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			return err
		}
		old.waitStopped()
	}
	_, e := x.commit.Write([]byte{1})
	return e
}

//go:build !windows

package gateway_test

import (
	"bytes"
	"crypto/ed25519"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"golang.org/x/crypto/ssh"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoteCallsSSH(t *testing.T) {
	if _, e := exec.LookPath("curl"); e != nil {
		t.Skip("missing curl")
	}
	dir, e := os.MkdirTemp("/tmp", "gw-ssh-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	sub := filepath.Join(dir, ".gateway-deployment/demo/test/r1/.managed/calls")
	if e = os.MkdirAll(sub, 0700); e != nil {
		t.Fatal(e)
	}
	script := filepath.Join(dir, "docker")
	if e = file.Write(script, "#!/bin/sh\n[ \"$1\" = inspect ] && [ \"$4\" = demo-test ] && echo r1\n"); e != nil {
		t.Fatal(e)
	}
	if e = os.Chmod(script, 0700); e != nil {
		t.Fatal(e)
	}
	unix, e := net.Listen("unix", filepath.Join(sub, "control.sock"))
	if e != nil {
		t.Fatal(e)
	}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path != "/calls" || r.Method != "PUT" || string(body) != "fixture-body" {
			w.WriteHeader(400)
			return
		}
		w.WriteHeader(204)
	})}
	go server.Serve(unix)
	defer server.Close()
	listen, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer listen.Close()
	signer := func() ssh.Signer {
		_, key, e := ed25519.GenerateKey(nil)
		if e != nil {
			t.Fatal(e)
		}
		s, e := ssh.NewSignerFromKey(key)
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	host, user := signer(), signer()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() != "docker" || !bytes.Equal(k.Marshal(), user.PublicKey().Marshal()) {
			return nil, os.ErrPermission
		}
		return nil, nil
	}}
	cfg.AddHostKey(host)
	done := make(chan error, 1)
	go func() {
		done <- gateway.SSHDeliveryForTest(t.Context(), listen.Addr().String(), ssh.FingerprintSHA256(host.PublicKey()), user)
	}()
	c, e := listen.Accept()
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(8 * time.Second))
	sc, chans, reqs, e := ssh.NewServerConn(c, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	ch, commands, e := (<-chans).Accept()
	if e != nil {
		t.Fatal(e)
	}
	cmd := <-commands
	var payload struct{ Command string }
	if cmd.Type != "exec" || ssh.Unmarshal(cmd.Payload, &payload) != nil || bytes.Contains(cmd.Payload, []byte("fixture-body")) {
		t.Fatal("unexpected command")
	}
	cmd.Reply(true, nil)
	run := exec.CommandContext(t.Context(), "sh", "-c", payload.Command)
	run.Env = []string{"HOME=" + dir, "PATH=" + dir + ":/usr/bin:/bin"}
	run.Stdin = ch
	if e = run.Run(); e != nil {
		t.Fatal(e)
	}
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
	ch.Close()
	if e = <-done; e != nil {
		t.Fatal(e)
	}
}

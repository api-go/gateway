package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/log/collector"
	"github.com/api-go/safe"
)

func runLogCollectorCommand() error {
	address := os.Getenv("LOG_COLLECTOR_LISTEN")
	dir := os.Getenv("LOG_COLLECTOR_DIRECTORY")
	write, read := os.Getenv("LOG_COLLECTOR_TOKEN"), os.Getenv("LOG_COLLECTOR_READ_TOKEN")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	policy, err := cast.FromJSON[collector.IndexPolicy]([]byte(os.Getenv("LOG_COLLECTOR_INDEX")))
	if err != nil && os.Getenv("LOG_COLLECTOR_INDEX") != "" {
		return errors.New("invalid collector index settings")
	}
	return serveCollector(ctx, address, dir, write, read, policy)
}
func serveCollector(ctx context.Context, address, dir, write, read string, policy collector.IndexPolicy) error {
	if address == "" || dir == "" || write == "" || read == "" || write == read {
		return errors.New("collector listener, directory, and distinct write/read tokens are required")
	}
	if err := file.Mkdir(dir); err != nil {
		return err
	}
	writeToken := safe.NewSafeBufAndErase([]byte(write))
	defer writeToken.Close()
	readToken := safe.NewSafeBufAndErase([]byte(read))
	defer readToken.Close()
	handler := &collector.Server{Dir: dir, WriteToken: writeToken, ReadToken: readToken}
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return err
	}
	defer listener.Close()
	index := collector.NewDailyIndex(dir, policy)
	handler.Index = index
	indexCtx, stopIndex := context.WithCancel(ctx)
	indexDone := make(chan struct{})
	go func() { defer close(indexDone); index.Run(indexCtx) }()
	defer func() { stopIndex(); <-indexDone; _ = index.Close() }()
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
		return nil
	}
}

// Resolve the Gateway's OS zone name when TZ is unset. Debian and Ubuntu
// publish the selected zone via /etc/localtime.
func gatewayLogTimezone() (string, string) {
	const local = "/etc/localtime"
	const tzdir = "/usr/share/zoneinfo/"
	zone := time.Local.String()
	if zone == "Local" || strings.HasPrefix(zone, "/") {
		if resolved, err := filepath.EvalSymlinks(local); err == nil && strings.HasPrefix(resolved, tzdir) {
			return strings.TrimPrefix(resolved, tzdir), resolved
		}
		return ":/etc/localtime", local
	}
	return zone, filepath.Join(tzdir, zone)
}

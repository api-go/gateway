package gateway

import (
	"context"
	"errors"
	"github.com/api-go/log"
	"path/filepath"
	"sync"
)

type localCollector struct {
	sync.Mutex
	closed  bool
	current deploymentLogCollector
	cancel  context.CancelFunc
	done    chan struct{}
}

func (d *localCollector) stop() {
	if d.cancel != nil {
		d.cancel()
		<-d.done
		d.cancel = nil
	}
}
func (d *localCollector) close()       { d.Lock(); defer d.Unlock(); d.closed = true; d.stop() }
func (m *Manager) localLogDir() string { return filepath.Join(m.config.DataDir, "local-logs") }
func (m *Manager) startLocalLogs(value deploymentLogCollector) error {
	d := &m.localLogs
	d.Lock()
	defer d.Unlock()
	if d.closed {
		return errors.New("manager closed")
	}
	if d.cancel != nil && d.current == value {
		select {
		case <-d.done:
		default:
			return nil
		}
	}
	d.stop()
	w, r, err := m.logCollectorCredentials(value.Secret)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	d.current, d.cancel, d.done = value, cancel, done
	go func() {
		defer close(done)
		if err := serveCollector(ctx, "127.0.0.1:"+collectorPort, m.localLogDir(), w, r, value.Policy.Index); err != nil {
			log.Warning("local collector stopped", "error", err.Error())
		}
	}()
	return nil
}

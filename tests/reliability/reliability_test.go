package reliability_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
)

type scenario struct {
	App            string
	Service        string
	WorkURL        string
	AdminURL       string
	TokenEnv       string
	BurstClients   int
	BurstInstances int
	FailAppNode    []string
	RestoreAppNode []string
	FailGateway    []string
	RestoreGateway []string
	CheckTakeover  []string
}

type deploymentStatus struct {
	Releases map[string]struct {
		Nodes   []struct{ Address string }
		Done    bool
		Error   string
		Retired []struct{ Address string }
	}
	Discover map[string][]struct {
		Address string
		Alive   bool
	}
}

func TestClusterReliability(t *testing.T) {
	config := os.Getenv("GATEWAY_RELIABILITY_CONFIG")
	if config == "" {
		t.Skip("set GATEWAY_RELIABILITY_CONFIG to a cluster fixture outside the repository")
	}
	content, err := file.Read(config)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := cast.FromJSON[scenario](content)
	if err != nil {
		t.Fatal(err)
	}
	token := os.Getenv(settings.TokenEnv)
	if settings.App == "" || settings.Service == "" || token == "" ||
		settings.BurstClients < 2 || settings.BurstInstances < 3 ||
		len(settings.FailAppNode) == 0 || len(settings.RestoreAppNode) == 0 ||
		len(settings.FailGateway) == 0 || len(settings.RestoreGateway) == 0 || len(settings.CheckTakeover) == 0 {
		t.Fatal("a dedicated Discover app, admin token, burst settings, and all fault and recovery commands are required")
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	work, err := url.Parse(settings.WorkURL)
	if err != nil || work.Host == "" {
		t.Fatal("invalid work URL")
	}

	waitFor := func(t *testing.T, want, retired int, previous []string) []string {
		t.Helper()
		deadline := time.NewTimer(4 * time.Minute)
		defer deadline.Stop()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		var last string
		for {
			req, err := http.NewRequest(http.MethodGet, strings.TrimRight(settings.AdminURL, "/")+"/api/v1/deployment", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
			res, err := client.Do(req)
			if err == nil {
				body, readErr := io.ReadAll(io.LimitReader(res.Body, 8<<20))
				_ = res.Body.Close()
				if readErr == nil && res.StatusCode == http.StatusOK {
					status, decodeErr := cast.FromJSON[deploymentStatus](body)
					if decodeErr != nil {
						t.Fatal(decodeErr)
					}
					release := status.Releases[settings.App]
					if release.Error != "" {
						t.Fatal(release.Error)
					}
					live := 0
					for _, node := range status.Discover[settings.Service] {
						if node.Alive {
							live++
						}
					}
					last = fmt.Sprintf("assigned=%d live=%d retired=%d", len(release.Nodes), live, len(release.Retired))
					nodes := make([]string, 0, len(release.Nodes))
					for _, node := range release.Nodes {
						nodes = append(nodes, node.Address)
					}
					sort.Strings(nodes)
					if release.Done && len(nodes) == want && live == want && !slices.Equal(nodes, previous) &&
						(retired < 0 || len(release.Retired) == retired) {
						t.Log(last)
						return nodes
					}
				} else {
					last = res.Status
				}
			} else {
				last = err.Error()
			}
			select {
			case <-deadline.C:
				t.Fatalf("waiting for %d instances: %s", want, last)
				return nil
			case <-ticker.C:
			}
		}
	}

	startTraffic := func(t *testing.T, clients int, delay, interval time.Duration) func() {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		var successful atomic.Int64
		target := *work
		query := target.Query()
		query.Set("delay", delay.String())
		target.RawQuery = query.Encode()
		for range clients {
			wg.Go(func() {
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					request, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
					if err != nil {
						t.Errorf("build work request: %v", err)
						return
					}
					response, err := client.Do(request)
					if err == nil {
						var body []byte
						body, err = io.ReadAll(io.LimitReader(response.Body, 2048))
						_ = response.Body.Close()
						if err == nil && (response.StatusCode != http.StatusOK || string(body) != "ok") {
							err = fmt.Errorf("unexpected response status %d", response.StatusCode)
						}
					}
					if err == nil {
						successful.Add(1)
					} else if ctx.Err() == nil {
						t.Errorf("work request failed: %v", err)
					}
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
				}
			})
		}
		return func() {
			cancel()
			wg.Wait()
			t.Logf("successful work requests: %d", successful.Load())
			if successful.Load() == 0 {
				t.Error("no successful work requests")
			}
		}
	}

	run := func(t *testing.T, args []string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		if err := exec.CommandContext(ctx, args[0], args[1:]...).Run(); err != nil {
			t.Fatalf("fault fixture command failed: %v", err)
		}
	}
	const minimum = 2
	waitFor(t, minimum, 0, nil)
	passed := t.Run("burst and quiet traffic", func(t *testing.T) {
		stopBaseline := startTraffic(t, 1, 10*time.Millisecond, 200*time.Millisecond)
		defer stopBaseline()
		func() {
			stopBurst := startTraffic(t, settings.BurstClients, 2*time.Second, 50*time.Millisecond)
			defer stopBurst()
			waitFor(t, settings.BurstInstances, 0, nil)
		}()
		waitFor(t, minimum, 0, nil)
	})
	if !passed {
		t.Fatal("cluster did not reach a stable baseline")
	}

	t.Run("Docker node failure", func(t *testing.T) {
		stop := startTraffic(t, 1, 50*time.Millisecond, 100*time.Millisecond)
		defer stop()
		t.Cleanup(func() { run(t, settings.RestoreAppNode) })
		previous := waitFor(t, minimum, 0, nil)
		run(t, settings.FailAppNode)
		waitFor(t, minimum, -1, previous)
	})

	t.Run("Gateway leader failure", func(t *testing.T) {
		stop := startTraffic(t, 1, 50*time.Millisecond, 100*time.Millisecond)
		defer stop()
		t.Cleanup(func() { run(t, settings.RestoreGateway) })
		run(t, settings.FailGateway)
		run(t, settings.CheckTakeover)
		waitFor(t, minimum, -1, nil)
	})
}

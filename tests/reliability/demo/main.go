// The reliability demo serves deliberately slow requests through Discover.
package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/api-go/config"
	"github.com/api-go/discover"
	"github.com/api-go/log"
	"github.com/api-go/service"
)

func main() {
	server := service.NewWebServer()
	var settings struct {
		Message string
		Target  string
	}
	if err := config.Load(&settings, "reliability"); err != nil {
		log.DefaultLogger.Error("cannot load reliability configuration", "error", err.Error())
		os.Exit(1)
	}
	if err := config.Load(&server.Config, "service"); err != nil {
		log.DefaultLogger.Error("cannot load service configuration", "error", err.Error())
		os.Exit(1)
	}
	server.Config.App = os.Getenv("RELIABILITY_APP")
	server.Config.Register = os.Getenv("RELIABILITY_REDIS")
	server.Config.Listen = os.Getenv("RELIABILITY_LISTEN")
	if server.Config.App == "" {
		server.Config.App = os.Getenv("DISCOVER_APP")
	}
	if server.Config.Register == "" {
		server.Config.Register = os.Getenv("DISCOVER_REGISTRY")
	}
	if server.Config.Listen == "" {
		server.Config.Listen = ":0,h2c"
	}
	if server.Config.App == "" || server.Config.Register == "" || server.Config.Listen == "" {
		log.DefaultLogger.Error("reliability demo requires app, Redis and listen settings")
		os.Exit(1)
	}
	node, err := os.Hostname()
	if err != nil {
		log.DefaultLogger.Error("cannot get hostname", "error", err.Error())
		os.Exit(1)
	}
	if instance := os.Getenv("DEPLOYMENT_INSTANCE_ID"); instance != "" {
		node = instance
	}
	server.Register(http.MethodGet, "/healthz", func() string { return "ok" })
	server.Register(http.MethodGet, "/configured", func() string { return settings.Message })
	server.SetAuthChecker(func(level int, _ *log.Logger, _ *string, _ map[string]any, request *service.Request, _ *service.Response, _ *service.WebServiceOptions) (bool, any) {
		if level == 0 {
			return true, nil
		}
		tokens := request.Request.Header.Values("Access-Token")
		if len(tokens) != 1 {
			return false, nil
		}
		granted, valid := server.ValidateAccessToken(tokens[0])
		return valid && granted >= level, nil
	})
	server.Register(http.MethodGet, "/private", func() string { return settings.Message }).Auth(1)
	if settings.Target != "" {
		server.Register(http.MethodGet, "/call", func(request *service.Request, response *service.Response) {
			result := discover.NewCaller(request.Request, log.DefaultLogger).Get(settings.Target, "/private")
			if result.Error != nil || result.Response == nil {
				response.WriteHeader(http.StatusBadGateway)
				return
			}
			response.WriteHeader(result.Response.StatusCode)
			response.WriteString(string(result.Bytes()))
		})
	}
	server.Register(http.MethodGet, "/work", func(request *service.Request, response *service.Response) {
		delay, err := time.ParseDuration(request.URL.Query().Get("delay"))
		if err != nil || delay < 0 || delay > 10*time.Second {
			response.WriteHeader(http.StatusBadRequest)
			return
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
			response.Header().Set("X-Reliability-Instance", node)
			log.Info("reliability request completed", "instance", node)
			response.WriteString("ok")
		case <-request.Context().Done():
		}
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := server.Start(ctx, log.DefaultLogger); err != nil && ctx.Err() == nil {
		log.DefaultLogger.Error("cannot start reliability demo", "error", err.Error())
		os.Exit(1)
	}
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = server.Stop(shutdown)
}

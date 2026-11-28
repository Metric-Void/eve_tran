package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"eve-tran/internal/config"
	"eve-tran/internal/debugui"
	"eve-tran/internal/httpapi"
	appruntime "eve-tran/internal/runtime"
	"eve-tran/internal/translation"

	"github.com/gin-gonic/gin"
)

func main() {
	path := flag.String("config", "config.yaml", "YAML configuration path")
	healthcheck := flag.Bool("healthcheck", false, "check local process liveness and exit")
	flag.Parse()
	if *healthcheck {
		client := &http.Client{Timeout: 3 * time.Second}
		response, err := client.Get("http://127.0.0.1:8080/healthz")
		if err != nil {
			os.Exit(1)
		}
		_ = response.Body.Close()
		if response.StatusCode != 200 {
			os.Exit(1)
		}
		return
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	if err := run(*path, logger); err != nil {
		logger.Error("service stopped", "error", err)
		os.Exit(1)
	}
}

func run(path string, logger *slog.Logger) error {
	if err := config.LoadDotEnv(path); err != nil {
		return err
	}
	if os.Getenv("GIN_MODE") == "" {
		gin.SetMode(gin.ReleaseMode)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := appruntime.New(ctx, path, translation.New)
	if err != nil {
		return err
	}
	defer store.Close()
	handler, err := httpapi.New(store, logger)
	if err != nil {
		return err
	}
	server := &http.Server{
		Addr: store.Current().Server.Address, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
		WriteTimeout: 5*time.Minute + 10*time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 16 << 10,
		BaseContext:    func(net.Listener) context.Context { return ctx },
	}
	reloads := make(chan os.Signal, 1)
	signal.Notify(reloads, syscall.SIGHUP)
	defer signal.Stop(reloads)
	reloadDone := make(chan struct{})
	go func() {
		defer close(reloadDone)
		for {
			select {
			case <-ctx.Done():
				return
			case <-reloads:
				if err := store.Reload(ctx); err != nil {
					logger.Warn("configuration reload rejected", "error", err)
				} else {
					logger.Info("configuration reloaded", "glossary_revision", store.Current().Glossary.Revision)
				}
			}
		}
	}()
	defer func() {
		stop()
		<-reloadDone
	}()
	servers := []*http.Server{server}
	if settings := store.Current().Debug; settings.Enabled {
		debug, err := debugui.New(store, handler)
		if err != nil {
			return err
		}
		servers = append(servers, &http.Server{
			Addr: settings.Address, Handler: debug, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
			WriteTimeout: 5*time.Minute + 10*time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
			BaseContext: func(net.Listener) context.Context { return ctx },
		})
		logger.Warn("local debug interface enabled; authenticated traces contain private text",
			"address", settings.Address, "embedding_generation_paused", settings.EmbeddingsPaused)
	}
	defer func() {
		stop()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, server := range servers {
			if err := server.Shutdown(shutdown); err != nil {
				_ = server.Close()
			}
		}
	}()
	failures := make(chan error, len(servers))
	for _, server := range servers {
		go func() { failures <- server.ListenAndServe() }()
	}
	logger.Info("service starting", "address", server.Addr, "grounding", store.Current().GroundingMode())
	select {
	case err := <-failures:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		return nil
	}
}

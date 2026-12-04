package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/Ankit-x1/relay/internal/auth"
	"github.com/Ankit-x1/relay/internal/backend"
	"github.com/Ankit-x1/relay/internal/config"
	"github.com/Ankit-x1/relay/internal/gateway"
	"github.com/Ankit-x1/relay/internal/metrics"
)

func newLogger(w io.Writer, level, format string) *slog.Logger {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	handlerOptions := &slog.HandlerOptions{Level: l}
	var handler slog.Handler
	if format == "text" {
		handler = slog.NewTextHandler(w, handlerOptions)
	} else {
		handler = slog.NewJSONHandler(w, handlerOptions)
	}
	return slog.New(handler).With("service", "relay")
}

func main() {
	if err := run(); err != nil {
		slog.Error("relay stopped", "error", err)
		os.Exit(1)
	}
}
func run() error {
	path := flag.String("config", "configs/relay.example.yaml", "YAML configuration file")
	check := flag.Bool("check-config", false, "validate configuration and environment, then exit")
	flag.Parse()
	c, err := config.Load(*path)
	if err != nil {
		return err
	}
	logger := newLogger(os.Stdout, c.Logging.Level, c.Logging.Format)
	a, err := auth.New(c.Authentication, c.RateLimit, os.Getenv)
	if err != nil {
		return err
	}
	registry, err := backend.New(c.Backends, c.Health.FailureThreshold, os.Getenv)
	if err != nil {
		return err
	}
	if *check {
		logger.Info("configuration and environment are valid")
		return nil
	}
	if !c.Authentication.Enabled {
		logger.Warn("authentication disabled; all callers share one anonymous rate limit")
	}
	m := metrics.New()
	g := gateway.New(c, registry, a, m, logger)
	defer g.Close()
	// Health worker, HTTP requests, and signal watcher have independent ownership.
	healthCtx, stopHealth := context.WithCancel(context.Background())
	defer stopHealth()
	healthDone := make(chan struct{})
	go func() {
		defer close(healthDone)
		registry.RunHealth(healthCtx, c.Health.Interval.Value(), c.Health.Timeout.Value(), func() { m.UpdateHealth(registry) })
	}()
	defer func() { stopHealth(); <-healthDone }()
	requestCtx, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	srv := g.Server()
	srv.BaseContext = func(net.Listener) context.Context { return requestCtx }
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stopSignals()
	listener, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	serverDone := make(chan error, 1)
	go func() { serverDone <- srv.Serve(listener) }()
	logger.Info("relay listening", "address", srv.Addr, "models", registry.Models())
	select {
	case err := <-serverDone:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-signalCtx.Done():
	}
	stopSignals() // A second Ctrl+C uses the OS default termination behavior.
	g.Drain()
	logger.Info("shutdown started", "grace_period", c.Server.ShutdownTimeout.Value().String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), c.Server.ShutdownTimeout.Value())
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("grace period expired; canceling active requests")
		cancelRequests()
		if closeErr := srv.Close(); closeErr != nil {
			return fmt.Errorf("force close: %w", closeErr)
		}
	}
	cancelRequests()
	stopHealth()
	<-serverDone
	logger.Info("shutdown completed", "time", time.Now().UTC())
	return nil
}

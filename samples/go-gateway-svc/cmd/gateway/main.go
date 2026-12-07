package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/discover-aiops/go-gateway-svc/internal/config"
	"github.com/discover-aiops/go-gateway-svc/internal/server"
	"github.com/discover-aiops/go-gateway-svc/internal/telemetry"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := config.Load()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTracer, err := telemetry.InitTracer(ctx, cfg.ServiceName, cfg.AppEnv, cfg.OTLPEndpoint)
	if err != nil {
		logger.Error("failed to initialize OpenTelemetry tracer", "error", err)
		os.Exit(1)
	}
	defer func() {
		shCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracer(shCtx)
	}()

	app, err := server.New(cfg, server.Options{ExitFn: os.Exit})
	if err != nil {
		logger.Error("failed to construct HTTP server", "error", err)
		os.Exit(1)
	}
	defer app.Close()

	publicSrv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           app.PublicHandler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       cfg.InboundTimeout,
		WriteTimeout:      cfg.InboundTimeout + time.Second,
		IdleTimeout:       60 * time.Second,
	}

	adminSrv := &http.Server{
		Addr:              cfg.AdminAddr,
		Handler:           app.AdminHandler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("starting public HTTP server", "addr", cfg.HTTPAddr, "env", cfg.AppEnv, "chaos_enabled", !cfg.IsProd())
		if err := publicSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	go func() {
		logger.Info("starting internal admin pprof server", "addr", cfg.AdminAddr)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	case err := <-errCh:
		logger.Error("server error", "error", err)
	}

	shCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = publicSrv.Shutdown(shCtx)
	_ = adminSrv.Shutdown(shCtx)
}

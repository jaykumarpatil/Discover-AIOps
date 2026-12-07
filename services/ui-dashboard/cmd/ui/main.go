package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	uidashboard "github.com/discover-aiops/aiops/services/ui-dashboard"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/auth"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/config"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/deadman"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/server"
	"github.com/prometheus/client_golang/prometheus"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := config.LoadFromEnv()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	reg := prometheus.NewRegistry()
	scrubber := telemetry.NewScrubber(telemetry.WithRegistry(reg))

	_, shutdownTracer, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName:  "ui-dashboard",
		Environment:  cfg.Profile,
		OTLPEndpoint: cfg.OTLPEndpoint,
		Insecure:     cfg.OTLPInsecure,
		Scrubber:     scrubber,
	})
	if err != nil {
		logger.Error("failed to initialize OpenTelemetry tracer", "error", err)
		os.Exit(1)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracer(shutCtx)
	}()

	var bus events.Bus
	if strings.EqualFold(cfg.NATSURL, "memory") || strings.EqualFold(os.Getenv("AIOPS_OFFLINE_MOCK"), "true") {
		logger.Info("using in-memory JetStream mock bus for offline smoke/dev mode")
		bus = events.NewMemoryMock(events.WithMockScrubber(scrubber))
	} else {
		natsClient, err := events.NewClient(events.ClientConfig{
			URL:      cfg.NATSURL,
			Name:     "ui-dashboard",
			Scrubber: scrubber,
		})
		if err != nil {
			logger.Error("failed to connect to NATS JetStream", "nats_url", cfg.NATSURL, "error", err)
			os.Exit(1)
		}
		defer func() {
			_ = natsClient.Close()
		}()
		bus = natsClient
	}

	distFS, err := uidashboard.DistFS()
	if err != nil {
		logger.Error("failed to open embedded web/dist filesystem", "error", err)
		os.Exit(1)
	}

	var validator auth.TokenValidator
	if cfg.OperatorToken != "" {
		validator = auth.StaticTokenValidator{ExpectedToken: cfg.OperatorToken}
	} else {
		validator = auth.OrchestratorTokenValidator{
			BaseURL: cfg.OrchestratorURL,
			HTTPClient: &http.Client{
				Timeout: 5 * time.Second,
			},
		}
	}

	sessions := auth.NewSessionStore(auth.SessionStoreConfig{
		TTL:               cfg.SessionTTL,
		AllowInsecureHTTP: cfg.AllowInsecureCookie,
		Validator:         validator,
	})

	poller := deadman.NewPoller(bus, deadman.PollerConfig{
		CheckInterval:  cfg.DeadManCheckInterval,
		StaleThreshold: cfg.DeadManStaleThreshold,
		Registry:       reg,
	})
	go poller.Start(ctx)

	srv, err := server.New(server.Options{
		Config:   cfg,
		Bus:      bus,
		Poller:   poller,
		Sessions: sessions,
		DistFS:   distFS,
		Registry: reg,
	})
	if err != nil {
		logger.Error("failed to initialize ui-dashboard server", "error", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	go func() {
		logger.Info("starting ui-dashboard BFF server",
			"addr", httpServer.Addr,
			"base_domain", cfg.BaseDomain,
			"profile", cfg.Profile,
			"orchestrator_url", cfg.OrchestratorURL,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("ui-dashboard HTTP server terminated with error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down ui-dashboard BFF server")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutCtx); err != nil {
		logger.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}
}

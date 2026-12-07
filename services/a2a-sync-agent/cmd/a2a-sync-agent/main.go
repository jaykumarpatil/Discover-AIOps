// Command a2a-sync-agent runs the independently deployable AIOps A2A v2
// cross-repo contract governance & SyncTrain control-plane microservice.
//
// Zero Kubernetes API client imports or RBAC permissions are used by design.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	a2aserv "github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/a2a"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/train"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/worker"
	"github.com/prometheus/client_golang/prometheus"
)

type config struct {
	ListenAddr        string
	MetricsAddr       string
	PublicURL         string
	Version           string
	BaseDomain        string
	Environment       string
	InstanceID        string
	BearerToken       string
	OTLPEndpoint      string
	OTLPInsecure      bool
	NATSURL           string
	NATSReplicas      int
	GiteaURL          string
	GiteaToken        string
	GiteaCACertFile   string
	HeartbeatInterval time.Duration
	OfflineMock       bool
}

func loadConfig() config {
	baseDomain := envOrDefault("AIOPS_BASE_DOMAIN", "demo.test")
	listenAddr := envOrDefault("A2A_LISTEN_ADDR", ":8082")
	metricsAddr := envOrDefault("METRICS_LISTEN_ADDR", ":9090")
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "a2a-sync-agent"
	}

	hbInterval := events.HeartbeatInterval
	if raw := strings.TrimSpace(os.Getenv("HEARTBEAT_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			hbInterval = d
		}
	}

	replicas := 1
	if raw := strings.TrimSpace(os.Getenv("NATS_REPLICAS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 {
			replicas = n
		}
	}

	giteaURL := strings.TrimSpace(os.Getenv("GITEA_URL"))
	if giteaURL == "" {
		giteaURL = fmt.Sprintf("https://gitea.%s", baseDomain)
	}

	publicURL := strings.TrimSpace(os.Getenv("A2A_PUBLIC_URL"))
	if publicURL == "" {
		publicURL = "http://a2a-sync-agent.aiops.svc.cluster.local:8082"
	}

	return config{
		ListenAddr:        listenAddr,
		MetricsAddr:       metricsAddr,
		PublicURL:         publicURL,
		Version:           envOrDefault("SERVICE_VERSION", "1.0.0"),
		BaseDomain:        baseDomain,
		Environment:       envOrDefault("APP_ENV", "dev"),
		InstanceID:        envOrDefault("POD_NAME", hostname),
		BearerToken:       strings.TrimSpace(os.Getenv("AIOPS_INTERNAL_BEARER_TOKEN")),
		OTLPEndpoint:      strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),
		OTLPInsecure:      strings.EqualFold(envOrDefault("OTEL_EXPORTER_OTLP_INSECURE", "true"), "true"),
		NATSURL:           envOrDefault("NATS_URL", "nats://nats.messaging.svc.cluster.local:4222"),
		NATSReplicas:      replicas,
		GiteaURL:          giteaURL,
		GiteaToken:        strings.TrimSpace(os.Getenv("GITEA_TOKEN")),
		GiteaCACertFile:   strings.TrimSpace(os.Getenv("GITEA_CA_CERT_FILE")),
		HeartbeatInterval: hbInterval,
		OfflineMock:       strings.EqualFold(os.Getenv("AIOPS_OFFLINE_MOCK"), "true"),
	}
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	cfg := loadConfig()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if err := run(ctx, cfg, logger); err != nil {
		logger.Error("a2a-sync-agent exited with error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	reg := prometheus.NewRegistry()
	scrubber := telemetry.NewScrubber(telemetry.WithRegistry(reg))

	// 1. Initialize OpenTelemetry TracerProvider wrapped with RedactingSpanExporter (B-05).
	_, shutdownTracer, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName:    "a2a-sync-agent",
		ServiceVersion: cfg.Version,
		Environment:    cfg.Environment,
		OTLPEndpoint:   cfg.OTLPEndpoint,
		Insecure:       cfg.OTLPInsecure,
		Scrubber:       scrubber,
	})
	if err != nil {
		return fmt.Errorf("init otel tracer: %w", err)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracer(shutCtx)
	}()

	// 2. Initialize JetStream events.Bus (live NATS JetStream or offline MemoryMock).
	var bus events.Bus
	if cfg.OfflineMock {
		bus = events.NewMemoryMock(events.WithMockScrubber(scrubber))
	} else {
		client, err := events.NewClient(events.ClientConfig{
			URL:      cfg.NATSURL,
			Name:     cfg.InstanceID,
			Replicas: cfg.NATSReplicas,
			Scrubber: scrubber,
		})
		if err != nil {
			return fmt.Errorf("connect NATS JetStream: %w", err)
		}
		bus = client
	}
	defer func() { _ = bus.Close() }()

	if err := bus.EnsureTopology(ctx); err != nil {
		return fmt.Errorf("ensure JetStream topology: %w", err)
	}

	// 3. Initialize Gitea RepoPROpener client with custom-CA TLS trust.
	var giteaClient giteaadapter.RepoPROpener
	if cfg.OfflineMock {
		giteaClient = giteaadapter.NewMemoryMock()
	} else {
		client, err := giteaadapter.NewClient(giteaadapter.Config{
			BaseURL:          cfg.GiteaURL,
			Token:            cfg.GiteaToken,
			CACertFile:       cfg.GiteaCACertFile,
			SkipVersionCheck: true,
		})
		if err != nil {
			return fmt.Errorf("init Gitea client: %w", err)
		}
		giteaClient = client
	}

	// 4. Wire SyncTrain Coordinator and Google A2A v2 Server.
	coord := train.NewCoordinator(train.CoordinatorConfig{
		Gitea:      giteaClient,
		Bus:        bus,
		HolderID:   cfg.InstanceID,
		BaseDomain: cfg.BaseDomain,
	})

	a2aServer, err := a2aserv.NewServer(a2aserv.ServerConfig{
		Coordinator: coord,
		PublicURL:   cfg.PublicURL,
		Version:     cfg.Version,
		BearerToken: cfg.BearerToken,
		Registry:    reg,
	})
	if err != nil {
		return fmt.Errorf("init A2A v2 server: %w", err)
	}

	// 5. Start 10s Dead-Man's Switch heartbeat publisher (aiops_health/a2a-sync-agent).
	hb := worker.NewHeartbeatPublisher(worker.HeartbeatConfig{
		KV:         bus,
		InstanceID: cfg.InstanceID,
		Version:    cfg.Version,
		Interval:   cfg.HeartbeatInterval,
		OnError: func(hbErr error) {
			logger.Warn("heartbeat publish failed", "error", hbErr)
		},
	})
	go func() {
		if hbErr := hb.Run(ctx); hbErr != nil && !errors.Is(hbErr, context.Canceled) {
			logger.Warn("heartbeat loop exited", "error", hbErr)
		}
	}()

	// 6. Start durable JetStream pull consumer for PR/contract events.
	consumer := worker.NewEventConsumer(worker.ConsumerConfig{
		Bus:         bus,
		Coordinator: coord,
		OnProcessed: func(ev worker.ContractPREvent, res *train.CheckBreakingResult, procErr error) {
			if procErr != nil {
				logger.Warn("processed contract event with error",
					"service", ev.Service, "pr", ev.PRNumber, "error", procErr)
				return
			}
			breaking := res != nil && res.HasBreaking
			logger.Info("processed contract event",
				"service", ev.Service, "pr", ev.PRNumber, "breaking", breaking)
		},
	})
	sub, err := consumer.Start(ctx)
	if err != nil {
		return fmt.Errorf("start durable pull consumer: %w", err)
	}
	defer func() { _ = sub.Drain() }()

	// 7. Start A2A HTTP server (:8082) and dedicated Prometheus metrics server (:9090).
	mainHTTP := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           a2aServer.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	metricsHTTP := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           a2aServer.MetricsHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		logger.Info("starting a2a-sync-agent A2A v2 server",
			"addr", cfg.ListenAddr, "public_url", cfg.PublicURL, "base_domain", cfg.BaseDomain)
		if serveErr := mainHTTP.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("a2a server: %w", serveErr)
		}
	}()
	go func() {
		logger.Info("starting a2a-sync-agent metrics server", "addr", cfg.MetricsAddr)
		if serveErr := metricsHTTP.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("metrics server: %w", serveErr)
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down a2a-sync-agent gracefully")
		a2aServer.SetReady(false)
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = mainHTTP.Shutdown(shutCtx)
		_ = metricsHTTP.Shutdown(shutCtx)
		return nil
	case serveErr := <-errCh:
		return serveErr
	}
}

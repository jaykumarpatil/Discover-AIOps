// Command incident-engine runs the strictly read-only, horizontally scalable
// AIOps Incident Engine control-plane microservice (:8083 A2A v2 HTTP, :9090
// Prometheus metrics, OTel RedactingSpanExporter, JetStream durable pull
// consumers on AIOPS_LOGS & AIOPS_EVENTS, 10s heartbeat to aiops_health/incident-engine).
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	a2aserv "github.com/discover-aiops/aiops/services/incident-engine/internal/a2a"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/finops"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/memory"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/rca"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/slo"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/watcher"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	gatewayclient "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned"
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
	JaegerURL         string
	VictoriaMetrics   string
	RunbooksDir       string
	LMStudioBaseURL   string
	LMStudioModel     string
	GeminiAPIKey      string
	GeminiModel       string
	DailyGeminiUSDCap float64
	HeartbeatInterval time.Duration
	OfflineMock       bool
}

func loadConfig() config {
	baseDomain := envOrDefault("AIOPS_BASE_DOMAIN", "demo.test")
	hostname, _ := os.Hostname()
	if hostname == "" {
		hostname = "incident-engine"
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

	dailyCap := 10.0
	if raw := strings.TrimSpace(os.Getenv("AIOPS_DAILY_GEMINI_USD_CAP")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v > 0 {
			dailyCap = v
		}
	}

	giteaURL := strings.TrimSpace(os.Getenv("GITEA_URL"))
	if giteaURL == "" {
		giteaURL = fmt.Sprintf("https://gitea.%s", baseDomain)
	}

	runbooksDir := strings.TrimSpace(os.Getenv("RUNBOOKS_DIR"))
	if runbooksDir == "" {
		for _, candidate := range []string{"/app/runbooks", "runbooks", filepath.Join("..", "..", "runbooks")} {
			if st, err := os.Stat(candidate); err == nil && st.IsDir() {
				runbooksDir = candidate
				break
			}
		}
	}

	return config{
		ListenAddr:        envOrDefault("A2A_LISTEN_ADDR", ":8083"),
		MetricsAddr:       envOrDefault("METRICS_LISTEN_ADDR", ":9090"),
		PublicURL:         envOrDefault("A2A_PUBLIC_URL", "http://incident-engine.aiops.svc.cluster.local:8083"),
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
		JaegerURL:         envOrDefault("JAEGER_URL", "http://jaeger-query.observability.svc.cluster.local:16686"),
		VictoriaMetrics:   envOrDefault("VICTORIAMETRICS_URL", "http://victoriametrics.observability.svc.cluster.local:8428"),
		RunbooksDir:       runbooksDir,
		LMStudioBaseURL:   envOrDefault("LMSTUDIO_BASE_URL", rca.DefaultLMStudioBaseURL),
		LMStudioModel:     envOrDefault("LMSTUDIO_MODEL", rca.DefaultLMStudioModel),
		GeminiAPIKey:      strings.TrimSpace(os.Getenv("GEMINI_API_KEY")),
		GeminiModel:       strings.TrimSpace(os.Getenv("GEMINI_MODEL")),
		DailyGeminiUSDCap: dailyCap,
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
		logger.Error("incident-engine exited with error", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, logger *slog.Logger) error {
	reg := prometheus.NewRegistry()
	scrubber := telemetry.NewScrubber(telemetry.WithRegistry(reg))

	// 1. Initialize OpenTelemetry TracerProvider wrapped with RedactingSpanExporter (B-05).
	_, shutdownTracer, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName:    "incident-engine",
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

	// 3. Initialize STRICTLY READ-ONLY Kubernetes ClusterReader (zero write/secret permissions).
	var clusterReader k8sdeployer.ClusterReader
	if !cfg.OfflineMock {
		if restCfg, rcErr := rest.InClusterConfig(); rcErr == nil {
			if kubeClient, kErr := kubernetes.NewForConfig(restCfg); kErr == nil {
				gwClient, _ := gatewayclient.NewForConfig(restCfg)
				clusterReader = k8sdeployer.NewReadOnlyClient(
					kubeClient,
					gwClient,
					k8sdeployer.WithScrubber(scrubber),
					k8sdeployer.WithBaseDomain(cfg.BaseDomain),
				)
			}
		} else {
			logger.Info("running without in-cluster K8s config; ClusterReader disabled", "reason", rcErr)
		}
	}

	// 4. Initialize STRICTLY READ-ONLY Gitea RepoReader with custom-CA TLS trust.
	var repoReader giteaadapter.RepoReader
	if cfg.OfflineMock {
		repoReader = giteaadapter.WrapReadOnly(giteaadapter.NewMemoryMock())
	} else if cfg.GiteaToken != "" {
		ro, roErr := giteaadapter.NewReadOnlyClient(giteaadapter.Config{
			BaseURL:          cfg.GiteaURL,
			Token:            cfg.GiteaToken,
			CACertFile:       cfg.GiteaCACertFile,
			SkipVersionCheck: true,
		})
		if roErr != nil {
			logger.Warn("failed to initialize Gitea RepoReader; continuing without Gitea metadata", "error", roErr)
		} else {
			repoReader = ro
		}
	}

	// 5. Seed pure-Go Hybrid BM25 + Vector RRF memory store from runbooks/*.md.
	memStore := memory.NewStore()
	if cfg.RunbooksDir != "" {
		seeded, seedErr := memStore.SeedRunbooksDir(ctx, cfg.RunbooksDir)
		if seedErr != nil {
			logger.Warn("failed to seed runbooks directory", "dir", cfg.RunbooksDir, "error", seedErr)
		} else {
			logger.Info("seeded Hybrid RAG runbooks", "dir", cfg.RunbooksDir, "count", seeded)
		}
	}

	// 6. Wire Jaeger, VictoriaMetrics, Polyglot Profiler, FinOps Advisor, and LLM router.
	jaegerClient := telemetry.NewJaegerClient(cfg.JaegerURL, nil)
	promClient := telemetry.NewPromClient(cfg.VictoriaMetrics, nil)
	profiler := telemetry.NewPolyglotProfiler(nil, scrubber)
	sloEval := slo.NewEvaluator(telemetry.NewSLOEvaluator(promClient, nil), bus)
	finopsAdvisor := finops.NewAdvisor(promClient)

	correlator := topology.NewCorrelator(topology.CorrelatorConfig{
		Jaeger:     jaegerClient,
		RepoReader: repoReader,
	})

	var analyzerModel rca.AnalyzerModel = rca.NewDeterministicReplayModel(scrubber)
	if !cfg.OfflineMock {
		llmModel, llmErr := rca.NewEnvironmentLLM(ctx, rca.LLMRouterConfig{
			Env:               cfg.Environment,
			LMStudioBaseURL:   cfg.LMStudioBaseURL,
			LMStudioModel:     cfg.LMStudioModel,
			GeminiAPIKey:      cfg.GeminiAPIKey,
			GeminiModel:       cfg.GeminiModel,
			DailyGeminiUSDCap: cfg.DailyGeminiUSDCap,
			Scrubber:          scrubber,
		})
		if llmErr != nil {
			if cfg.Environment == "stage" || cfg.Environment == "prod" {
				// Hard fail-closed for missing GEMINI_API_KEY in stage/prod (01 §3.5).
				return fmt.Errorf("fail-closed LLM init: %w", llmErr)
			}
			logger.Warn("dev LLM init failed; falling back to deterministic offline replay model", "error", llmErr)
		} else {
			analyzerModel = llmModel
		}
	}

	rcaEngine := rca.NewEngine(rca.EngineConfig{
		ClusterReader: clusterReader,
		RepoReader:    repoReader,
		Profiler:      profiler,
		Correlator:    correlator,
		Memory:        memStore,
		Bus:           bus,
		Scrubber:      scrubber,
		Model:         analyzerModel,
	})

	// 7. Wire Google A2A v2 Server (:8083) and Prometheus metrics (:9090).
	a2aServer, err := a2aserv.NewServer(a2aserv.ServerConfig{
		Engine:      rcaEngine,
		Correlator:  correlator,
		FinOps:      finopsAdvisor,
		PublicURL:   cfg.PublicURL,
		Version:     cfg.Version,
		BearerToken: cfg.BearerToken,
		Registry:    reg,
	})
	if err != nil {
		return fmt.Errorf("init A2A v2 server: %w", err)
	}

	// 8. Start 10s Dead-Man's Switch heartbeat publisher (aiops_health/incident-engine).
	hb := watcher.NewHeartbeatPublisher(watcher.HeartbeatConfig{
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

	// 9. Start JetStream durable pull consumers on AIOPS_LOGS & AIOPS_EVENTS.
	alertWatcher, err := watcher.NewWatcher(watcher.Config{
		Bus:      bus,
		SLOEval:  sloEval,
		Registry: reg,
		OnAlert: func(alertCtx context.Context, alert topology.AlertSignal) error {
			inc, diagErr := rcaEngine.DiagnoseIncident(alertCtx, rca.DiagnoseRequest{
				Env:    alert.Env,
				Owner:  alert.Owner,
				Repo:   alert.Repo,
				Alerts: []topology.AlertSignal{alert},
			})
			if diagErr != nil {
				logger.Warn("diagnose incident failed", "service", alert.Service, "error", diagErr)
				return diagErr
			}
			if inc != nil {
				logger.Info("diagnosed root incident",
					"incident_id", inc.ID,
					"env", inc.Env,
					"root_service", inc.RootService,
					"fault_category", inc.FaultCategory,
					"victims", inc.VictimServices,
				)
			}
			return nil
		},
	})
	if err != nil {
		return fmt.Errorf("init watcher: %w", err)
	}
	if err := alertWatcher.Start(ctx); err != nil {
		return fmt.Errorf("start JetStream pull watchers: %w", err)
	}
	defer func() { _ = alertWatcher.Stop() }()

	// 10. Start A2A HTTP server (:8083) and dedicated metrics server (:9090).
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
		logger.Info("starting incident-engine A2A v2 HTTP server", "addr", cfg.ListenAddr, "public_url", cfg.PublicURL)
		if serveErr := mainHTTP.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("main HTTP server: %w", serveErr)
		}
	}()
	go func() {
		logger.Info("starting incident-engine Prometheus metrics server", "addr", cfg.MetricsAddr)
		if serveErr := metricsHTTP.ListenAndServe(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("metrics HTTP server: %w", serveErr)
		}
	}()

	select {
	case <-ctx.Done():
		logger.Info("shutting down incident-engine gracefully")
	case serveErr := <-errCh:
		return serveErr
	}

	a2aServer.SetReady(false)
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = mainHTTP.Shutdown(shutCtx)
	_ = metricsHTTP.Shutdown(shutCtx)
	return nil
}

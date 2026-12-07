// Command orchestrator runs the production adk-orchestrator control-plane microservice:
//   - :8080 HTTP API (/api/v1/*), A2A v2 Coordinator (/.well-known/agent-card.json,
//     /.well-known/agent.json, /a2a), Gitea HMAC Webhook (/webhooks/gitea), Read-Only SRE /mcp
//   - :9090 Prometheus /metrics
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

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/config"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/llm"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/notify"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/rollout"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/server"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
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
		ServiceName:  "adk-orchestrator",
		Environment:  cfg.Profile,
		OTLPEndpoint: cfg.OTLPEndpoint,
		Insecure:     cfg.OTLPInsecure,
		Scrubber:     scrubber,
	})
	if err != nil {
		logger.Error("init OTel tracer failed", "error", err)
		os.Exit(1)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracer(shutCtx)
	}()

	// 1. Open Dual-Driver Store (sqlite WAL+FTS5 or postgres+pgvector).
	st, err := store.Open(ctx, store.OpenConfig{
		Driver:      cfg.StoreDriver,
		SQLitePath:  cfg.SQLitePath,
		PostgresDSN: cfg.PostgresDSN,
	})
	if err != nil {
		logger.Error("open store failed", "driver", cfg.StoreDriver, "error", err)
		os.Exit(1)
	}
	defer func() { _ = st.Close() }()

	// 2. Connect NATS JetStream (falls back to MemoryMock only if NATS_URL == "memory").
	var bus events.Bus
	if cfg.NATSURL == "memory" {
		bus = events.NewMemoryMock(events.WithMockScrubber(scrubber))
	} else {
		natsClient, err := events.NewClient(events.ClientConfig{
			URL:      cfg.NATSURL,
			Name:     "adk-orchestrator-" + cfg.PodName,
			Replicas: cfg.NATSReplicas,
			Scrubber: scrubber,
		})
		if err != nil {
			logger.Error("connect NATS JetStream failed", "url", cfg.NATSURL, "error", err)
			os.Exit(1)
		}
		if err := natsClient.EnsureTopology(ctx); err != nil {
			logger.Warn("ensure JetStream topology returned warning", "error", err)
		}
		defer func() { _ = natsClient.Close() }()
		bus = natsClient
	}

	// 3. Connect Kubernetes ClusterMutator (in-cluster or KUBECONFIG).
	var mutator k8sdeployer.ClusterMutator
	if restCfg, err := loadKubeConfig(); err == nil {
		if k8sClient, cerr := k8sdeployer.NewClientFromRESTConfig(restCfg,
			k8sdeployer.WithBaseDomain(cfg.BaseDomain),
			k8sdeployer.WithScrubber(scrubber),
		); cerr == nil {
			mutator = k8sClient
		}
	}

	// 4. Connect Gitea RepoPROpener trusting aiops-root-ca-pub.
	var giteaClient giteaadapter.RepoPROpener
	if cfg.GiteaToken != "" {
		if gc, gerr := giteaadapter.NewClient(giteaadapter.Config{
			BaseURL:    cfg.GiteaURL,
			Token:      cfg.GiteaToken,
			CACertFile: cfg.CACertPath,
		}); gerr == nil {
			giteaClient = gc
		} else {
			logger.Warn("gitea client initialization warning", "error", gerr)
		}
	}

	// 5. Initialize Cosign Public-Key Verifier (IgnoreTlog=true, custom CA, public key ONLY).
	var imgVerifier *guardrails.ImageVerifier
	if cfg.CosignPubKeyPath != "" {
		if v, verr := guardrails.NewImageVerifier(guardrails.ImageVerificationOptions{
			PublicKeyPath: cfg.CosignPubKeyPath,
			CACertPath:    cfg.CACertPath,
			IgnoreTlog:    true,
		}); verr == nil {
			imgVerifier = v
		} else {
			logger.Warn("cosign public key not mounted yet; verifier deferred", "path", cfg.CosignPubKeyPath, "error", verr)
		}
	}
	policyEngine := guardrails.NewInProcessPolicyEngine(imgVerifier)

	// 6. Initialize Generic Signed Webhook Notifier & Dual-Provider LLM Router.
	notifier := notify.NewWebhookNotifier(cfg.WebhookAlertURL, cfg.WebhookAlertSecret, nil)
	llmRouter := llm.NewRouter(llm.RouterConfig{
		LMStudioBaseURL:   cfg.LMStudioBaseURL,
		LMStudioModel:     cfg.LMStudioModel,
		GeminiAPIKey:      cfg.GeminiAPIKey,
		GeminiStageModel:  cfg.GeminiStageModel,
		GeminiProdModel:   cfg.GeminiProdModel,
		DailyGeminiUSDCap: cfg.DailyGeminiUSDCap,
		Scrubber:          scrubber,
		Store:             st,
		OnBudgetBreach: func(bctx context.Context, provider string, spentUSD, capUSD float64) {
			_ = notifier.Send(bctx, notify.AlertEvent{
				EventType: "budget_cap_reached",
				Severity:  "critical",
				Title:     "Daily Gemini USD cap reached",
				Message:   "Escalating new incidents directly to human SREs.",
				Details:   map[string]any{"provider": provider, "spent_usd": spentUSD, "cap_usd": capUSD},
			})
		},
	})

	canaryRunner := rollout.NewCheckpointedCanaryRunner(cfg.PodName, st, bus, mutator)

	srv, err := server.New(server.Options{
		Config:    cfg,
		Store:     st,
		Bus:       bus,
		Gitea:     giteaClient,
		Mutator:   mutator,
		Policy:    policyEngine,
		LLMRouter: llmRouter,
		Rollouts:  canaryRunner,
		Notifier:  notifier,
		Scrubber:  scrubber,
		Registry:  reg,
	})
	if err != nil {
		logger.Error("init orchestrator server failed", "error", err)
		os.Exit(1)
	}

	// Start 10s heartbeat loop (aiops_health/adk-orchestrator + 4 infra keys) and resume any active rollouts.
	go srv.StartHeartbeat(ctx)
	go func() {
		if resumed, rerr := canaryRunner.ResumeAllActive(ctx); rerr == nil && resumed > 0 {
			logger.Info("resumed checkpointed canary rollouts after startup", "count", resumed)
		}
	}()

	apiServer := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	metricsServer := &http.Server{
		Addr:              cfg.MetricsAddr,
		Handler:           srv.MetricsHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("starting adk-orchestrator metrics server", "addr", cfg.MetricsAddr)
		if err := metricsServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics server error", "error", err)
		}
	}()

	go func() {
		logger.Info("starting adk-orchestrator control-plane server",
			"addr", cfg.ListenAddr, "domain", cfg.BaseDomain, "profile", cfg.Profile, "store", st.Driver())
		if err := apiServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("api server error", "error", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down adk-orchestrator")
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = apiServer.Shutdown(shutCtx)
	_ = metricsServer.Shutdown(shutCtx)
}

func loadKubeConfig() (*rest.Config, error) {
	if kc := os.Getenv("KUBECONFIG"); kc != "" {
		return clientcmd.BuildConfigFromFlags("", kc)
	}
	return rest.InClusterConfig()
}

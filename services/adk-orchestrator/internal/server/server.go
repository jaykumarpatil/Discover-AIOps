package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/a2a"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/agents"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/auth"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/config"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/llm"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/notify"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/reports"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/rollout"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// Options wires all dependencies into the adk-orchestrator HTTP/A2A/MCP Server.
type Options struct {
	Config        config.Config
	Store         store.FullStore
	Bus           events.Bus
	Gitea         giteaadapter.RepoPROpener
	Mutator       k8sdeployer.ClusterMutator
	Auth          auth.AuthProvider
	Vault         auth.VaultProvider
	Policy        guardrails.PolicyEngine
	RollbackGuard *guardrails.RollbackGuard
	LLMRouter     *llm.Router
	Rollouts      *rollout.CheckpointedCanaryRunner
	Notifier      *notify.WebhookNotifier
	Profiler      telemetry.Profiler
	Scrubber      *telemetry.Scrubber
	Registry      *prometheus.Registry
	PeerA2A       *a2a.PeerClientFactory
	TLSExpiryDays float64
	Clock         func() time.Time
}

// Server serves all canonical /api/v1/* endpoints, A2A v2 coordinator routes,
// Gitea HMAC webhooks, Read-Only SRE /mcp, and /livez /readyz /metrics.
type Server struct {
	cfg           config.Config
	store         store.FullStore
	bus           events.Bus
	gitea         giteaadapter.RepoPROpener
	mutator       k8sdeployer.ClusterMutator
	auth          auth.AuthProvider
	vault         auth.VaultProvider
	policy        guardrails.PolicyEngine
	rollbackGuard *guardrails.RollbackGuard
	llmRouter     *llm.Router
	rollouts      *rollout.CheckpointedCanaryRunner
	promptRouter  *agents.PromptRouter
	evalRunner    *agents.EvalRunner
	reports       *reports.Generator
	notifier      *notify.WebhookNotifier
	profiler      telemetry.Profiler
	scrubber      *telemetry.Scrubber
	a2aCoord      *a2a.Coordinator
	peerA2A       *a2a.PeerClientFactory
	metricsHTTP   http.Handler
	handler       http.Handler
	tlsExpiryDays float64
	clock         func() time.Time
}

// New builds and routes the adk-orchestrator Server.
func New(opts Options) (*Server, error) {
	if opts.Config.BaseDomain == "" {
		opts.Config.BaseDomain = config.DefaultBaseDomain
	}
	if opts.Config.ApprovalTTL <= 0 {
		opts.Config.ApprovalTTL = guardrails.MaxHITLApprovalTTL
	}
	if opts.Clock == nil {
		opts.Clock = func() time.Time { return time.Now().UTC() }
	}
	if opts.Scrubber == nil {
		opts.Scrubber = telemetry.NewScrubber()
	}
	if opts.Auth == nil {
		opts.Auth = &auth.StaticBearerAuthProvider{
			OperatorToken:       opts.Config.OperatorToken,
			InternalBearerToken: opts.Config.InternalBearerToken,
		}
	}
	if opts.Vault == nil && opts.Mutator != nil {
		opts.Vault = &auth.K8sVaultProvider{Mutator: opts.Mutator}
	}
	if opts.Policy == nil {
		opts.Policy = guardrails.NewInProcessPolicyEngine(nil)
	}
	if opts.RollbackGuard == nil {
		opts.RollbackGuard = guardrails.NewRollbackGuard(opts.Config.RollbackCooldown, opts.Clock)
	}
	if opts.Rollouts == nil {
		opts.Rollouts = rollout.NewCheckpointedCanaryRunner(opts.Config.PodName, opts.Store, opts.Bus, opts.Mutator)
		opts.Rollouts.Clock = opts.Clock
	}
	if opts.Notifier == nil {
		opts.Notifier = notify.NewWebhookNotifier(opts.Config.WebhookAlertURL, opts.Config.WebhookAlertSecret, nil)
	}
	if opts.PeerA2A == nil {
		opts.PeerA2A = a2a.NewPeerClientFactory(a2a.PeerClientConfig{
			BearerToken: opts.Config.InternalBearerToken,
		})
	}
	reg := opts.Registry
	if reg == nil {
		reg = prometheus.NewRegistry()
	}

	s := &Server{
		cfg:           opts.Config,
		store:         opts.Store,
		bus:           opts.Bus,
		gitea:         opts.Gitea,
		mutator:       opts.Mutator,
		auth:          opts.Auth,
		vault:         opts.Vault,
		policy:        opts.Policy,
		rollbackGuard: opts.RollbackGuard,
		llmRouter:     opts.LLMRouter,
		rollouts:      opts.Rollouts,
		notifier:      opts.Notifier,
		profiler:      opts.Profiler,
		scrubber:      opts.Scrubber,
		peerA2A:       opts.PeerA2A,
		metricsHTTP:   promhttp.HandlerFor(reg, promhttp.HandlerOpts{}),
		tlsExpiryDays: opts.TLSExpiryDays,
		clock:         opts.Clock,
	}
	s.reports = reports.NewGenerator(opts.Store, opts.Bus, opts.Config.DailyGeminiUSDCap, opts.Config.BaseDomain)
	s.reports.Clock = opts.Clock
	s.promptRouter = &agents.PromptRouter{
		LLMRouter: opts.LLMRouter,
		Gitea:     opts.Gitea,
		Mutator:   opts.Mutator,
		Store:     opts.Store,
		Bus:       opts.Bus,
		Clock:     opts.Clock,
	}
	s.evalRunner = &agents.EvalRunner{
		Store:             opts.Store,
		DailyGeminiUSDCap: opts.Config.DailyGeminiUSDCap,
		Clock:             opts.Clock,
	}

	coord, err := a2a.NewCoordinator(a2a.CoordinatorConfig{
		PublicURL: opts.Config.PublicURL,
		Version:   "1.0.0",
		Handler:   s.handleA2ASkill,
	})
	if err != nil {
		return nil, err
	}
	s.a2aCoord = coord

	mux := http.NewServeMux()
	// Health, metrics, and A2A discovery + JSON-RPC (both /.well-known/agent-card.json and /.well-known/agent.json).
	mux.HandleFunc("GET /livez", s.handleLivez)
	mux.HandleFunc("GET /readyz", s.handleReadyz)
	mux.Handle("GET /metrics", s.metricsHTTP)
	s.a2aCoord.RegisterRoutes(mux, s.a2aAuthMiddleware)

	// Webhooks & Read-Only SRE MCP
	mux.HandleFunc("POST /webhooks/gitea", s.handleGiteaWebhook)
	mux.HandleFunc("POST /mcp", s.handleMCP)

	// Chaos Layer 1 — MUST check env == "prod" BEFORE parsing body or running handler logic!
	mux.HandleFunc("POST /api/v1/chaos/{env}/{owner}/{repo}", s.handleChaos)

	// Topology & Discovery
	mux.HandleFunc("GET /api/v1/topology", s.handleTopology)
	mux.HandleFunc("GET /api/v1/repos/discover", s.handleDiscoverRepos)
	mux.HandleFunc("POST /api/v1/repos/discover", s.handleDiscoverRepos)

	// Repo Lifecycle (supporting both canonical 01/02 paths and prompt aliases)
	mux.HandleFunc("GET /api/v1/repos", s.handleListRepos)
	mux.HandleFunc("POST /api/v1/repos/create", s.handleCreateBlankRepo)
	mux.HandleFunc("POST /api/v1/repos/blank", s.handleCreateBlankRepo)
	mux.HandleFunc("POST /api/v1/repos", s.handleOnboardRepo)
	mux.HandleFunc("POST /api/v1/repos/onboard", s.handleOnboardRepo)
	mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}", s.handleDeleteRepo)

	// Pipeline, PRs, Commits, Promotions, Rollbacks, Scale, Drift, Canaries, FinOps, Profiler
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pipeline", s.handlePipeline)
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/pulls/{num}/diff", s.handlePullDiff)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{num}/merge", s.handlePullMerge)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{num}/review", s.handlePullReview)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/pulls/{num}/close", s.handlePullClose)
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/commits/{sha}/preflight", s.handleCommitPreflight)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/preflight", s.handleCommitPreflight)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/promote", s.handlePromote)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/rollback", s.handleRollback)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/revert", s.handleCommitRevert)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/cherry-pick", s.handleCommitCherryPick)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/commits/{sha}/tag", s.handleCommitTag)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/promote", s.handlePromote)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/rollback", s.handleRollback)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/scale", s.handleScale)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/canaries/{id}/abort", s.handleCanaryAbort)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/drift/reconcile", s.handleDriftReconcile)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/finops/rightsize-pr", s.handleFinOpsRightsizePR)
	mux.HandleFunc("POST /api/v1/repos/{owner}/{repo}/envs/{env}/profiler/snapshot", s.handleProfilerSnapshot)

	// Write-Only Secrets, Config & Crash Logs (previous=true)
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/envs/{env}/secrets", s.handleListSecrets)
	mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/envs/{env}/secrets", s.handleUpsertSecrets)
	mux.HandleFunc("DELETE /api/v1/repos/{owner}/{repo}/envs/{env}/secrets/{key}", s.handleDeleteSecret)
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/envs/{env}/config", s.handleGetConfig)
	mux.HandleFunc("PUT /api/v1/repos/{owner}/{repo}/envs/{env}/config", s.handleUpsertConfig)
	mux.HandleFunc("GET /api/v1/repos/{owner}/{repo}/logs/tail", s.handleLogsTail)

	// HITL Approvals
	mux.HandleFunc("GET /api/v1/approvals", s.handleListApprovals)
	mux.HandleFunc("POST /api/v1/approvals/{id}/approve", s.handleApproveHITL)
	mux.HandleFunc("POST /api/v1/approvals/{id}/reject", s.handleRejectHITL)

	// Sync Trains
	mux.HandleFunc("GET /api/v1/sync-trains", s.handleListSyncTrains)
	mux.HandleFunc("GET /api/v1/sync-trains/{train_id}", s.handleGetSyncTrain)
	mux.HandleFunc("POST /api/v1/sync-trains/{train_id}/{action}", s.handleSyncTrainAction)

	// Incidents, Prompts, Reports & Evals
	mux.HandleFunc("GET /api/v1/incidents", s.handleListIncidents)
	mux.HandleFunc("GET /api/v1/incidents/{id}", s.handleGetIncident)
	mux.HandleFunc("POST /api/v1/incidents/{id}/feedback", s.handleIncidentFeedback)
	mux.HandleFunc("POST /api/v1/prompts", s.handlePrompts)
	mux.HandleFunc("GET /api/v1/reports/postmortems", s.handlePostmortemsArchive)
	mux.HandleFunc("GET /api/v1/reports/postmortem/{id}", s.handlePostmortemDetail)
	mux.HandleFunc("GET /api/v1/reports/{kind}", s.handleReport)
	mux.HandleFunc("GET /api/v1/evals", s.handleListEvals)
	mux.HandleFunc("POST /api/v1/evals/run", s.handleRunEvals)

	s.handler = s.traceMiddleware(mux)
	return s, nil
}

// ServeHTTP delegates to the wrapped HTTP router.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.handler.ServeHTTP(w, r)
}

// MetricsHandler returns the Prometheus /metrics handler for :9090.
func (s *Server) MetricsHandler() http.Handler {
	return s.metricsHTTP
}

func (s *Server) traceMiddleware(next http.Handler) http.Handler {
	tracer := otel.Tracer("github.com/discover-aiops/aiops/services/adk-orchestrator/internal/server")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := tracer.Start(ctx, r.Method+" "+r.URL.Path)
		defer span.End()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) (*auth.Principal, bool) {
	p, err := s.auth.Authenticate(r.Context(), r)
	if err != nil {
		writeError(w, r, http.StatusUnauthorized, ErrCodeUnauthorized, err.Error(), nil, false)
		return nil, false
	}
	return p, true
}

func (s *Server) a2aAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.InternalBearerToken == "" && s.cfg.OperatorToken == "" {
			next.ServeHTTP(w, r)
			return
		}
		if _, ok := s.requireAuth(w, r); !ok {
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleA2ASkill(ctx context.Context, skill string, payload json.RawMessage) (any, error) {
	switch skill {
	case "orchestrate_release":
		return map[string]any{"skill": skill, "status": "accepted"}, nil
	case "handle_prompt_intent":
		var req agents.PromptRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return nil, err
		}
		return s.promptRouter.Execute(ctx, req)
	case "coordinate_incident_remediation":
		var inc store.Incident
		if err := json.Unmarshal(payload, &inc); err == nil && inc.ID != "" && s.store != nil {
			_ = s.store.UpsertIncident(ctx, inc)
		}
		return map[string]any{"skill": skill, "recorded": true}, nil
	default:
		return map[string]any{"skill": skill, "status": "unknown_skill"}, nil
	}
}

func (s *Server) handleLivez(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "alive", "service": "adk-orchestrator"})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "service": "adk-orchestrator", "profile": s.cfg.Profile})
}

// handleChaos enforces Layer 1 of the 3-Layer prod Chaos Exclusion:
// IMMEDIATELY returns 403 CHAOS_FORBIDDEN_IN_PROD when env == "prod" BEFORE parsing body or running handler logic!
func (s *Server) handleChaos(w http.ResponseWriter, r *http.Request) {
	env := strings.ToLower(strings.TrimSpace(r.PathValue("env")))
	if env == "prod" {
		writeError(w, r, http.StatusForbidden, ErrCodeChaosForbiddenInProd,
			"Chaos fault injection is strictly prohibited in prod",
			map[string]any{"env": "prod"}, false)
		return
	}
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if env != "dev" && env != "stage" {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "chaos env must be dev or stage", nil, false)
		return
	}

	var body struct {
		Scenario     string `json:"scenario"`
		DurationSec  int    `json:"duration_sec"`
		RegisterEval bool   `json:"register_eval"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "invalid chaos JSON body: "+err.Error(), nil, false)
		return
	}
	scenario := normalizeChaosScenario(body.Scenario)
	if scenario == "" {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest,
			"unsupported chaos scenario; allowed: http_500, jvm_oom, goroutine_leak, crash_loop, gitops_drift", nil, false)
		return
	}

	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	chaosID := "CH-" + randomHexID(4)
	incID := "INC-" + randomHexID(4)

	if s.store != nil {
		_ = s.store.UpsertIncident(r.Context(), store.Incident{
			ID:            incID,
			Env:           env,
			Owner:         owner,
			Repo:          repo,
			Severity:      "critical",
			Status:        "open",
			RootService:   repo,
			Summary:       fmt.Sprintf("Controlled chaos fault %s injected in %s/%s (%s)", scenario, owner, repo, env),
			ChaosScenario: scenario,
			CreatedAt:     s.clock(),
		})
		_ = s.store.AppendAuditLog(r.Context(), store.AuditEntry{
			Actor:   p.OperatorID,
			Action:  "chaos_inject",
			Env:     env,
			Owner:   owner,
			Repo:    repo,
			Outcome: "accepted:" + scenario,
			TraceID: traceIDFromContext(r.Context()),
		})
	}
	if s.bus != nil {
		_, _ = s.bus.PublishJSON(r.Context(), events.IncidentSubject(env, owner, repo, "chaos_"+scenario), map[string]any{
			"chaos_id":    chaosID,
			"incident_id": incID,
			"env":         env,
			"owner":       owner,
			"repo":        repo,
			"scenario":    scenario,
		}, nil)
	}

	var evalRunID string
	if body.RegisterEval {
		runs, err := s.evalRunner.RunPairedBenchmark(r.Context(), agents.EvalRunRequest{
			Scenarios: []string{scenario},
			Providers: []string{"lm_studio_qwen4"},
		})
		if err == nil && len(runs) > 0 {
			evalRunID = runs[0].RunID
		}
	}

	writeJSON(w, http.StatusAccepted, map[string]any{
		"chaos_id":    chaosID,
		"incident_id": incID,
		"eval_run_id": evalRunID,
		"env":         env,
		"scenario":    scenario,
	})
}

func normalizeChaosScenario(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "http_500", "http_500_burst", "500":
		return "http_500"
	case "jvm_oom", "oom":
		return "jvm_oom"
	case "goroutine_leak", "pprof_leak", "latency":
		return "goroutine_leak"
	case "crash_loop", "crashloop", "crash":
		return "crash_loop"
	case "gitops_drift", "drift":
		return "gitops_drift"
	default:
		return ""
	}
}

func (s *Server) handleListRepos(w http.ResponseWriter, r *http.Request) {
	// If Authorization header is present (e.g. ui-dashboard BFF session verification), validate it!
	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		if _, ok := s.requireAuth(w, r); !ok {
			return
		}
	}
	var repos []store.ManagedRepo
	if s.store != nil {
		var err error
		repos, err = s.store.ListRepos(r.Context())
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	if repos == nil {
		repos = []store.ManagedRepo{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": repos})
}

func (s *Server) handleDiscoverRepos(w http.ResponseWriter, r *http.Request) {
	if s.gitea == nil {
		writeJSON(w, http.StatusOK, map[string]any{"repos": []any{}})
		return
	}
	list, err := s.gitea.DiscoverRepos(r.Context())
	if err != nil {
		writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	items := make([]map[string]any, 0, len(list))
	for _, repo := range list {
		_, hasAIOpsErr := s.gitea.GetFileContents(r.Context(), repo.Owner, repo.Name, repo.DefaultBranch, ".aiops.yaml")
		_, hasOpenAPIErr := s.gitea.GetFileContents(r.Context(), repo.Owner, repo.Name, repo.DefaultBranch, "openapi.yaml")
		_, hasCIErr := s.gitea.GetFileContents(r.Context(), repo.Owner, repo.Name, repo.DefaultBranch, ".gitea/workflows/ci.yaml")
		items = append(items, map[string]any{
			"owner":           repo.Owner,
			"repo":            repo.Name,
			"has_aiops_yaml":  hasAIOpsErr == nil,
			"has_openapi":     hasOpenAPIErr == nil,
			"has_ci_workflow": hasCIErr == nil,
			"detected_envs":   []string{"dev", "stage", "prod"},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"repos": items})
}

func (s *Server) handleCreateBlankRepo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var body struct {
		Owner       string `json:"owner"`
		Repo        string `json:"repo"`
		Description string `json:"description"`
		InitMode    string `json:"init_mode"`
		StarterPack string `json:"starter_pack"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if strings.TrimSpace(body.Owner) == "" {
		body.Owner = "admin"
	}
	if strings.TrimSpace(body.Repo) == "" {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "repo name is required", nil, false)
		return
	}
	mode := giteaadapter.BlankRepoMinimal
	if strings.EqualFold(body.InitMode, string(giteaadapter.BlankRepoEmpty)) {
		mode = giteaadapter.BlankRepoEmpty
	}

	if s.gitea != nil {
		if _, err := s.gitea.CreateBlankRepo(r.Context(), giteaadapter.CreateBlankRepoOptions{
			Owner:       body.Owner,
			Name:        body.Repo,
			Description: body.Description,
			Mode:        mode,
		}); err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}

	m := store.ManagedRepo{
		Owner:         body.Owner,
		Repo:          body.Repo,
		Description:   body.Description,
		DefaultBranch: "main",
		State:         store.RepoStateBlank,
		InitMode:      string(mode),
		GiteaURL:      s.cfg.GiteaRepoURL(body.Owner, body.Repo),
		VSCodeURL:     s.cfg.VSCodeRepoURL(body.Owner, body.Repo),
		CreatedAt:     s.clock(),
		UpdatedAt:     s.clock(),
	}
	if s.store != nil {
		_ = s.store.UpsertRepo(r.Context(), m)
		_ = s.store.AppendAuditLog(r.Context(), store.AuditEntry{
			Actor: p.OperatorID, Action: "create_blank_repo", Owner: m.Owner, Repo: m.Repo, Outcome: "ok",
		})
	}
	s.publishRepoState(r.Context(), events.SubjectRepoCreated, m)

	writeJSON(w, http.StatusCreated, map[string]any{
		"owner":          m.Owner,
		"repo":           m.Repo,
		"state":          m.State,
		"init_mode":      m.InitMode,
		"gitea_url":      m.GiteaURL,
		"vscode_url":     m.VSCodeURL,
		"starter_pr_url": nil,
	})
}

func (s *Server) handleOnboardRepo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var body struct {
		Owner          string `json:"owner"`
		Repo           string `json:"repo"`
		Language       string `json:"language"`
		AutoScaffoldPR bool   `json:"auto_scaffold_pr"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if body.Owner == "" {
		body.Owner = "admin"
	}
	if body.Repo == "" {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "repo is required", nil, false)
		return
	}

	var hookID int64
	var scaffoldPR int64
	if s.gitea != nil {
		callback := fmt.Sprintf("https://ui.%s/webhooks/gitea", s.cfg.BaseDomain)
		if id, err := s.gitea.EnsureWebhook(r.Context(), body.Owner, body.Repo, callback, s.cfg.GiteaWebhookSecret, []string{"push", "pull_request"}); err == nil {
			hookID = id
		}
		if body.AutoScaffoldPR {
			if _, err := s.gitea.GetFileContents(r.Context(), body.Owner, body.Repo, "main", ".aiops.yaml"); err != nil {
				if pr, prErr := s.gitea.OpenFixPR(r.Context(), giteaadapter.OpenFixPROptions{
					Owner:      body.Owner,
					Repo:       body.Repo,
					BaseBranch: "main",
					HeadBranch: "aiops/scaffold",
					Title:      "chore(aiops): scaffold .aiops.yaml contract",
					Body:       "Auto-generated AIOps contract starter.",
					Files: []giteaadapter.FileChange{{
						Path:    ".aiops.yaml",
						Content: []byte(fmt.Sprintf("apiVersion: aiops.io/v1alpha1\nservice:\n  name: %s\n  language: go\n  port: 8080\ncontracts:\n  inbound_timeout_ms: 5000\n", body.Repo)),
					}},
				}); prErr == nil && pr != nil {
					scaffoldPR = pr.Number
				}
			}
		}
	}

	m := store.ManagedRepo{
		Owner:         body.Owner,
		Repo:          body.Repo,
		Language:      body.Language,
		DefaultBranch: "main",
		State:         store.RepoStateConfigured,
		WebhookID:     hookID,
		GiteaURL:      s.cfg.GiteaRepoURL(body.Owner, body.Repo),
		VSCodeURL:     s.cfg.VSCodeRepoURL(body.Owner, body.Repo),
		CreatedAt:     s.clock(),
		UpdatedAt:     s.clock(),
	}
	if s.store != nil {
		_ = s.store.UpsertRepo(r.Context(), m)
		_ = s.store.AppendAuditLog(r.Context(), store.AuditEntry{
			Actor: p.OperatorID, Action: "onboard_repo", Owner: m.Owner, Repo: m.Repo, Outcome: "ok",
		})
	}
	s.publishRepoState(r.Context(), events.SubjectRepoAdded, m)

	writeJSON(w, http.StatusCreated, map[string]any{
		"owner":              m.Owner,
		"repo":               m.Repo,
		"state":              m.State,
		"scaffold_pr_number": scaffoldPR,
		"ingress_urls": map[string]string{
			"dev":   s.cfg.RepoIngressURL("dev", m.Repo),
			"stage": s.cfg.RepoIngressURL("stage", m.Repo),
			"prod":  s.cfg.RepoIngressURL("prod", m.Repo),
		},
	})
}

func (s *Server) handleDeleteRepo(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	teardown := strings.EqualFold(r.URL.Query().Get("teardown"), "true")

	if s.store != nil {
		if existing, err := s.store.GetRepo(r.Context(), owner, repo); err == nil && existing.WebhookID > 0 && s.gitea != nil {
			_ = s.gitea.DeleteWebhook(r.Context(), owner, repo, existing.WebhookID)
		}
		nextState := store.RepoStateDetached
		if teardown {
			nextState = store.RepoStateDeleting
		}
		_ = s.store.UpdateRepoState(r.Context(), owner, repo, nextState)
	}

	var deletedEnvs []string
	var prodApprovalID any
	if teardown {
		if s.mutator != nil {
			for _, env := range []string{"dev", "stage"} {
				if err := s.mutator.DeleteRepoWorkloads(r.Context(), env, repo); err == nil {
					deletedEnvs = append(deletedEnvs, env)
				}
			}
		}
		// prod teardown is ALWAYS HITL-gated!
		aprID := "APR-" + randomHexID(4)
		rv := s.liveResourceVersion(r.Context(), "prod", repo)
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "teardown",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			Reason:          "Full repo teardown in prod",
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		prodApprovalID = aprID
	}

	if s.bus != nil {
		_, _ = s.bus.PublishJSON(r.Context(), events.SubjectRepoRemoved, map[string]any{
			"owner": owner, "repo": repo, "teardown": teardown,
		}, nil)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":                "detached",
		"teardown":              teardown,
		"deleted_envs":          deletedEnvs,
		"prod_hitl_approval_id": prodApprovalID,
	})
}

func (s *Server) publishRepoState(ctx context.Context, subject string, r store.ManagedRepo) {
	if s.bus == nil {
		return
	}
	_ = putKVJSON(ctx, s.bus, events.BucketRepos, events.RepoKey(r.Owner, r.Repo), r)
	_, _ = s.bus.PublishJSON(ctx, subject, r, nil)
}

func (s *Server) publishApprovalKV(ctx context.Context, a store.PendingApproval) {
	if s.bus == nil {
		return
	}
	_ = putKVJSON(ctx, s.bus, events.BucketApprovals, a.ApprovalID, a)
}

func (s *Server) liveResourceVersion(ctx context.Context, env, repo string) string {
	if s.mutator == nil {
		return "rv-1"
	}
	st, err := s.mutator.GetDeploymentState(ctx, env, repo)
	if err != nil || st == nil || st.ResourceVersion == "" {
		return "rv-1"
	}
	return st.ResourceVersion
}

func randomHexID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func parseInt64Param(s string) (int64, error) {
	return strconv.ParseInt(strings.TrimSpace(s), 10, 64)
}

func readLimitedBody(r io.Reader, maxBytes int64) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, maxBytes))
}

func isStoreErr(err, target error) bool {
	return errors.Is(err, target)
}

// Package a2a implements the Google A2A v2 / ADK v2 server for a2a-sync-agent,
// serving AgentCard discovery on BOTH /.well-known/agent-card.json and
// /.well-known/agent.json, exposing the 4 canonical cross-repo contract sync
// skills over A2A JSON-RPC, enforcing internal Bearer auth, propagating W3C
// traceparent headers, and exposing /livez, /readyz, and /metrics.
package a2a

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/train"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/server/adka2a/v2"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// Canonical A2A discovery paths (B-02 / R-01).
const (
	WellKnownAgentCardPath       = a2asrv.WellKnownAgentCardPath // "/.well-known/agent-card.json"
	WellKnownAgentCardCompatPath = "/.well-known/agent.json"
	JSONRPCPath                  = "/a2a"
)

// Canonical A2A skill IDs exposed by a2a-sync-agent (03-execution-plan.md §3 Phase 3).
const (
	SkillCheckContractBreakingChange = "check_contract_breaking_change"
	SkillSyncDependentRepos          = "sync_dependent_repos"
	SkillPlanTopologicalRollout      = "plan_topological_rollout"
	SkillCoordinateCrossRepoRollback = "coordinate_cross_repo_rollback"
)

// SkillRequest is the structured JSON invocation payload sent inside an A2A message.
type SkillRequest struct {
	Skill   string          `json:"skill"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// SkillResponse is the structured JSON response emitted by the ADK/A2A agent.
type SkillResponse struct {
	OK      bool           `json:"ok"`
	Skill   string         `json:"skill"`
	TraceID string         `json:"trace_id,omitempty"`
	Result  any            `json:"result,omitempty"`
	Error   *ErrorEnvelope `json:"error,omitempty"`
}

// ErrorEnvelope matches the canonical structured error contract (01 §4.12).
type ErrorEnvelope struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	Retryable bool           `json:"retryable"`
	TraceID   string         `json:"trace_id,omitempty"`
}

// ServerConfig configures the A2A v2 HTTP server and metrics handler.
type ServerConfig struct {
	Coordinator *train.Coordinator
	PublicURL   string // Base URL advertised in AgentCard (e.g. "http://a2a-sync-agent.aiops.svc.cluster.local:8082")
	Version     string
	BearerToken string // Internal service Authorization: Bearer token (when non-empty, enforced on /a2a and /api/*)
	Registry    *prometheus.Registry
	ReadyCheck  func(context.Context) error
}

// Server wraps the A2A v2 HTTP mux, ADK/A2A executor, AgentCard, and Prometheus metrics.
type Server struct {
	cfg         ServerConfig
	card        *a2a.AgentCard
	adkAgent    agent.Agent
	handler     http.Handler
	metricsHTTP http.Handler
	ready       atomic.Bool
	tracer      trace.Tracer

	skillInvocations *prometheus.CounterVec
	breakingTotal    prometheus.Counter
	budgetFailTotal  prometheus.Counter
}

// NewServer constructs the A2A v2 server wired with google.golang.org/adk/v2/server/adka2a/v2
// and github.com/a2aproject/a2a-go/v2/{a2a,a2asrv}.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Coordinator == nil {
		return nil, errors.New("a2a: Coordinator is required")
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		cfg.PublicURL = "http://localhost:8082"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = "1.0.0"
	}

	reg := cfg.Registry
	if reg == nil {
		reg = prometheus.NewRegistry()
	}

	s := &Server{
		cfg:    cfg,
		tracer: otel.Tracer("github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/a2a"),
		skillInvocations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aiops_sync_agent_skill_invocations_total",
			Help: "Total A2A skill invocations handled by a2a-sync-agent.",
		}, []string{"skill", "status"}),
		breakingTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "aiops_sync_agent_breaking_changes_total",
			Help: "Total breaking OpenAPI contract changes detected via oasdiff.",
		}),
		budgetFailTotal: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "aiops_sync_agent_budget_violations_total",
			Help: "Total TIMEOUT_BUDGET_VIOLATION rejections enforced.",
		}),
	}
	s.ready.Store(true)

	// Register metrics cleanly (ignore duplicate registration if caller reuses a registry).
	for _, col := range []prometheus.Collector{s.skillInvocations, s.breakingTotal, s.budgetFailTotal} {
		_ = reg.Register(col)
	}
	s.metricsHTTP = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})

	// Build deterministic ADK v2 agent exposing all 4 canonical skills via adka2a/v2 (B-02).
	adkAg, err := agent.New(agent.Config{
		Name:        "a2a-sync-agent",
		Description: "Cross-repo OpenAPI breaking-change detector, timeout/retry-storm budget verifier, and topological SyncTrain coordinator.",
		Run:         s.runADKAgent,
	})
	if err != nil {
		return nil, fmt.Errorf("a2a: build ADK v2 agent: %w", err)
	}
	s.adkAgent = adkAg

	// Build canonical A2A AgentCard combining ADK metadata with all 4 canonical skills.
	s.card = BuildAgentCard(cfg.PublicURL, cfg.Version, adkAg)

	executor := adka2a.NewExecutor(adka2a.ExecutorConfig{
		RunnerConfig: runner.Config{
			AppName:        "a2a-sync-agent",
			Agent:          adkAg,
			SessionService: session.InMemoryService(),
		},
		ExposeErrorDetails: true,
	})
	reqHandler := a2asrv.NewHandler(executor)
	jsonrpcHandler := a2asrv.NewJSONRPCHandler(reqHandler)
	cardHandler := a2asrv.NewStaticAgentCardHandler(s.card)

	mux := http.NewServeMux()
	// Serve AgentCard on BOTH canonical /.well-known/agent-card.json AND compatibility /.well-known/agent.json (B-02).
	mux.Handle(WellKnownAgentCardPath, cardHandler)
	mux.Handle(WellKnownAgentCardCompatPath, cardHandler)

	// Protected A2A JSON-RPC endpoint.
	protectedRPC := s.bearerAuthMiddleware(jsonrpcHandler)
	mux.Handle(JSONRPCPath, protectedRPC)

	// Protected merge-guard endpoint for checking SYNC_TRAIN_BLOCKED (409).
	mux.Handle("/api/v1/sync-trains/check-merge", s.bearerAuthMiddleware(http.HandlerFunc(s.handleCheckMerge)))

	// Health & observability endpoints.
	mux.HandleFunc("/livez", s.handleLivez)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.Handle("/metrics", s.metricsHTTP)

	// Wrap entire mux in W3C traceparent extraction & tracing middleware.
	s.handler = s.traceMiddleware(mux)
	return s, nil
}

// BuildAgentCard constructs the canonical A2A v1.0 AgentCard for a2a-sync-agent
// declaring all 4 canonical skills and JSON-RPC interface at <publicURL>/a2a.
func BuildAgentCard(publicURL, version string, adkAg agent.Agent) *a2a.AgentCard {
	// Ensure adka2a.BuildAgentSkills is validated against our ADK agent (B-02).
	if adkAg != nil {
		_ = adka2a.BuildAgentSkills(adkAg)
	}
	return &a2a.AgentCard{
		Name:        "a2a-sync-agent",
		Description: "AIOps Cross-Repo Contract Governance, Timeout/Retry-Storm Budget Enforcement, and Topological SyncTrain Agent (Zero K8s RBAC).",
		Version:     version,
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(strings.TrimRight(publicURL, "/")+JSONRPCPath, a2a.TransportProtocolJSONRPC),
		},
		Capabilities: a2a.AgentCapabilities{
			Streaming:         false,
			PushNotifications: false,
		},
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
		Skills: []a2a.AgentSkill{
			{
				ID:          SkillCheckContractBreakingChange,
				Name:        "Check Contract Breaking Change",
				Description: "Diffs OpenAPI 3.0.3/3.1.0 contracts with oasdiff, enforces timeout/retry-storm budgets (A(P) <= 4), and creates a blocking SyncTrain on breaking changes.",
				Tags:        []string{"contracts", "oasdiff", "timeout-budget", "sync-train"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillSyncDependentRepos,
				Name:        "Sync Dependent Repos",
				Description: "Acquires train.<id> CAS lease and opens linked compatibility PRs across impacted consumer repositories via Gitea API.",
				Tags:        []string{"gitea", "pr-sync", "sync-train"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillPlanTopologicalRollout,
				Name:        "Plan Topological Rollout",
				Description: "Computes Kahn's topological rollout waves (providers before consumers) and reverse-topological rollback waves across the polyglot dependency DAG.",
				Tags:        []string{"dag", "topological-sort", "rollout"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillCoordinateCrossRepoRollback,
				Name:        "Coordinate Cross-Repo Rollback",
				Description: "Supersedes train.<id> lease and orchestrates reverse-topological revert PRs/closures across consumers before providers.",
				Tags:        []string{"rollback", "revert", "sync-train"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
		},
	}
}

// Handler returns the main HTTP handler for port :8082.
func (s *Server) Handler() http.Handler {
	return s.handler
}

// MetricsHandler returns the Prometheus /metrics HTTP handler for port :9090.
func (s *Server) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", s.metricsHTTP)
	mux.HandleFunc("/livez", s.handleLivez)
	mux.HandleFunc("/readyz", s.handleReadyz)
	return mux
}

// AgentCard returns a copy of the server's A2A AgentCard.
func (s *Server) AgentCard() *a2a.AgentCard {
	cp := *s.card
	return &cp
}

// SetReady sets the readiness probe state.
func (s *Server) SetReady(ready bool) {
	s.ready.Store(ready)
}

func (s *Server) runADKAgent(ic agent.InvocationContext) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {
		ctx := context.Context(ic)
		spanCtx := trace.SpanContextFromContext(ctx)
		traceID := ""
		if spanCtx.IsValid() {
			traceID = spanCtx.TraceID().String()
		}

		rawInput := extractUserInputText(ic.UserContent())
		resp := s.dispatchSkill(ctx, rawInput, traceID)

		encoded, err := json.Marshal(resp)
		if err != nil {
			yield(nil, fmt.Errorf("a2a: marshal skill response: %w", err))
			return
		}

		ev := session.NewEvent(ctx, ic.InvocationID())
		ev.Author = "a2a-sync-agent"
		ev.LLMResponse = model.LLMResponse{
			Content: genai.NewContentFromText(string(encoded), genai.RoleModel),
		}
		yield(ev, nil)
	}
}

func (s *Server) dispatchSkill(ctx context.Context, rawInput, traceID string) SkillResponse {
	var req SkillRequest
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawInput)), &req); err != nil {
		s.skillInvocations.WithLabelValues("unknown", "error").Inc()
		return SkillResponse{
			OK:      false,
			TraceID: traceID,
			Error: &ErrorEnvelope{
				Code:      "INVALID_REQUEST",
				Message:   fmt.Sprintf("invalid A2A skill JSON payload: %v", err),
				Retryable: false,
				TraceID:   traceID,
			},
		}
	}

	skill := strings.TrimSpace(req.Skill)
	ctx, span := s.tracer.Start(ctx, "a2a.skill."+skill,
		trace.WithAttributes(attribute.String("a2a.skill", skill)))
	defer span.End()

	if sc := span.SpanContext(); sc.IsValid() {
		traceID = sc.TraceID().String()
	}

	var (
		result any
		err    error
	)

	switch skill {
	case SkillCheckContractBreakingChange:
		var p train.CheckBreakingRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			var res *train.CheckBreakingResult
			res, err = s.cfg.Coordinator.CheckContractBreakingChange(ctx, p)
			if res != nil && res.HasBreaking {
				s.breakingTotal.Inc()
			}
			result = res
		}
	case SkillSyncDependentRepos:
		var p train.SyncDependentReposRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Coordinator.SyncDependentRepos(ctx, p)
		}
	case SkillPlanTopologicalRollout:
		var p train.PlanRolloutRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Coordinator.PlanTopologicalRollout(ctx, p)
		}
	case SkillCoordinateCrossRepoRollback:
		var p train.RollbackRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Coordinator.CoordinateCrossRepoRollback(ctx, p)
		}
	default:
		s.skillInvocations.WithLabelValues(skill, "error").Inc()
		return SkillResponse{
			OK:      false,
			Skill:   skill,
			TraceID: traceID,
			Error: &ErrorEnvelope{
				Code:      "UNKNOWN_SKILL",
				Message:   fmt.Sprintf("unsupported skill %q", skill),
				Retryable: false,
				TraceID:   traceID,
			},
		}
	}

	if err != nil {
		s.skillInvocations.WithLabelValues(skill, "error").Inc()
		env := s.errorToEnvelope(err, traceID)
		if env.Code == contracts.ErrorCodeTimeoutBudgetViolation {
			s.budgetFailTotal.Inc()
		}
		return SkillResponse{
			OK:      false,
			Skill:   skill,
			TraceID: traceID,
			Result:  result,
			Error:   env,
		}
	}

	s.skillInvocations.WithLabelValues(skill, "ok").Inc()
	return SkillResponse{
		OK:      true,
		Skill:   skill,
		TraceID: traceID,
		Result:  result,
	}
}

func (s *Server) errorToEnvelope(err error, traceID string) *ErrorEnvelope {
	var budgetErr *contracts.BudgetError
	if errors.As(err, &budgetErr) {
		return &ErrorEnvelope{
			Code:      budgetErr.Code,
			Message:   budgetErr.Error(),
			Details:   map[string]any{"violations": budgetErr.Violations, "http_status": budgetErr.HTTPStatus},
			Retryable: false,
			TraceID:   traceID,
		}
	}
	var trainErr *train.TrainError
	if errors.As(err, &trainErr) {
		return &ErrorEnvelope{
			Code:      trainErr.Code,
			Message:   trainErr.Message,
			Details:   trainErr.Details,
			Retryable: trainErr.Retryable,
			TraceID:   traceID,
		}
	}
	return &ErrorEnvelope{
		Code:      "SYNC_AGENT_ERROR",
		Message:   err.Error(),
		Retryable: false,
		TraceID:   traceID,
	}
}

func (s *Server) bearerAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.BearerToken != "" {
			authz := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if !strings.HasPrefix(authz, prefix) {
				s.writeError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "missing Authorization: Bearer token", nil)
				return
			}
			got := strings.TrimSpace(strings.TrimPrefix(authz, prefix))
			if subtle.ConstantTimeCompare([]byte(got), []byte(s.cfg.BearerToken)) != 1 {
				s.writeError(w, r, http.StatusForbidden, "FORBIDDEN", "invalid internal service bearer token", nil)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) traceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := telemetry.ExtractTraceContext(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := s.tracer.Start(ctx, r.Method+" "+r.URL.Path,
			trace.WithAttributes(
				attribute.String("http.method", r.Method),
				attribute.String("http.route", r.URL.Path),
			))
		defer span.End()

		telemetry.InjectTraceContext(ctx, propagation.HeaderCarrier(w.Header()))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleCheckMerge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "POST required", nil)
		return
	}
	var req struct {
		Owner    string `json:"owner"`
		Repo     string `json:"repo"`
		PRNumber int64  `json:"pr_number"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "INVALID_REQUEST", err.Error(), nil)
		return
	}
	if err := s.cfg.Coordinator.CheckIndependentMergeAllowed(r.Context(), req.Owner, req.Repo, req.PRNumber); err != nil {
		var trainErr *train.TrainError
		if errors.As(err, &trainErr) {
			s.writeError(w, r, trainErr.HTTPStatus, trainErr.Code, trainErr.Message, trainErr.Details)
			return
		}
		s.writeError(w, r, http.StatusInternalServerError, "INTERNAL_ERROR", err.Error(), nil)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"allowed": true})
}

func (s *Server) handleLivez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":  "ok",
		"service": "a2a-sync-agent",
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if !s.ready.Load() {
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "not_ready", "service": "a2a-sync-agent"})
		return
	}
	if s.cfg.ReadyCheck != nil {
		if err := s.cfg.ReadyCheck(r.Context()); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "not_ready", "error": err.Error()})
			return
		}
	}
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "ready", "service": "a2a-sync-agent"})
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details map[string]any) {
	traceID := ""
	if sc := trace.SpanContextFromContext(r.Context()); sc.IsValid() {
		traceID = sc.TraceID().String()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": ErrorEnvelope{
			Code:      code,
			Message:   msg,
			Details:   details,
			Retryable: false,
			TraceID:   traceID,
		},
	})
}

func extractUserInputText(content *genai.Content) string {
	if content == nil {
		return ""
	}
	var parts []string
	for _, p := range content.Parts {
		if p != nil && p.Text != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n")
}

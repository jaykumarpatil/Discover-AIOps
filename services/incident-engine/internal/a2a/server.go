// Package a2a implements the Google A2A v2 / ADK v2 server for incident-engine,
// serving AgentCard discovery at BOTH /.well-known/agent-card.json and
// /.well-known/agent.json, exposing the 4 canonical strictly read-only skills
// (diagnose_incident, query_causal_topology, snapshot_profile, generate_postmortem),
// enforcing internal Bearer auth, propagating W3C traceparent headers, and
// serving /livez, /readyz, and /metrics.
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

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/finops"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/rca"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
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

// Canonical A2A v1.0 discovery paths (B-02 / R-01).
const (
	WellKnownAgentCardPath       = a2asrv.WellKnownAgentCardPath // "/.well-known/agent-card.json"
	WellKnownAgentCardCompatPath = "/.well-known/agent.json"
	JSONRPCPath                  = "/a2a"
)

// Canonical A2A skill IDs exposed by incident-engine (03-execution-plan.md §3 Phase 3).
const (
	SkillDiagnoseIncident    = "diagnose_incident"
	SkillQueryCausalTopology = "query_causal_topology"
	SkillSnapshotProfile     = "snapshot_profile"
	SkillGeneratePostmortem  = "generate_postmortem"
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

// TopologyQueryPayload is the JSON input for query_causal_topology.
type TopologyQueryPayload struct {
	Env         string             `json:"env"`
	RootService string             `json:"root_service,omitempty"`
	Repos       []topology.RepoRef `json:"repos,omitempty"`
}

// ServerConfig configures the incident-engine A2A v2 HTTP server and metrics handler.
type ServerConfig struct {
	Engine      *rca.Engine
	Correlator  *topology.Correlator
	FinOps      *finops.Advisor
	PublicURL   string // e.g. "http://incident-engine.aiops.svc.cluster.local:8083"
	Version     string
	BearerToken string // Internal service Authorization: Bearer token (enforced on /a2a and /api/* when non-empty)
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
	incidentsTotal   *prometheus.CounterVec
}

// NewServer constructs the A2A v2 server wired with google.golang.org/adk/v2/server/adka2a/v2
// and github.com/a2aproject/a2a-go/v2/{a2a,a2asrv}.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Engine == nil {
		return nil, errors.New("a2a: rca.Engine is required")
	}
	if cfg.Correlator == nil {
		return nil, errors.New("a2a: topology.Correlator is required")
	}
	if strings.TrimSpace(cfg.PublicURL) == "" {
		cfg.PublicURL = "http://localhost:8083"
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
		tracer: otel.Tracer("github.com/discover-aiops/aiops/services/incident-engine/internal/a2a"),
		skillInvocations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aiops_incident_engine_skill_invocations_total",
			Help: "Total A2A skill invocations handled by incident-engine.",
		}, []string{"skill", "status"}),
		incidentsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aiops_incident_engine_incidents_diagnosed_total",
			Help: "Total root incidents diagnosed by incident-engine.",
		}, []string{"env", "fault_category"}),
	}
	s.ready.Store(true)

	for _, col := range []prometheus.Collector{s.skillInvocations, s.incidentsTotal} {
		_ = reg.Register(col)
	}
	s.metricsHTTP = promhttp.HandlerFor(reg, promhttp.HandlerOpts{})

	// Build strictly read-only ADK v2 agent exposing all 4 canonical skills via adka2a/v2 (B-02).
	adkAg, err := agent.New(agent.Config{
		Name:        "incident-engine",
		Description: "Strictly read-only AIOps Incident Engine performing causal cascade collapse, Hybrid RAG RCA, polyglot runtime profiling, and postmortem generation.",
		Run:         s.runADKAgent,
	})
	if err != nil {
		return nil, fmt.Errorf("a2a: build ADK v2 agent: %w", err)
	}
	s.adkAgent = adkAg

	s.card = BuildAgentCard(cfg.PublicURL, cfg.Version, adkAg)

	executor := adka2a.NewExecutor(adka2a.ExecutorConfig{
		RunnerConfig: runner.Config{
			AppName:        "incident-engine",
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
	mux.Handle(JSONRPCPath, s.bearerAuthMiddleware(jsonrpcHandler))

	// Protected read-only auxiliary endpoints for adk-orchestrator integration.
	mux.Handle("/api/v1/finops/recommendations", s.bearerAuthMiddleware(http.HandlerFunc(s.handleFinOpsRecommend)))
	mux.Handle("/api/v1/incidents/feedback", s.bearerAuthMiddleware(http.HandlerFunc(s.handleRCAFeedback)))

	// Health & observability endpoints.
	mux.HandleFunc("/livez", s.handleLivez)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.Handle("/metrics", s.metricsHTTP)

	// Wrap entire mux in W3C traceparent extraction & tracing middleware.
	s.handler = s.traceMiddleware(mux)
	return s, nil
}

// BuildAgentCard constructs the canonical A2A v1.0 AgentCard for incident-engine
// declaring all 4 canonical read-only skills and JSON-RPC interface at <publicURL>/a2a.
func BuildAgentCard(publicURL, version string, adkAg agent.Agent) *a2a.AgentCard {
	if adkAg != nil {
		_ = adka2a.BuildAgentSkills(adkAg)
	}
	return &a2a.AgentCard{
		Name:        "incident-engine",
		Description: "Strictly Read-Only AIOps Incident Engine: Causal Cascade Collapse, Multi-Window SLO/Log Watchers, Hybrid BM25+Vector RAG RCA, Polyglot Profiler, and FinOps Advisor.",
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
				ID:          SkillDiagnoseIncident,
				Name:        "Diagnose Incident",
				Description: "Collapses correlated cascade alerts via Jaeger+.aiops.yaml topology, gathers read-only K8s/profiler evidence, queries Hybrid RAG runbooks & feedback, and publishes 1 Root Incident with OTel Span Links.",
				Tags:        []string{"rca", "cascade-collapse", "hybrid-rag", "read-only"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillQueryCausalTopology,
				Name:        "Query Causal Topology",
				Description: "Builds and queries the merged Jaeger /api/dependencies + .aiops.yaml service dependency DAG and returns transitively impacted callers.",
				Tags:        []string{"topology", "jaeger", "dag", "read-only"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillSnapshotProfile,
				Name:        "Snapshot Polyglot Profile",
				Description: "Captures a bounded, DLP-scrubbed runtime profile snapshot across Go (pprof), Node (v8_heap), Java (actuator_threaddump), or Python (tracemalloc).",
				Tags:        []string{"profiler", "pprof", "v8_heap", "actuator_threaddump", "tracemalloc"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          SkillGeneratePostmortem,
				Name:        "Generate Postmortem",
				Description: "Renders a deterministic, DLP-scrubbed Markdown postmortem from versioned prompts/postmortem_v1.tmpl with T1->T2->T3 OTel trace links.",
				Tags:        []string{"postmortem", "reports", "dlp", "read-only"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
		},
	}
}

// Handler returns the main HTTP handler for port :8083.
func (s *Server) Handler() http.Handler { return s.handler }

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
func (s *Server) SetReady(ready bool) { s.ready.Store(ready) }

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
		ev.Author = "incident-engine"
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
	case SkillDiagnoseIncident:
		var p rca.DiagnoseRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			var inc *rca.Incident
			inc, err = s.cfg.Engine.DiagnoseIncident(ctx, p)
			if err == nil && inc != nil {
				s.incidentsTotal.WithLabelValues(inc.Env, inc.FaultCategory).Inc()
			}
			result = inc
		}
	case SkillQueryCausalTopology:
		var p TopologyQueryPayload
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Correlator.QueryCausalTopology(ctx, p.Env, p.RootService, p.Repos)
		}
	case SkillSnapshotProfile:
		var p rca.ProfileRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Engine.SnapshotProfile(ctx, p)
		}
	case SkillGeneratePostmortem:
		var p rca.PostmortemRequest
		if len(req.Payload) > 0 {
			err = json.Unmarshal(req.Payload, &p)
		}
		if err == nil {
			result, err = s.cfg.Engine.GeneratePostmortem(ctx, p)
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
		return SkillResponse{
			OK:      false,
			Skill:   skill,
			TraceID: traceID,
			Result:  result,
			Error: &ErrorEnvelope{
				Code:      "SKILL_EXECUTION_ERROR",
				Message:   err.Error(),
				Retryable: false,
				TraceID:   traceID,
			},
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

func (s *Server) handleFinOpsRecommend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "expected POST")
		return
	}
	if s.cfg.FinOps == nil {
		writeJSONError(w, r, http.StatusServiceUnavailable, "FINOPS_UNAVAILABLE", "FinOps advisor is not configured")
		return
	}
	var spec finops.WorkloadSpec
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&spec); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("invalid FinOps request: %v", err))
		return
	}
	rec, err := s.cfg.FinOps.AnalyzeService(r.Context(), spec)
	if err != nil {
		writeJSONError(w, r, http.StatusBadGateway, "FINOPS_QUERY_FAILED", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rec)
}

func (s *Server) handleRCAFeedback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeJSONError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "expected POST")
		return
	}
	var req rca.FeedbackRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "INVALID_REQUEST", fmt.Sprintf("invalid feedback payload: %v", err))
		return
	}
	if req.OperatorID == "" {
		req.OperatorID = strings.TrimSpace(r.Header.Get("X-Operator-ID"))
	}
	res, err := s.cfg.Engine.RecordFeedback(r.Context(), req)
	if err != nil {
		writeJSONError(w, r, http.StatusBadRequest, "FEEDBACK_INVALID", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Server) bearerAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expected := strings.TrimSpace(s.cfg.BearerToken)
		if expected == "" {
			next.ServeHTTP(w, r)
			return
		}
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		const prefix = "Bearer "
		if !strings.HasPrefix(auth, prefix) {
			writeJSONError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "missing or invalid Authorization Bearer token")
			return
		}
		provided := strings.TrimSpace(strings.TrimPrefix(auth, prefix))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeJSONError(w, r, http.StatusUnauthorized, "UNAUTHORIZED", "invalid Authorization Bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) traceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		carrier := propagation.HeaderCarrier(r.Header)
		ctx := telemetry.ExtractTraceContext(r.Context(), carrier)
		ctx, span := s.tracer.Start(ctx, fmt.Sprintf("%s %s", r.Method, r.URL.Path),
			trace.WithAttributes(
				attribute.String("http.method", r.Method),
				attribute.String("http.target", r.URL.Path),
			))
		defer span.End()

		telemetry.InjectTraceContext(ctx, propagation.HeaderCarrier(w.Header()))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) handleLivez(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"alive","service":"incident-engine","read_only":true}`))
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if !s.ready.Load() {
		writeJSONError(w, r, http.StatusServiceUnavailable, "NOT_READY", "incident-engine is not ready")
		return
	}
	if s.cfg.ReadyCheck != nil {
		if err := s.cfg.ReadyCheck(r.Context()); err != nil {
			writeJSONError(w, r, http.StatusServiceUnavailable, "NOT_READY", err.Error())
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"status":"ready","service":"incident-engine","read_only":true}`))
}

func writeJSONError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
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
			Retryable: status >= 500,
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
		if p != nil && strings.TrimSpace(p.Text) != "" {
			parts = append(parts, p.Text)
		}
	}
	return strings.Join(parts, "\n")
}

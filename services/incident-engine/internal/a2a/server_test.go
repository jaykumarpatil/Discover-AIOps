package a2a

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/memory"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/rca"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/prometheus/client_golang/prometheus"
)

type bearerAndTraceTransport struct {
	base        http.RoundTripper
	token       string
	traceparent string
}

func (t *bearerAndTraceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cp := req.Clone(req.Context())
	if t.token != "" {
		cp.Header.Set("Authorization", "Bearer "+t.token)
	}
	if t.traceparent != "" {
		cp.Header.Set("traceparent", t.traceparent)
	}
	return t.base.RoundTrip(cp)
}

func TestA2AServer_BothWellKnownPathsAuthTraceAndAll4Skills(t *testing.T) {
	ctx := context.Background()

	// Initialize OTel tracer so W3C traceparent propagation is verified end-to-end.
	_, shutdownTracer, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "incident-engine-a2a-test",
		Environment: "dev",
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	defer func() { _ = shutdownTracer(ctx) }()

	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}
	scrubber := telemetry.NewScrubber()
	mem := memory.NewStore()
	_, _ = mem.SeedRunbooksDir(ctx, filepath.Join("..", "..", "..", "..", "runbooks"))

	graph := topology.NewCausalGraph("dev")
	graph.AddEdge("go-gateway-svc", "node-orders-svc", "jaeger", 200)
	graph.AddEdge("node-orders-svc", "python-ml-risk-svc", "jaeger", 195)
	correlator := topology.NewCorrelator(topology.CorrelatorConfig{})
	correlator.SetGraph(graph)

	// Mock Python tracemalloc admin endpoint for snapshot_profile skill.
	profSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"heap_used_bytes": 67108864,
			"top_allocations": []map[string]any{
				{"file": "app/risk.py", "line": 18, "size_bytes": 41943040},
			},
		})
	}))
	defer profSrv.Close()

	engine := rca.NewEngine(rca.EngineConfig{
		Profiler:   telemetry.NewPolyglotProfiler(profSrv.Client(), scrubber),
		Correlator: correlator,
		Memory:     mem,
		Bus:        bus,
		Scrubber:   scrubber,
		Model:      rca.NewDeterministicReplayModel(scrubber),
	})

	const bearerSecret = "internal-incident-secret"
	var httpSrv *httptest.Server
	var srv *Server

	// Two-phase setup so PublicURL matches httptest.Server URL.
	muxHolder := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, r)
	})
	httpSrv = httptest.NewServer(muxHolder)
	defer httpSrv.Close()

	reg := prometheus.NewRegistry()
	srv, err = NewServer(ServerConfig{
		Engine:      engine,
		Correlator:  correlator,
		PublicURL:   httpSrv.URL,
		Version:     "1.0.0",
		BearerToken: bearerSecret,
		Registry:    reg,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. Verify BOTH /.well-known/agent-card.json AND /.well-known/agent.json return all 4 canonical skills!
	for _, path := range []string{WellKnownAgentCardPath, WellKnownAgentCardCompatPath} {
		resp, getErr := http.Get(httpSrv.URL + path)
		if getErr != nil {
			t.Fatalf("GET %s: %v", path, getErr)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status=%d, want 200", path, resp.StatusCode)
		}
		var card a2a.AgentCard
		if decErr := json.NewDecoder(resp.Body).Decode(&card); decErr != nil {
			t.Fatalf("decode AgentCard at %s: %v", path, decErr)
		}
		if card.Name != "incident-engine" {
			t.Fatalf("%s: card.Name = %q, want incident-engine", path, card.Name)
		}
		if len(card.Skills) != 4 {
			t.Fatalf("%s: expected 4 skills, got %d", path, len(card.Skills))
		}
		skillIDs := map[string]bool{}
		for _, sk := range card.Skills {
			skillIDs[sk.ID] = true
		}
		for _, want := range []string{SkillDiagnoseIncident, SkillQueryCausalTopology, SkillSnapshotProfile, SkillGeneratePostmortem} {
			if !skillIDs[want] {
				t.Fatalf("%s: missing canonical skill %q", path, want)
			}
		}
	}

	// 2. Verify /livez, /readyz, /metrics and unauthorized /a2a rejection.
	for _, path := range []string{"/livez", "/readyz", "/metrics"} {
		resp, getErr := http.Get(httpSrv.URL + path)
		if getErr != nil || resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s failed: err=%v resp=%v", path, getErr, resp)
		}
		_ = resp.Body.Close()
	}
	unauthResp, err := http.Post(httpSrv.URL+JSONRPCPath, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("POST /a2a unauth: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized without Bearer token, got %d", unauthResp.StatusCode)
	}

	// 3. Resolve AgentCard using official a2a-go/v2 agentcard.DefaultResolver + a2aclient
	// with Bearer auth and W3C traceparent header propagation!
	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingTraceparent = "00-" + incomingTraceID + "-00f067aa0ba902b7-01"

	authHTTP := &http.Client{
		Transport: &bearerAndTraceTransport{
			base:        http.DefaultTransport,
			token:       bearerSecret,
			traceparent: incomingTraceparent,
		},
		Timeout: 10 * time.Second,
	}

	resolvedCard, err := agentcard.DefaultResolver.Resolve(ctx, httpSrv.URL)
	if err != nil {
		t.Fatalf("agentcard.DefaultResolver.Resolve: %v", err)
	}
	client, err := a2aclient.NewFromCard(ctx, resolvedCard, a2aclient.WithJSONRPCTransport(authHTTP))
	if err != nil {
		t.Fatalf("a2aclient.NewFromCard: %v", err)
	}

	invokeSkill := func(skill string, payload any) SkillResponse {
		t.Helper()
		rawPayload, _ := json.Marshal(payload)
		reqJSON, _ := json.Marshal(SkillRequest{Skill: skill, Payload: rawPayload})
		res, sendErr := client.SendMessage(ctx, &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(string(reqJSON))),
		})
		if sendErr != nil {
			t.Fatalf("SendMessage(%s): %v", skill, sendErr)
		}
		text := extractA2AResultText(res)
		if text == "" {
			t.Fatalf("SendMessage(%s) returned empty text result: %#v", skill, res)
		}
		var out SkillResponse
		if unErr := json.Unmarshal([]byte(text), &out); unErr != nil {
			t.Fatalf("unmarshal SkillResponse(%s): %v (raw=%s)", skill, unErr, text)
		}
		if !out.OK {
			t.Fatalf("skill %s returned OK=false: %+v", skill, out.Error)
		}
		if out.TraceID != incomingTraceID {
			t.Fatalf("skill %s trace_id = %q, want propagated W3C traceparent %q", skill, out.TraceID, incomingTraceID)
		}
		return out
	}

	// Skill 1: query_causal_topology
	topoResp := invokeSkill(SkillQueryCausalTopology, TopologyQueryPayload{
		Env:         "dev",
		RootService: "python-ml-risk-svc",
	})
	topoBytes, _ := json.Marshal(topoResp.Result)
	if !strings.Contains(string(topoBytes), "node-orders-svc") || !strings.Contains(string(topoBytes), "go-gateway-svc") {
		t.Fatalf("query_causal_topology missing impacted callers: %s", string(topoBytes))
	}

	// Skill 2: diagnose_incident (cascade collapse!)
	diagResp := invokeSkill(SkillDiagnoseIncident, rca.DiagnoseRequest{
		Env:        "dev",
		IncidentID: "inc-a2a-001",
		Alerts: []topology.AlertSignal{
			{Env: "dev", Owner: "admin", Repo: "go-gateway-svc", Service: "go-gateway-svc", SignalType: "http_500", Severity: "critical", Summary: "500 cascade"},
			{Env: "dev", Owner: "admin", Repo: "node-orders-svc", Service: "node-orders-svc", SignalType: "http_500", Severity: "critical", Summary: "500 cascade"},
			{Env: "dev", Owner: "admin", Repo: "python-ml-risk-svc", Service: "python-ml-risk-svc", SignalType: "http_500", Severity: "critical", Summary: "ZeroDivisionError"},
		},
	})
	diagBytes, _ := json.Marshal(diagResp.Result)
	if !strings.Contains(string(diagBytes), `"root_service":"python-ml-risk-svc"`) {
		t.Fatalf("diagnose_incident unexpected result: %s", string(diagBytes))
	}

	// Skill 3: snapshot_profile
	profResp := invokeSkill(SkillSnapshotProfile, rca.ProfileRequest{
		Env:      "dev",
		Repo:     "python-ml-risk-svc",
		Language: telemetry.LangPython,
		BaseURL:  profSrv.URL,
	})
	profBytes, _ := json.Marshal(profResp.Result)
	if !strings.Contains(string(profBytes), `"source":"tracemalloc"`) {
		t.Fatalf("snapshot_profile unexpected result: %s", string(profBytes))
	}

	// Skill 4: generate_postmortem
	pmResp := invokeSkill(SkillGeneratePostmortem, rca.PostmortemRequest{
		IncidentID:      "inc-a2a-001",
		RollbackTraceID: "t3-rollback-001",
	})
	pmBytes, _ := json.Marshal(pmResp.Result)
	if !strings.Contains(string(pmBytes), "postmortem_v1") || !strings.Contains(string(pmBytes), "python-ml-risk-svc") {
		t.Fatalf("generate_postmortem unexpected result: %s", string(pmBytes))
	}
}

func extractA2AResultText(res a2a.SendMessageResult) string {
	switch v := res.(type) {
	case *a2a.Message:
		return joinParts(v.Parts)
	case *a2a.Task:
		for _, art := range v.Artifacts {
			if s := joinParts(art.Parts); s != "" {
				return s
			}
		}
		if v.Status.Message != nil {
			if s := joinParts(v.Status.Message.Parts); s != "" {
				return s
			}
		}
		for i := len(v.History) - 1; i >= 0; i-- {
			if v.History[i].Role == a2a.MessageRoleAgent {
				if s := joinParts(v.History[i].Parts); s != "" {
					return s
				}
			}
		}
	}
	return ""
}

func joinParts(parts []*a2a.Part) string {
	var out []string
	for _, p := range parts {
		if p != nil && strings.TrimSpace(p.Text()) != "" {
			out = append(out, p.Text())
		}
	}
	return strings.Join(out, "\n")
}

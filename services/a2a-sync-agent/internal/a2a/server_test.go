package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/train"
)

type bearerRoundTripper struct {
	base        http.RoundTripper
	bearerToken string
	traceparent string
}

func (b *bearerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if b.bearerToken != "" {
		clone.Header.Set("Authorization", "Bearer "+b.bearerToken)
	}
	if b.traceparent != "" {
		clone.Header.Set("traceparent", b.traceparent)
	}
	return b.base.RoundTrip(clone)
}

func setupTestA2AServer(t *testing.T, bearer string) (*Server, *httptest.Server, *giteaadapter.MemoryMock, *events.MemoryMock, []byte) {
	t.Helper()
	ctx := context.Background()
	_, shutdown, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "a2a-sync-agent-test",
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	t.Cleanup(func() { _ = shutdown(context.Background()) })

	mockGitea := giteaadapter.NewMemoryMock()
	sampleDir := filepath.Join("..", "..", "..", "..", "samples")
	javaOpenAPI, err := os.ReadFile(filepath.Join(sampleDir, "java-inventory-svc", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read java openapi: %v", err)
	}
	for _, svc := range []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc", "python-ml-risk-svc"} {
		manifest, err := os.ReadFile(filepath.Join(sampleDir, svc, ".aiops.yaml"))
		if err != nil {
			t.Fatalf("read %s .aiops.yaml: %v", svc, err)
		}
		files := map[string][]byte{".aiops.yaml": manifest}
		if svc == "java-inventory-svc" {
			files["openapi.yaml"] = javaOpenAPI
		}
		mockGitea.SeedRepo("admin", svc, "main", files)
	}

	mockBus := events.NewMemoryMock()
	if err := mockBus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	coord := train.NewCoordinator(train.CoordinatorConfig{
		Gitea:      mockGitea,
		Bus:        mockBus,
		HolderID:   "a2a-test-pod",
		BaseDomain: "demo.test",
	})

	// Two-stage httptest server so AgentCard advertises the exact test server URL.
	var srv *Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.Handler().ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)

	srv, err = NewServer(ServerConfig{
		Coordinator: coord,
		PublicURL:   ts.URL,
		Version:     "1.0.0",
		BearerToken: bearer,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, ts, mockGitea, mockBus, javaOpenAPI
}

func TestAgentCard_BothWellKnownPathsAndAll4Skills(t *testing.T) {
	_, ts, _, _, _ := setupTestA2AServer(t, "internal-secret-token")

	for _, path := range []string{WellKnownAgentCardPath, WellKnownAgentCardCompatPath} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, resp.StatusCode)
		}
		var card a2a.AgentCard
		if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
			t.Fatalf("decode AgentCard from %s: %v", path, err)
		}
		if card.Name != "a2a-sync-agent" {
			t.Fatalf("card.Name = %q, want a2a-sync-agent", card.Name)
		}
		gotSkills := make(map[string]bool)
		for _, sk := range card.Skills {
			gotSkills[sk.ID] = true
		}
		for _, required := range []string{
			SkillCheckContractBreakingChange,
			SkillSyncDependentRepos,
			SkillPlanTopologicalRollout,
			SkillCoordinateCrossRepoRollback,
		} {
			if !gotSkills[required] {
				t.Fatalf("AgentCard at %s missing required skill %q; got %v", path, required, gotSkills)
			}
		}
	}

	// Verify official a2aclient/agentcard.DefaultResolver resolves /.well-known/agent-card.json cleanly.
	resolved, err := agentcard.DefaultResolver.Resolve(context.Background(), ts.URL)
	if err != nil {
		t.Fatalf("agentcard.DefaultResolver.Resolve: %v", err)
	}
	if len(resolved.Skills) != 4 {
		t.Fatalf("resolved card has %d skills, want 4", len(resolved.Skills))
	}
}

func TestA2AJSONRPC_BearerAuth_Traceparent_AndAll4Skills(t *testing.T) {
	ctx := context.Background()
	const token = "aiops-internal-a2a-token"
	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingTraceparent = "00-" + incomingTraceID + "-00f067aa0ba902b7-01"

	_, ts, mockGitea, _, javaBaseOpenAPI := setupTestA2AServer(t, token)

	// 1. Unauthenticated POST to /a2a must be rejected with 401.
	unauthResp, err := http.Post(ts.URL+JSONRPCPath, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("unauth POST /a2a: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without Bearer token, got %d", unauthResp.StatusCode)
	}

	// 2. Resolve card & construct A2A v2 client with Bearer + W3C traceparent.
	card, err := agentcard.DefaultResolver.Resolve(ctx, ts.URL)
	if err != nil {
		t.Fatalf("Resolve card: %v", err)
	}
	httpClient := &http.Client{
		Transport: &bearerRoundTripper{
			base:        http.DefaultTransport,
			bearerToken: token,
			traceparent: incomingTraceparent,
		},
	}
	client, err := a2aclient.NewFromCard(ctx, card, a2aclient.WithJSONRPCTransport(httpClient))
	if err != nil {
		t.Fatalf("a2aclient.NewFromCard: %v", err)
	}

	invokeSkill := func(skill string, payload any) SkillResponse {
		t.Helper()
		rawPayload, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal payload: %v", err)
		}
		envelope, _ := json.Marshal(SkillRequest{Skill: skill, Payload: rawPayload})
		res, err := client.SendMessage(ctx, &a2a.SendMessageRequest{
			Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(string(envelope))),
		})
		if err != nil {
			t.Fatalf("SendMessage(%s): %v", skill, err)
		}
		text := extractA2AResultText(t, res)
		var out SkillResponse
		if err := json.Unmarshal([]byte(text), &out); err != nil {
			t.Fatalf("unmarshal SkillResponse for %s from %q: %v", skill, text, err)
		}
		return out
	}

	// Skill 1: plan_topological_rollout across entire polyglot graph.
	planResp := invokeSkill(SkillPlanTopologicalRollout, train.PlanRolloutRequest{})
	if !planResp.OK {
		t.Fatalf("plan_topological_rollout failed: %+v", planResp.Error)
	}
	if planResp.TraceID != incomingTraceID {
		t.Fatalf("W3C traceparent not propagated: got trace_id=%q, want %q", planResp.TraceID, incomingTraceID)
	}

	// Skill 2: check_contract_breaking_change on java-inventory-svc (renaming available_quantity).
	breakingSpec := strings.ReplaceAll(string(javaBaseOpenAPI), "available_quantity", "stock_available")
	pr, err := mockGitea.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:      "admin",
		Repo:       "java-inventory-svc",
		BaseBranch: "main",
		HeadBranch: "feat/a2a-breaking",
		Title:      "breaking: rename field",
		Files:      []giteaadapter.FileChange{{Path: "openapi.yaml", Content: []byte(breakingSpec)}},
	})
	if err != nil {
		t.Fatalf("OpenFixPR: %v", err)
	}

	checkResp := invokeSkill(SkillCheckContractBreakingChange, train.CheckBreakingRequest{
		Service:  "java-inventory-svc",
		Owner:    "admin",
		Repo:     "java-inventory-svc",
		PRNumber: pr.Number,
		BaseRef:  "main",
		HeadRef:  pr.HeadBranch,
		HeadSHA:  pr.HeadSHA,
	})
	if !checkResp.OK {
		t.Fatalf("check_contract_breaking_change failed: %+v", checkResp.Error)
	}
	resMap := checkResp.Result.(map[string]any)
	trainObj := resMap["train"].(map[string]any)
	trainID := trainObj["train_id"].(string)
	if trainID == "" {
		t.Fatalf("expected non-empty train_id")
	}

	// Verify /api/v1/sync-trains/check-merge returns 409 SYNC_TRAIN_BLOCKED!
	body, _ := json.Marshal(map[string]any{"owner": "admin", "repo": "java-inventory-svc", "pr_number": pr.Number})
	checkReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/sync-trains/check-merge", bytes.NewReader(body))
	checkReq.Header.Set("Authorization", "Bearer "+token)
	checkHTTPResp, err := http.DefaultClient.Do(checkReq)
	if err != nil {
		t.Fatalf("POST check-merge: %v", err)
	}
	defer checkHTTPResp.Body.Close()
	if checkHTTPResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 SYNC_TRAIN_BLOCKED, got %d", checkHTTPResp.StatusCode)
	}

	// Skill 3: sync_dependent_repos.
	syncResp := invokeSkill(SkillSyncDependentRepos, train.SyncDependentReposRequest{TrainID: trainID})
	if !syncResp.OK {
		t.Fatalf("sync_dependent_repos failed: %+v", syncResp.Error)
	}

	// Skill 4: coordinate_cross_repo_rollback.
	rbResp := invokeSkill(SkillCoordinateCrossRepoRollback, train.RollbackRequest{
		TrainID: trainID,
		Reason:  "smoke test rollback",
	})
	if !rbResp.OK {
		t.Fatalf("coordinate_cross_repo_rollback failed: %+v", rbResp.Error)
	}

	// Verify /livez, /readyz, /metrics endpoints.
	for _, ep := range []string{"/livez", "/readyz", "/metrics"} {
		r, err := http.Get(ts.URL + ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", ep, r.StatusCode)
		}
	}
}

func extractA2AResultText(t *testing.T, res a2a.SendMessageResult) string {
	t.Helper()
	switch v := res.(type) {
	case *a2a.Message:
		if len(v.Parts) > 0 {
			return v.Parts[0].Text()
		}
	case *a2a.Task:
		for _, art := range v.Artifacts {
			for _, p := range art.Parts {
				if txt := p.Text(); txt != "" {
					return txt
				}
			}
		}
		if v.Status.Message != nil && len(v.Status.Message.Parts) > 0 {
			return v.Status.Message.Parts[0].Text()
		}
	}
	t.Fatalf("unexpected A2A SendMessageResult with no text part: %#v", res)
	return ""
}

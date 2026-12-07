package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/config"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	gwfake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"
)

type testFixture struct {
	podA     *Server
	podB     *Server
	store    *store.SQLiteStore
	bus      *events.MemoryMock
	gitea    *giteaadapter.MemoryMock
	kube     *k8sfake.Clientset
	mutator  *k8sdeployer.Client
	clockNow time.Time
}

func newTestFixture(t *testing.T) *testFixture {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "server-test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	bus := events.NewMemoryMock()
	gitea := giteaadapter.NewMemoryMock()
	gitea.SeedRepo("admin", "go-gateway-svc", "main", map[string][]byte{
		".aiops.yaml": []byte("apiVersion: aiops.io/v1alpha1\nservice:\n  name: go-gateway-svc\n  language: go\n  port: 8080\ncontracts:\n  inbound_timeout_ms: 5000\n"),
	})

	kube := k8sfake.NewSimpleClientset()
	gw := gwfake.NewSimpleClientset()
	scrubber := telemetry.NewScrubber()

	fx := &testFixture{
		store:    st,
		bus:      bus,
		gitea:    gitea,
		kube:     kube,
		clockNow: time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC),
	}
	clockFn := func() time.Time { return fx.clockNow }
	st.SetClock(clockFn)

	mutator := k8sdeployer.NewClient(kube, gw,
		k8sdeployer.WithBaseDomain("demo.test"),
		k8sdeployer.WithScrubber(scrubber),
		k8sdeployer.WithClock(clockFn),
		k8sdeployer.WithLogStreamFunc(func(_ context.Context, opts k8sdeployer.PodLogOptions) (io.ReadCloser, error) {
			if opts.Previous {
				return io.NopCloser(strings.NewReader("FATAL panic in crash-loop pod: Authorization: Bearer topsecret999 user=bob@corp.io\n")), nil
			}
			return io.NopCloser(strings.NewReader("INFO running healthy\n")), nil
		}),
	)
	fx.mutator = mutator

	// Seed prod deployment so live resourceVersion exists.
	_, err = mutator.ApplyWorkload(ctx, k8sdeployer.DesiredWorkloadSpec{
		Namespace: "prod",
		Owner:     "admin",
		Repo:      "go-gateway-svc",
		Image:     "gitea.demo.test/admin/go-gateway-svc@sha256:" + strings.Repeat("b", 64),
		Replicas:  2,
		Port:      8080,
	}, 1)
	if err != nil {
		t.Fatalf("seed prod deployment: %v", err)
	}

	// Build two stateless HA orchestrator replicas (Pod A and Pod B) sharing Store + Bus + K8s!
	cfgA := config.LoadFromEnv()
	cfgA.BaseDomain = "demo.test"
	cfgA.Profile = "ha"
	cfgA.PodName = "adk-orchestrator-pod-a"
	cfgA.OperatorToken = "op-secret-token"
	cfgA.InternalBearerToken = "internal-svc-token"
	cfgA.GiteaWebhookSecret = "gitea-hmac-secret"
	cfgA.DailyGeminiUSDCap = 2.00

	podA, err := New(Options{
		Config:   cfgA,
		Store:    st,
		Bus:      bus,
		Gitea:    gitea,
		Mutator:  mutator,
		Scrubber: scrubber,
		Clock:    clockFn,
	})
	if err != nil {
		t.Fatalf("New podA: %v", err)
	}

	cfgB := cfgA
	cfgB.PodName = "adk-orchestrator-pod-b"
	podB, err := New(Options{
		Config:   cfgB,
		Store:    st,
		Bus:      bus,
		Gitea:    gitea,
		Mutator:  mutator,
		Scrubber: scrubber,
		Clock:    clockFn,
	})
	if err != nil {
		t.Fatalf("New podB: %v", err)
	}

	fx.podA = podA
	fx.podB = podB
	return fx
}

func doReq(srv *Server, method, target string, body any, withAuth bool) *httptest.ResponseRecorder {
	var rdr io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		rdr = strings.NewReader(v)
	default:
		b, _ := json.Marshal(v)
		rdr = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, target, rdr)
	req.Header.Set("Content-Type", "application/json")
	if withAuth {
		req.Header.Set("Authorization", "Bearer op-secret-token")
		req.Header.Set("X-Operator-ID", "jay")
	}
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	return rec
}

func TestChaosLayer1ProdForbiddenBeforeBodyParseAndAllFiveNonProdFaults(t *testing.T) {
	fx := newTestFixture(t)

	// Layer 1: prod MUST IMMEDIATELY return 403 CHAOS_FORBIDDEN_IN_PROD EVEN with invalid JSON body & no auth!
	rec := doReq(fx.podA, http.MethodPost, "/api/v1/chaos/prod/admin/go-gateway-svc", "{malformed-json", false)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for prod chaos, got %d body=%s", rec.Code, rec.Body.String())
	}
	var env ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Code != ErrCodeChaosForbiddenInProd {
		t.Fatalf("expected CHAOS_FORBIDDEN_IN_PROD, got %+v", env)
	}

	// All 5 dev/stage chaos scenarios succeed with 202.
	for _, scenario := range []string{"http_500", "jvm_oom", "goroutine_leak", "crash_loop", "gitops_drift"} {
		r := doReq(fx.podA, http.MethodPost, "/api/v1/chaos/dev/admin/go-gateway-svc", map[string]any{
			"scenario":      scenario,
			"duration_sec":  30,
			"register_eval": true,
		}, true)
		if r.Code != http.StatusAccepted {
			t.Fatalf("scenario %s expected 202, got %d body=%s", scenario, r.Code, r.Body.String())
		}
	}
}

func TestProdHITLSecretStagingCrossPodAToPodBAndWriteOnlyBoundary(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()

	// 1. Pod A stages prod secret write -> 202 hitl_pending + unmounted K8s Secret!
	secretVal := "stripe_live_super_secret_987654321"
	recStage := doReq(fx.podA, http.MethodPut, "/api/v1/repos/admin/go-gateway-svc/envs/prod/secrets", map[string]any{
		"secrets": map[string]string{"STRIPE_KEY": secretVal},
		"reason":  "Q4 key rotation",
	}, true)
	if recStage.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for prod secret write, got %d body=%s", recStage.Code, recStage.Body.String())
	}
	if strings.Contains(recStage.Body.String(), secretVal) {
		t.Fatal("SECURITY VIOLATION: secret plaintext leaked in 202 response!")
	}
	var stageResp map[string]any
	_ = json.Unmarshal(recStage.Body.Bytes(), &stageResp)
	aprID := stageResp["approval_id"].(string)
	stagedName := stageResp["staged_secret_name"].(string)

	// Verify Store PendingApproval & JetStream KV contain ZERO secret plaintext!
	apr, err := fx.store.GetPendingApproval(ctx, aprID)
	if err != nil {
		t.Fatalf("GetPendingApproval: %v", err)
	}
	aprBytes, _ := json.Marshal(apr)
	if strings.Contains(string(aprBytes), secretVal) {
		t.Fatal("SECURITY VIOLATION: secret plaintext found in Store PendingApproval!")
	}
	kvEntry, err := fx.bus.Get(ctx, events.BucketApprovals, aprID)
	if err != nil || strings.Contains(string(kvEntry.Value), secretVal) {
		t.Fatalf("SECURITY VIOLATION or missing KV approval: err=%v", err)
	}

	// Verify unmounted pending K8s Secret exists in prod namespace.
	if _, err := fx.kube.CoreV1().Secrets("prod").Get(ctx, stagedName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected staged pending K8s secret %s: %v", stagedName, err)
	}

	// 2. Pod B (DIFFERENT stateless replica!) approves the HITL request -> commits to app-secrets-go-gateway-svc & deletes staged Secret!
	recApprove := doReq(fx.podB, http.MethodPost, "/api/v1/approvals/"+aprID+"/approve", map[string]any{
		"resource_version": apr.ResourceVersion,
		"reason":           "Verified on Pod B",
	}, true)
	if recApprove.Code != http.StatusOK {
		t.Fatalf("Pod B approve failed: %d body=%s", recApprove.Code, recApprove.Body.String())
	}

	// Staged pending secret MUST be deleted immediately after commit.
	if _, err := fx.kube.CoreV1().Secrets("prod").Get(ctx, stagedName, metav1.GetOptions{}); err == nil {
		t.Fatalf("staged pending secret %s should be deleted after commit", stagedName)
	}

	// 3. Write-only GET .../secrets returns sha256_prefix ONLY, NEVER plaintext!
	recGet := doReq(fx.podB, http.MethodGet, "/api/v1/repos/admin/go-gateway-svc/envs/prod/secrets", nil, true)
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET prod secrets failed: %d body=%s", recGet.Code, recGet.Body.String())
	}
	if strings.Contains(recGet.Body.String(), secretVal) {
		t.Fatal("SECURITY VIOLATION: GET secrets leaked plaintext!")
	}
	if !strings.Contains(recGet.Body.String(), "STRIPE_KEY") || !strings.Contains(recGet.Body.String(), "sha256:") {
		t.Fatalf("expected STRIPE_KEY + sha256 fingerprint, got %s", recGet.Body.String())
	}
}

func TestMigrationConfirmRequiredStaleRVExpiredApprovalAndCooldownErrors(t *testing.T) {
	fx := newTestFixture(t)

	// 1. 409 MIGRATION_CONFIRM_REQUIRED on commit touching migrations/*.sql
	recMig := doReq(fx.podA, http.MethodPost, "/api/v1/repos/admin/go-gateway-svc/envs/stage/promote", map[string]any{
		"commit_sha":             "abc1234",
		"changed_files":          []string{"migrations/001_orders.sql"},
		"confirm_migration_risk": false,
	}, true)
	if recMig.Code != http.StatusConflict {
		t.Fatalf("expected 409 MIGRATION_CONFIRM_REQUIRED, got %d body=%s", recMig.Code, recMig.Body.String())
	}
	var env ErrorEnvelope
	_ = json.Unmarshal(recMig.Body.Bytes(), &env)
	if env.Error.Code != ErrCodeMigrationConfirmRequired {
		t.Fatalf("expected %s, got %s", ErrCodeMigrationConfirmRequired, env.Error.Code)
	}

	// 2. 409 ROLLBACK_COOLDOWN_ACTIVE on immediate back-to-back stage rollbacks
	r1 := doReq(fx.podA, http.MethodPost, "/api/v1/repos/admin/go-gateway-svc/envs/stage/rollback", map[string]any{
		"target_revision": 1, "reason": "first rollback",
	}, true)
	if r1.Code != http.StatusOK && r1.Code != http.StatusInternalServerError {
		t.Fatalf("unexpected first rollback code: %d body=%s", r1.Code, r1.Body.String())
	}
	r2 := doReq(fx.podA, http.MethodPost, "/api/v1/repos/admin/go-gateway-svc/envs/stage/rollback", map[string]any{
		"target_revision": 1, "reason": "second rollback within 10m",
	}, true)
	if r2.Code != http.StatusConflict {
		t.Fatalf("expected 409 ROLLBACK_COOLDOWN_ACTIVE, got %d body=%s", r2.Code, r2.Body.String())
	}
	_ = json.Unmarshal(r2.Body.Bytes(), &env)
	if env.Error.Code != ErrCodeRollbackCooldownActive {
		t.Fatalf("expected %s, got %s", ErrCodeRollbackCooldownActive, env.Error.Code)
	}

	// 3. 410 APPROVAL_EXPIRED after 15m TTL
	recProd := doReq(fx.podA, http.MethodPost, "/api/v1/repos/admin/go-gateway-svc/envs/prod/scale", map[string]any{
		"replicas": 4, "reason": "peak traffic",
	}, true)
	var prodResp map[string]any
	_ = json.Unmarshal(recProd.Body.Bytes(), &prodResp)
	aprID := prodResp["approval_id"].(string)

	fx.clockNow = fx.clockNow.Add(16 * time.Minute)
	recExp := doReq(fx.podA, http.MethodPost, "/api/v1/approvals/"+aprID+"/approve", map[string]any{}, true)
	if recExp.Code != http.StatusGone {
		t.Fatalf("expected 410 APPROVAL_EXPIRED, got %d body=%s", recExp.Code, recExp.Body.String())
	}
	_ = json.Unmarshal(recExp.Body.Bytes(), &env)
	if env.Error.Code != ErrCodeApprovalExpired {
		t.Fatalf("expected %s, got %s", ErrCodeApprovalExpired, env.Error.Code)
	}
}

func TestCrashLogsPreviousTrueDLPWebhookReportsEvalsReadOnlyMCPAndHeartbeat(t *testing.T) {
	fx := newTestFixture(t)
	ctx := context.Background()

	// Seed repo, deployment, incident, postmortem for rich reports & MCP queries.
	_ = fx.store.UpsertRepo(ctx, store.ManagedRepo{Owner: "admin", Repo: "go-gateway-svc", Language: "go", State: store.RepoStateActive})
	_ = fx.store.SaveDeployment(ctx, store.DeploymentRecord{
		ID: "DEP-9", Env: "prod", Owner: "admin", Repo: "go-gateway-svc", CommitSHA: "8f12e01",
		Status: "succeeded", CosignVerified: true, LeadTimeSeconds: 600,
	})
	_ = fx.store.UpsertIncident(ctx, store.Incident{
		ID: "INC-900", Env: "dev", Owner: "admin", Repo: "go-gateway-svc", Severity: "critical", Status: "resolved",
		RootService: "go-gateway-svc", Summary: "Goroutine leak", MTTRSeconds: 120,
	})
	_ = fx.store.SavePostmortem(ctx, store.Postmortem{
		ID: "PM-900", IncidentID: "INC-900", Env: "dev", Owner: "admin", Repo: "go-gateway-svc",
		Title: "Go Gateway Leak", RootCause: "Unclosed ticker", TimelineMD: "- 19:00 leak\n- 19:02 fixed",
		ActionItems: []string{"Add defer ticker.Stop()"}, MTTRSeconds: 120,
	})

	// 1. Crash logs previous=true + Boundary #1 DLP scrub
	recLogs := doReq(fx.podA, http.MethodGet, "/api/v1/repos/admin/go-gateway-svc/logs/tail?env=dev&pod=go-gateway-svc-0&previous=true", nil, true)
	if recLogs.Code != http.StatusOK {
		t.Fatalf("logs tail previous=true failed: %d body=%s", recLogs.Code, recLogs.Body.String())
	}
	if strings.Contains(recLogs.Body.String(), "topsecret999") || strings.Contains(recLogs.Body.String(), "bob@corp.io") {
		t.Fatalf("Boundary #1 DLP failed on previous=true logs: %s", recLogs.Body.String())
	}
	if !strings.Contains(recLogs.Body.String(), telemetry.TokenRedactedSecret) {
		t.Fatalf("expected [REDACTED:SECRET] in crash logs: %s", recLogs.Body.String())
	}

	// 2. Gitea HMAC-SHA256 webhook verification
	whPayload := []byte(`{"ref":"refs/heads/main","repository":{"name":"go-gateway-svc"}}`)
	reqBad := httptest.NewRequest(http.MethodPost, "/webhooks/gitea", bytes.NewReader(whPayload))
	reqBad.Header.Set("X-Gitea-Signature", "bad-sig")
	recBad := httptest.NewRecorder()
	fx.podA.ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad webhook signature, got %d", recBad.Code)
	}
	reqGood := httptest.NewRequest(http.MethodPost, "/webhooks/gitea", bytes.NewReader(whPayload))
	reqGood.Header.Set("X-Gitea-Signature", giteaadapter.ComputeWebhookSignature("gitea-hmac-secret", whPayload))
	reqGood.Header.Set("X-Gitea-Event", "push")
	recGood := httptest.NewRecorder()
	fx.podA.ServeHTTP(recGood, reqGood)
	if recGood.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid webhook signature, got %d body=%s", recGood.Code, recGood.Body.String())
	}

	// 3. /evals/run paired Qwen 4 vs Gemini benchmark + 429 LLM_BUDGET_CAP_REACHED
	recEval := doReq(fx.podA, http.MethodPost, "/api/v1/evals/run", map[string]any{
		"scenarios": []string{"http_500", "jvm_oom"},
	}, true)
	if recEval.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/evals/run failed: %d body=%s", recEval.Code, recEval.Body.String())
	}
	if !strings.Contains(recEval.Body.String(), "lm_studio_qwen4") || !strings.Contains(recEval.Body.String(), "gemini") {
		t.Fatalf("expected paired lm_studio_qwen4 + gemini runs, got %s", recEval.Body.String())
	}
	// Breach daily_gemini_usd_cap ($2.00) -> 429 LLM_BUDGET_CAP_REACHED
	_ = fx.store.RecordLLMSpend(ctx, store.LLMSpendRecord{
		Provider: "gemini", Model: "gemini-2.5-pro", Env: "prod", DayYYYYMMDD: "2026-12-07", CostUSD: 2.50,
	})
	recCap := doReq(fx.podA, http.MethodPost, "/api/v1/evals/run", map[string]any{"providers": []string{"gemini"}}, true)
	if recCap.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 LLM_BUDGET_CAP_REACHED, got %d body=%s", recCap.Code, recCap.Body.String())
	}

	// 4. All 6 executive reports in BOTH JSON and Markdown!
	for _, repPath := range []string{
		"/api/v1/reports/dora",
		"/api/v1/reports/slo",
		"/api/v1/reports/security",
		"/api/v1/reports/finops",
		"/api/v1/reports/postmortems",
		"/api/v1/reports/postmortem/PM-900",
		"/api/v1/reports/ai-eval",
	} {
		for _, format := range []string{"json", "md"} {
			r := doReq(fx.podA, http.MethodGet, repPath+"?format="+format, nil, true)
			if r.Code != http.StatusOK {
				t.Fatalf("GET %s?format=%s failed: %d body=%s", repPath, format, r.Code, r.Body.String())
			}
			if format == "md" && !strings.Contains(r.Body.String(), "# ") {
				t.Fatalf("expected Markdown heading for %s?format=md, got %s", repPath, r.Body.String())
			}
		}
	}

	// 5. Read-Only SRE /mcp JSON-RPC (initialize, tools/list, tools/call, and reject mutating tool)
	recTools := doReq(fx.podA, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
	}, true)
	if recTools.Code != http.StatusOK {
		t.Fatalf("POST /mcp tools/list failed: %d", recTools.Code)
	}
	for _, requiredTool := range []string{"list_repos", "get_deployment_state", "list_incidents", "get_report", "query_topology"} {
		if !strings.Contains(recTools.Body.String(), requiredTool) {
			t.Fatalf("expected read-only MCP tool %s in tools/list: %s", requiredTool, recTools.Body.String())
		}
	}
	recMut := doReq(fx.podA, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/call",
		"params": map[string]any{"name": "rollback_deployment", "arguments": map[string]any{}},
	}, true)
	if !strings.Contains(recMut.Body.String(), "not permitted on read-only SRE /mcp") {
		t.Fatalf("expected read-only MCP to block mutating tool, got %s", recMut.Body.String())
	}

	// 6. Heartbeat publishes adk-orchestrator + 4 infra health keys into aiops_health KV
	if err := fx.podA.PublishHeartbeatOnce(ctx); err != nil {
		t.Fatalf("PublishHeartbeatOnce: %v", err)
	}
	for _, key := range []string{
		events.HealthKeyOrchestrator,
		events.HealthKeyNATSRaft,
		events.HealthKeyStorageStatus,
		events.HealthKeyBackupStatus,
		events.HealthKeyTLSExpiry,
	} {
		if _, err := fx.bus.Get(ctx, events.BucketHealth, key); err != nil {
			t.Fatalf("expected aiops_health/%s key after heartbeat: %v", key, err)
		}
	}

	// 7. Verify guardrails package is referenced cleanly (Cosign failure -> 422)
	kp, _ := k8sdeployer.GenerateCosignKeyPair()
	verifier, _ := guardrails.NewImageVerifier(guardrails.ImageVerificationOptions{PublicKeyPEM: kp.PublicKeyPEM, IgnoreTlog: true})
	fx.podA.policy = guardrails.NewInProcessPolicyEngine(verifier)
	recCosign := doReq(fx.podA, http.MethodPost, "/api/v1/repos/admin/go-gateway-svc/envs/prod/promote", map[string]any{
		"commit_sha":   "badtag",
		"image_digest": "gitea.demo.test/admin/go-gateway-svc:latest",
	}, true)
	if recCosign.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 COSIGN_VERIFICATION_FAILED for :latest in prod, got %d body=%s", recCosign.Code, recCosign.Body.String())
	}
}

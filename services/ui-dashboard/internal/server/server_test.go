package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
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

type testHarness struct {
	server        *server.Server
	httpServer    *httptest.Server
	mockBus       *events.MemoryMock
	poller        *deadman.Poller
	sessions      *auth.SessionStore
	orchestrator  *httptest.Server
	clock         func() time.Time
	advanceClock  func(time.Duration)
	orchHitCount  atomic.Int64
	lastOrchAuth  atomic.Value
	lastOrchOpID  atomic.Value
	lastOrchTrace atomic.Value
	lastOrchPath  atomic.Value
	lastOrchQuery atomic.Value
	lastOrchCook  atomic.Value
}

func newTestHarness(t *testing.T, baseDomain string, sseKeepalive time.Duration, sseBuf int, sseMinSeq uint64) *testHarness {
	t.Helper()

	var mu sync.Mutex
	cur := time.Date(2026, 12, 7, 19, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}
	advanceFn := func(d time.Duration) {
		mu.Lock()
		cur = cur.Add(d)
		mu.Unlock()
	}

	h := &testHarness{
		clock:        nowFn,
		advanceClock: advanceFn,
	}

	// Ensure OTel W3C propagator is initialized for traceparent propagation assertions.
	_, shutdown, err := telemetry.InitTracer(context.Background(), telemetry.TracerConfig{
		ServiceName: "ui-dashboard-test",
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	t.Cleanup(func() { _ = shutdown(context.Background()) })

	h.orchestrator = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.orchHitCount.Add(1)
		h.lastOrchAuth.Store(r.Header.Get("Authorization"))
		h.lastOrchOpID.Store(r.Header.Get("X-Operator-ID"))
		h.lastOrchTrace.Store(r.Header.Get("traceparent"))
		h.lastOrchPath.Store(r.URL.Path)
		h.lastOrchQuery.Store(r.URL.RawQuery)
		h.lastOrchCook.Store(r.Header.Get("Cookie"))

		switch {
		case strings.HasSuffix(r.URL.Path, "/logs/tail") && r.URL.Query().Get("previous") == "true":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"lines": []map[string]any{
					{"seq": 901, "ts": "2026-12-07T18:59:58Z", "level": "FATAL", "pod": "python-ml-risk-abc", "message": "ZeroDivisionError in scorer.py [REDACTED:SECRET]", "dlp_redacted": true},
				},
				"last_seq": 901,
				"previous": true,
				"source":   "adk-orchestrator-cluster-reader",
			})
		case r.URL.Path == "/api/v1/approvals/APR-881/approve":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":      "CONFLICT_RESOURCE_VERSION",
					"message":   "Approval APR-881 is stale",
					"details":   map[string]any{"expected_rv": "rv-1", "current_rv": "rv-2"},
					"retryable": false,
					"trace_id":  "4bf92f3577b34da6a3ce929d0e0e4736",
				},
			})
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Authorization", "Bearer should-be-stripped-on-response")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":          true,
				"path":        r.URL.Path,
				"operator_id": r.Header.Get("X-Operator-ID"),
			})
		}
	}))
	t.Cleanup(h.orchestrator.Close)

	h.mockBus = events.NewMemoryMock(events.WithMockClock(nowFn))
	t.Cleanup(func() { _ = h.mockBus.Close() })

	reg := prometheus.NewRegistry()
	h.poller = deadman.NewPoller(h.mockBus, deadman.PollerConfig{
		CheckInterval:  20 * time.Millisecond,
		StaleThreshold: 30 * time.Second,
		Clock:          nowFn,
		Registry:       reg,
	})

	h.sessions = auth.NewSessionStore(auth.SessionStoreConfig{
		TTL: 1 * time.Hour,
		Validator: auth.StaticTokenValidator{
			ExpectedToken: "super-secret-operator-token",
		},
		Clock: nowFn,
	})

	distFS, err := uidashboard.DistFS()
	if err != nil {
		t.Fatalf("DistFS: %v", err)
	}

	if sseKeepalive <= 0 {
		sseKeepalive = 15 * time.Second
	}
	if sseBuf <= 0 {
		sseBuf = 128
	}

	cfg := config.Config{
		Port:                  8084,
		BaseDomain:            baseDomain,
		Profile:               "ha",
		OrchestratorURL:       h.orchestrator.URL,
		DeadManCheckInterval:  20 * time.Millisecond,
		DeadManStaleThreshold: 30 * time.Second,
		SSEKeepaliveInterval:  sseKeepalive,
		SSEBufferSize:         sseBuf,
	}

	srv, err := server.New(server.Options{
		Config:    cfg,
		Bus:       h.mockBus,
		Poller:    h.poller,
		Sessions:  h.sessions,
		DistFS:    distFS,
		Registry:  reg,
		SSEMinSeq: sseMinSeq,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	h.server = srv
	h.httpServer = httptest.NewServer(srv)
	t.Cleanup(h.httpServer.Close)
	return h
}

func TestDynamicUIConfigAndStrictCSPNonceInjectionAcrossAll11Routes(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)

	// 1. GET /api/v1/ui-config
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/ui-config", nil)
	h.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("ui-config status=%d body=%s", rec.Code, rec.Body.String())
	}

	var cfgResp config.UIConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &cfgResp); err != nil {
		t.Fatalf("unmarshal ui-config: %v", err)
	}
	if cfgResp.BaseDomain != "ops.internal" {
		t.Fatalf("expected base_domain ops.internal, got %q", cfgResp.BaseDomain)
	}
	if cfgResp.GiteaURL != "https://gitea.ops.internal" ||
		cfgResp.CodeURL != "https://code.ops.internal" ||
		cfgResp.GrafanaURL != "https://grafana.ops.internal" {
		t.Fatalf("unexpected surface URLs: %+v", cfgResp)
	}
	if cfgResp.EnvURLs.Dev != "https://dev.ops.internal" ||
		cfgResp.EnvURLs.Stage != "https://stage.ops.internal" ||
		cfgResp.EnvURLs.Prod != "https://prod.ops.internal" {
		t.Fatalf("unexpected env_urls: %+v", cfgResp.EnvURLs)
	}
	if cfgResp.GrafanaDashboards.RolloutProgress != "aiops-rollout-progress" ||
		cfgResp.GrafanaDashboards.LokiLogs != "aiops-loki-logs" ||
		cfgResp.GrafanaDashboards.NetworkTraffic != "aiops-network-traffic" ||
		cfgResp.GrafanaDashboards.ContractHealth != "aiops-contract-health" {
		t.Fatalf("unexpected grafana_dashboards: %+v", cfgResp.GrafanaDashboards)
	}
	if strings.Contains(rec.Body.String(), "demo.test") {
		t.Fatalf("ui-config must not contain hardcoded demo.test when AIOPS_BASE_DOMAIN=ops.internal")
	}

	// 2. All 11 SPA routes serve dynamic index.html with unique per-request CSP nonce + inline config.
	routes := []string{
		"/",
		"/repos/admin/go-gateway-svc/pipeline",
		"/repos/admin/go-gateway-svc/logs",
		"/dev",
		"/stage",
		"/prod",
		"/code",
		"/grafana",
		"/incidents",
		"/reports",
		"/evals",
	}

	nonceRe := regexp.MustCompile(`script-src 'nonce-([^']+)' 'strict-dynamic'`)
	scriptTagRe := regexp.MustCompile(`(?i)<script\b[^>]*>`)
	seenNonces := make(map[string]bool)

	for _, route := range routes {
		r := httptest.NewRequest(http.MethodGet, route, nil)
		w := httptest.NewRecorder()
		h.server.ServeHTTP(w, r)

		if w.Code != http.StatusOK {
			t.Fatalf("route %s returned status %d", route, w.Code)
		}
		csp := w.Header().Get("Content-Security-Policy")
		matches := nonceRe.FindStringSubmatch(csp)
		if len(matches) != 2 || matches[1] == "" {
			t.Fatalf("route %s missing valid script-src nonce in CSP: %q", route, csp)
		}
		nonce := matches[1]
		if seenNonces[nonce] {
			t.Fatalf("route %s reused CSP nonce %q (must be cryptographic per-request)", route, nonce)
		}
		seenNonces[nonce] = true

		if !strings.Contains(csp, "frame-src https://code.ops.internal https://grafana.ops.internal") {
			t.Fatalf("route %s CSP missing dynamic frame-src: %q", route, csp)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("route %s missing nosniff header", route)
		}
		if w.Header().Get("Referrer-Policy") != "strict-origin-when-cross-origin" {
			t.Fatalf("route %s missing Referrer-Policy", route)
		}
		if w.Header().Get("Permissions-Policy") == "" {
			t.Fatalf("route %s missing Permissions-Policy", route)
		}

		body := w.Body.String()
		if strings.Contains(body, "demo.test") {
			t.Fatalf("route %s leaked demo.test into rendered HTML", route)
		}
		if !strings.Contains(body, `"base_domain":"ops.internal"`) {
			t.Fatalf("route %s did not inject live aiops-config JSON", route)
		}

		scriptTags := scriptTagRe.FindAllString(body, -1)
		if len(scriptTags) < 2 {
			t.Fatalf("route %s expected >=2 <script> tags, got %d", route, len(scriptTags))
		}
		for _, tag := range scriptTags {
			if !strings.Contains(tag, `nonce="`+nonce+`"`) {
				t.Fatalf("route %s script tag missing matching nonce %q: %s", route, nonce, tag)
			}
		}
	}
}

func TestBFFSessionCookieToBearerProxyTranslationAndLogout(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)

	// 1. POST /api/v1/auth/session establishes __Host-aiops_session cookie.
	loginBody := `{"operator_id":"jay","token":"super-secret-operator-token"}`
	loginReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/session", strings.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	h.server.ServeHTTP(loginRec, loginReq)

	if loginRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/auth/session status=%d body=%s", loginRec.Code, loginRec.Body.String())
	}
	if strings.Contains(loginRec.Body.String(), "super-secret-operator-token") {
		t.Fatal("POST /api/v1/auth/session leaked Bearer token in JSON response")
	}

	setCookie := loginRec.Header().Get("Set-Cookie")
	for _, want := range []string{"__Host-aiops_session=", "HttpOnly", "Secure", "SameSite=Lax", "Path=/"} {
		if !strings.Contains(setCookie, want) {
			t.Fatalf("Set-Cookie %q missing %q", setCookie, want)
		}
	}

	resCookies := loginRec.Result().Cookies()
	if len(resCookies) != 1 || resCookies[0].Name != auth.CookieNameProd {
		t.Fatalf("unexpected cookies: %+v", resCookies)
	}
	sessionCookie := resCookies[0]

	// 2. GET /api/v1/auth/session returns authenticated:true without exposing token.
	checkReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	checkReq.AddCookie(sessionCookie)
	checkRec := httptest.NewRecorder()
	h.server.ServeHTTP(checkRec, checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/auth/session status=%d", checkRec.Code)
	}
	if !strings.Contains(checkRec.Body.String(), `"authenticated":true`) || !strings.Contains(checkRec.Body.String(), `"operator_id":"jay"`) {
		t.Fatalf("unexpected auth status body: %s", checkRec.Body.String())
	}
	if strings.Contains(checkRec.Body.String(), "super-secret-operator-token") {
		t.Fatal("GET /api/v1/auth/session leaked Bearer token")
	}

	// 3. Reverse-proxied /api/v1/* translates cookie -> Authorization: Bearer + X-Operator-ID + W3C traceparent.
	proxyReq := httptest.NewRequest(http.MethodPost, "/api/v1/repos/create", strings.NewReader(`{"repo":"demo"}`))
	proxyReq.AddCookie(sessionCookie)
	proxyReq.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	proxyRec := httptest.NewRecorder()
	h.server.ServeHTTP(proxyRec, proxyReq)

	if proxyRec.Code != http.StatusOK {
		t.Fatalf("proxied request status=%d body=%s", proxyRec.Code, proxyRec.Body.String())
	}
	if got := h.lastOrchAuth.Load(); got != "Bearer super-secret-operator-token" {
		t.Fatalf("expected Authorization Bearer translated upstream, got %v", got)
	}
	if got := h.lastOrchOpID.Load(); got != "jay" {
		t.Fatalf("expected X-Operator-ID=jay upstream, got %v", got)
	}
	if got, _ := h.lastOrchTrace.Load().(string); !strings.Contains(got, "4bf92f3577b34da6a3ce929d0e0e4736") {
		t.Fatalf("expected W3C traceparent propagated upstream, got %q", got)
	}
	if got, _ := h.lastOrchCook.Load().(string); strings.Contains(got, "__Host-aiops_session") {
		t.Fatalf("expected BFF session cookie stripped from upstream Cookie header, got %q", got)
	}
	if proxyRec.Header().Get("Authorization") != "" {
		t.Fatal("reverse proxy must strip Authorization header from downstream responses")
	}

	// 4. Structured error envelope preservation on proxied 409 CONFLICT_RESOURCE_VERSION.
	errReq := httptest.NewRequest(http.MethodPost, "/api/v1/approvals/APR-881/approve", strings.NewReader(`{}`))
	errReq.AddCookie(sessionCookie)
	errRec := httptest.NewRecorder()
	h.server.ServeHTTP(errRec, errReq)
	if errRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 preserved, got %d", errRec.Code)
	}
	var env server.ErrorEnvelope
	if err := json.Unmarshal(errRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal proxied error envelope: %v", err)
	}
	if env.Error.Code != "CONFLICT_RESOURCE_VERSION" || env.Error.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("unexpected proxied error envelope: %+v", env)
	}

	// 5. DELETE /api/v1/auth/session revokes session and clears cookie.
	delReq := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/session", nil)
	delReq.AddCookie(sessionCookie)
	delRec := httptest.NewRecorder()
	h.server.ServeHTTP(delRec, delReq)
	if delRec.Code != http.StatusNoContent {
		t.Fatalf("DELETE session expected 204, got %d", delRec.Code)
	}
	if !strings.Contains(delRec.Header().Get("Clear-Site-Data"), `"cookies"`) {
		t.Fatalf("expected Clear-Site-Data header, got %q", delRec.Header().Get("Clear-Site-Data"))
	}

	// Session is now revoked.
	postDelReq := httptest.NewRequest(http.MethodGet, "/api/v1/auth/session", nil)
	postDelReq.AddCookie(sessionCookie)
	postDelRec := httptest.NewRecorder()
	h.server.ServeHTTP(postDelRec, postDelReq)
	if !strings.Contains(postDelRec.Body.String(), `"authenticated":false`) {
		t.Fatalf("expected revoked session to report authenticated:false, got %s", postDelRec.Body.String())
	}
}

func TestSnapshotAll11BucketsAndDeadManSwitchKeepsKVLive(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)
	ctx := context.Background()

	// Seed every single one of the 11 canonical KV buckets.
	hb, _ := json.Marshal(map[string]any{"service": "adk-orchestrator", "status": "healthy", "last_beat_unix": h.clock().Unix()})
	seedData := map[string]map[string][]byte{
		events.BucketHealth:        {events.HealthKeyOrchestrator: hb, events.HealthKeyNATSRaft: []byte(`{"status":"healthy"}`)},
		events.BucketRepos:         {"admin.go-gateway-svc": []byte(`{"owner":"admin","repo":"go-gateway-svc","state":"active"}`)},
		events.BucketDeployments:   {"dev.admin.go-gateway-svc": []byte(`{"sha":"a1b2c3d","ready":true}`)},
		events.BucketCanaries:      {"stage.admin.go-gateway-svc": []byte(`{"canary_weight":50}`)},
		events.BucketDrift:         {"dev.admin.go-gateway-svc": []byte(`{"drifted":false}`)},
		events.BucketIntercepts:    {"dev.admin.node-orders-svc": []byte(`{"active":true,"agent":"telepresence"}`)},
		events.BucketApprovals:     {"APR-881": []byte(`{"approval_id":"APR-881","env":"prod"}`)},
		events.BucketSyncTrains:    {"TRAIN-18": []byte(`{"train_id":"TRAIN-18","status":"open"}`)},
		events.BucketIncidents:     {"INC-402": []byte(`{"id":"INC-402","severity":"critical"}`)},
		events.BucketWorkspaceSync: {"admin.go-gateway-svc": []byte(`{"synced":true}`)},
		events.BucketLeases:        {"lease.dev.admin.go-gateway-svc": []byte(`{"holder_id":"orch-1"}`)},
	}
	for bucket, kvs := range seedData {
		for k, v := range kvs {
			if _, err := h.mockBus.Put(ctx, bucket, k, v); err != nil {
				t.Fatalf("seed %s/%s: %v", bucket, k, err)
			}
		}
	}

	// 1. Fresh heartbeat -> dead_man_alert=false, all 11 buckets present.
	h.poller.CheckOnce(ctx)
	rec := httptest.NewRecorder()
	h.server.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/state/snapshot", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("snapshot status=%d body=%s", rec.Code, rec.Body.String())
	}

	var snap server.SnapshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if snap.DeadManAlert || snap.OrchestratorAgeSeconds != 0 {
		t.Fatalf("expected healthy dead-man status, got alert=%v age=%d", snap.DeadManAlert, snap.OrchestratorAgeSeconds)
	}
	if len(snap.Buckets) != 11 {
		t.Fatalf("expected all 11 KV buckets in snapshot, got %d", len(snap.Buckets))
	}
	for _, b := range events.AllKVBuckets() {
		if len(snap.Buckets[b]) == 0 {
			t.Fatalf("expected non-empty bucket %q in snapshot", b)
		}
	}

	// 2. Advance clock past > 30s -> Dead-Man's Switch triggers while all 11 KV buckets stay live!
	h.advanceClock(35 * time.Second)
	h.poller.CheckOnce(ctx)

	rec2 := httptest.NewRecorder()
	h.server.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/api/v1/state/snapshot", nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("snapshot during dead-man alert expected 200, got %d", rec2.Code)
	}
	var snap2 server.SnapshotResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &snap2); err != nil {
		t.Fatalf("unmarshal snapshot2: %v", err)
	}
	if !snap2.DeadManAlert || snap2.OrchestratorAgeSeconds != 35 || snap2.DeadMan.Status != deadman.StatusUnreachable {
		t.Fatalf("expected dead_man_alert=true age=35, got %+v", snap2.DeadMan)
	}
	if len(snap2.Repos) != 1 || len(snap2.Approvals) != 1 || len(snap2.Buckets) != 11 {
		t.Fatalf("expected all 11 KV buckets to stay live during dead-man alert")
	}

	// /readyz stays 200 (degraded_readonly) so UI remains available for operators.
	readyRec := httptest.NewRecorder()
	h.server.ServeHTTP(readyRec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if readyRec.Code != http.StatusOK || !strings.Contains(readyRec.Body.String(), `"dead_man_alert":true`) {
		t.Fatalf("expected readyz 200 with dead_man_alert:true, got %d %s", readyRec.Code, readyRec.Body.String())
	}
}

func TestLogsTailZeroRBACSplit(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)
	ctx := context.Background()

	// Seed JetStream AIOPS_LOGS for admin/python-ml-risk-svc in dev.
	for i := 1; i <= 3; i++ {
		payload := map[string]any{
			"level":   "ERROR",
			"pod":     "python-ml-risk-7d8c",
			"message": "request failed for user alice@example.com",
		}
		if _, err := h.mockBus.PublishJSON(ctx, events.LogLevelSubject("dev", "admin", "python-ml-risk-svc", "error"), payload); err != nil {
			t.Fatalf("publish log %d: %v", i, err)
		}
	}

	// 1. previous=false -> served directly from JetStream AIOPS_LOGS (ZERO hits to orchestrator!).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/repos/admin/python-ml-risk-svc/logs/tail?env=dev&limit=200&previous=false", nil)
	h.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("logs/tail previous=false status=%d body=%s", rec.Code, rec.Body.String())
	}
	if h.orchHitCount.Load() != 0 {
		t.Fatalf("previous=false MUST NOT hit adk-orchestrator, got %d hits", h.orchHitCount.Load())
	}
	var tailResp server.LogTailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tailResp); err != nil {
		t.Fatalf("unmarshal log tail: %v", err)
	}
	if len(tailResp.Lines) != 3 || tailResp.Previous {
		t.Fatalf("unexpected log tail response: %+v", tailResp)
	}
	// Boundary #2 DLP from pkg/events scrubbed PII email automatically!
	if !strings.Contains(tailResp.Lines[0].Message, "[REDACTED:PII:EMAIL]") || !tailResp.Lines[0].DLPRedacted {
		t.Fatalf("expected DLP-redacted message from JetStream, got %+v", tailResp.Lines[0])
	}

	// 2. previous=true ("Jump to Crash") -> reverse-proxied to adk-orchestrator with translated auth headers!
	sess, err := h.sessions.ValidateAndCreate(ctx, "sre-bob", "super-secret-operator-token")
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	crashReq := httptest.NewRequest(http.MethodGet, "/api/v1/repos/admin/python-ml-risk-svc/logs/tail?env=dev&limit=200&previous=true", nil)
	crashReq.AddCookie(&http.Cookie{Name: auth.CookieNameProd, Value: sess.ID})
	crashRec := httptest.NewRecorder()
	h.server.ServeHTTP(crashRec, crashReq)

	if crashRec.Code != http.StatusOK {
		t.Fatalf("logs/tail previous=true status=%d body=%s", crashRec.Code, crashRec.Body.String())
	}
	if h.orchHitCount.Load() != 1 {
		t.Fatalf("previous=true MUST proxy to adk-orchestrator, got %d hits", h.orchHitCount.Load())
	}
	if got := h.lastOrchAuth.Load(); got != "Bearer super-secret-operator-token" {
		t.Fatalf("expected translated Bearer token on crash tail proxy, got %v", got)
	}
	if got := h.lastOrchOpID.Load(); got != "sre-bob" {
		t.Fatalf("expected X-Operator-ID=sre-bob on crash tail proxy, got %v", got)
	}
	if !strings.Contains(crashRec.Body.String(), `"previous":true`) || !strings.Contains(crashRec.Body.String(), "adk-orchestrator-cluster-reader") {
		t.Fatalf("unexpected crash tail proxy body: %s", crashRec.Body.String())
	}
}

func TestChaosForbiddenInProdDefensivelyBlockedBeforeProxy(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)

	// POST /api/v1/chaos/prod/... MUST return 403 CHAOS_FORBIDDEN_IN_PROD without hitting orchestrator.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/chaos/prod/admin/go-gateway-svc", strings.NewReader(`{"scenario":"http_500_burst"}`))
	rec := httptest.NewRecorder()
	h.server.ServeHTTP(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for prod chaos, got %d", rec.Code)
	}
	if h.orchHitCount.Load() != 0 {
		t.Fatalf("prod chaos must be rejected defensively BEFORE proxying, got %d upstream hits", h.orchHitCount.Load())
	}
	var env server.ErrorEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal 403 error: %v", err)
	}
	if env.Error.Code != "CHAOS_FORBIDDEN_IN_PROD" {
		t.Fatalf("expected CHAOS_FORBIDDEN_IN_PROD, got %+v", env.Error)
	}

	// Non-prod chaos proxies cleanly.
	devReq := httptest.NewRequest(http.MethodPost, "/api/v1/chaos/dev/admin/go-gateway-svc", strings.NewReader(`{"scenario":"http_500_burst"}`))
	devRec := httptest.NewRecorder()
	h.server.ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusOK || h.orchHitCount.Load() != 1 {
		t.Fatalf("expected dev chaos to proxy cleanly, code=%d hits=%d", devRec.Code, h.orchHitCount.Load())
	}
}

func TestSSEStreamFilteringKeepaliveDeadManAndResyncRequired(t *testing.T) {
	// Configure fast 40ms keepalive and SSEMinSeq=10 so Last-Event-ID=5 triggers resync_required.
	h := newTestHarness(t, "ops.internal", 40*time.Millisecond, 16, 10)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Seed one entry so SnapshotAll has HeadSeq >= 1.
	_, _ = h.mockBus.Put(ctx, events.BucketDeployments, "dev.admin.go-gateway-svc", []byte(`{"env":"dev","owner":"admin","repo":"go-gateway-svc","sha":"1111111"}`))

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		h.httpServer.URL+"/api/v1/events/stream?buckets=aiops_deployments&env=dev&repo=go-gateway-svc", nil)
	if err != nil {
		t.Fatalf("new SSE req: %v", err)
	}
	req.Header.Set("Last-Event-ID", "5")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect SSE: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("expected text/event-stream, got %q", ct)
	}

	linesCh := make(chan string, 128)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			linesCh <- scanner.Text()
		}
		close(linesCh)
	}()

	// Trigger live KV updates (one matching dev/go-gateway-svc, one filtered out for stage/other-svc),
	// plus a Dead-Man's Switch transition.
	go func() {
		time.Sleep(25 * time.Millisecond)
		_, _ = h.mockBus.Put(context.Background(), events.BucketDeployments, "stage.admin.other-svc", []byte(`{"env":"stage","owner":"admin","repo":"other-svc","sha":"skip"}`))
		_, _ = h.mockBus.Put(context.Background(), events.BucketDeployments, "dev.admin.go-gateway-svc", []byte(`{"env":"dev","owner":"admin","repo":"go-gateway-svc","sha":"2222222"}`))
		h.advanceClock(35 * time.Second)
		h.poller.CheckOnce(context.Background())
	}()

	var sawResync, sawKeepalive, sawDeployUpdate, sawDeadMan, sawFilteredOut bool
	var buf bytes.Buffer

	timeout := time.After(3 * time.Second)
	for !(sawResync && sawKeepalive && sawDeployUpdate && sawDeadMan) {
		select {
		case line, ok := <-linesCh:
			if !ok {
				t.Fatalf("SSE stream closed prematurely; collected:\n%s", buf.String())
			}
			buf.WriteString(line + "\n")
			if line == ": keepalive" {
				sawKeepalive = true
			}
			if line == "event: resync_required" {
				sawResync = true
			}
			if strings.Contains(line, `"sha":"2222222"`) {
				sawDeployUpdate = true
			}
			if line == "event: dead_man_status" {
				sawDeadMan = true
			}
			if strings.Contains(line, `"sha":"skip"`) {
				sawFilteredOut = true
			}
		case <-timeout:
			t.Fatalf("SSE timed out (resync=%v keepalive=%v deploy=%v deadman=%v); stream:\n%s",
				sawResync, sawKeepalive, sawDeployUpdate, sawDeadMan, buf.String())
		}
	}
	if sawFilteredOut {
		t.Fatalf("SSE leaked filtered-out stage/other-svc event:\n%s", buf.String())
	}
	cancel()
	_, _ = io.Copy(io.Discard, resp.Body)
}

func TestLivezReadyzAndMetrics(t *testing.T) {
	h := newTestHarness(t, "ops.internal", 0, 0, 0)

	liveRec := httptest.NewRecorder()
	h.server.ServeHTTP(liveRec, httptest.NewRequest(http.MethodGet, "/livez", nil))
	if liveRec.Code != http.StatusOK {
		t.Fatalf("/livez status=%d", liveRec.Code)
	}

	metricsRec := httptest.NewRecorder()
	h.server.ServeHTTP(metricsRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if metricsRec.Code != http.StatusOK {
		t.Fatalf("/metrics status=%d", metricsRec.Code)
	}
	if !strings.Contains(metricsRec.Body.String(), "aiops_ui_http_requests_total") {
		t.Fatalf("expected Prometheus metrics output, got:\n%s", metricsRec.Body.String())
	}
}

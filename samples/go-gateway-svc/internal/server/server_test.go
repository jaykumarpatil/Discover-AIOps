package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/discover-aiops/go-gateway-svc/internal/config"
	"github.com/discover-aiops/go-gateway-svc/internal/server"
	"github.com/discover-aiops/go-gateway-svc/internal/telemetry"
)

func initTestTracer(t *testing.T) {
	t.Helper()
	shutdown, err := telemetry.InitTracer(context.Background(), "go-gateway-svc", "dev", "")
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	t.Cleanup(func() { _ = shutdown(context.Background()) })
}

func newTestConfig(env, ordersURL, invURL string) config.Config {
	return config.Config{
		AppEnv:              env,
		ServiceName:         "go-gateway-svc",
		HTTPAddr:            ":8080",
		AdminAddr:           ":6060",
		OrdersServiceURL:    ordersURL,
		InventoryServiceURL: invURL,
		InboundTimeout:      8 * time.Second,
		OrdersTimeout:       2500 * time.Millisecond,
		OrdersMaxRetries:    1,
		OrdersBackoff:       10 * time.Millisecond,
		InventoryTimeout:    800 * time.Millisecond,
		InventoryMaxRetries: 1,
		InventoryBackoff:    10 * time.Millisecond,
	}
}

func TestChaosExcludedInProd(t *testing.T) {
	initTestTracer(t)

	app, err := server.New(newTestConfig("prod", "http://127.0.0.1:1", "http://127.0.0.1:1"), server.Options{})
	if err != nil {
		t.Fatalf("server.New(prod): %v", err)
	}
	defer app.Close()

	if app.Chaos != nil {
		t.Fatalf("expected Chaos controller to be nil in prod")
	}
	if app.Validator != nil {
		t.Fatalf("expected runtime Validator to be nil in prod")
	}

	chaosPaths := []string{
		"/chaos/error",
		"/chaos/500",
		"/chaos/latency",
		"/chaos/leak",
		"/chaos/oom",
		"/chaos/crash",
		"/chaos/reset",
	}
	for _, p := range chaosPaths {
		req := httptest.NewRequest(http.MethodPost, p, strings.NewReader(`{}`))
		rec := httptest.NewRecorder()
		app.PublicHandler.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("APP_ENV=prod %s: expected 404, got %d (body=%s)", p, rec.Code, rec.Body.String())
		}
	}
}

func TestChaosWorksInDevAndStage(t *testing.T) {
	initTestTracer(t)

	for _, env := range []string{"dev", "stage"} {
		t.Run(env, func(t *testing.T) {
			var crashCalled atomic.Int32
			app, err := server.New(
				newTestConfig(env, "http://127.0.0.1:1", "http://127.0.0.1:1"),
				server.Options{ExitFn: func(code int) { crashCalled.Store(int32(code)) }},
			)
			if err != nil {
				t.Fatalf("server.New(%s): %v", env, err)
			}
			defer app.Close()

			// 1. /chaos/error -> 500
			rec := httptest.NewRecorder()
			app.PublicHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos/error", strings.NewReader(`{}`)))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("expected 500 from /chaos/error in %s, got %d", env, rec.Code)
			}

			// 2. /chaos/latency -> 200 after delay
			rec = httptest.NewRecorder()
			app.PublicHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos/latency", strings.NewReader(`{"ms":15}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 from /chaos/latency in %s, got %d", env, rec.Code)
			}

			// 3. /chaos/leak + /chaos/reset -> bounded and clearable
			rec = httptest.NewRecorder()
			app.PublicHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos/leak", strings.NewReader(`{"goroutines":4,"mb":1}`)))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 from /chaos/leak in %s, got %d", env, rec.Code)
			}
			g, mb, _, _ := app.Chaos.Stats()
			if g != 4 || mb != 1 {
				t.Fatalf("expected 4 goroutines and 1 MB leaked, got g=%d mb=%d", g, mb)
			}

			rec = httptest.NewRecorder()
			app.PublicHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos/reset", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("expected 200 from /chaos/reset in %s, got %d", env, rec.Code)
			}
			g, mb, _, _ = app.Chaos.Stats()
			if g != 0 || mb != 0 {
				t.Fatalf("expected 0 leaked resources after reset, got g=%d mb=%d", g, mb)
			}

			// 4. /chaos/crash invokes ExitFn safely without killing test runner
			rec = httptest.NewRecorder()
			app.PublicHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos/crash", nil))
			if rec.Code != http.StatusAccepted {
				t.Fatalf("expected 202 from /chaos/crash in %s, got %d", env, rec.Code)
			}
			deadline := time.Now().Add(500 * time.Millisecond)
			for crashCalled.Load() == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if crashCalled.Load() != 1 {
				t.Fatalf("expected ExitFn(1) to be invoked on /chaos/crash")
			}
		})
	}
}

func TestCheckoutTracePropagationAndRelativeLinks(t *testing.T) {
	initTestTracer(t)

	var (
		mu             sync.Mutex
		invTraceparent string
		invBaggage     string
		ordTraceparent string
		ordBaggage     string
	)

	invSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		invTraceparent = r.Header.Get("Traceparent")
		invBaggage = r.Header.Get("Baggage")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/livez" {
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		_, _ = w.Write([]byte(`{"sku":"SKU-100","available_stock":25}`))
	}))
	defer invSrv.Close()

	ordSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ordTraceparent = r.Header.Get("Traceparent")
		ordBaggage = r.Header.Get("Baggage")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/livez":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/orders":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"order_id":"ord-123","customer_id":"cust-1","sku":"SKU-100","quantity":2,"amount_cents":4900,"currency":"USD","status":"confirmed","risk_score":0.12,"risk_decision":"allow"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/orders":
			_, _ = w.Write([]byte(`{"orders":[{"order_id":"ord-123","customer_id":"cust-1","sku":"SKU-100","quantity":2,"amount_cents":4900,"currency":"USD","status":"confirmed"}],"count":1}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ordSrv.Close()

	app, err := server.New(newTestConfig("dev", ordSrv.URL, invSrv.URL), server.Options{})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}

	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	body := bytes.NewBufferString(`{"customer_id":"cust-1","sku":"SKU-100","quantity":2,"amount_cents":4900,"currency":"USD"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/checkout", body)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("traceparent", "00-"+incomingTraceID+"-00f067aa0ba902b7-01")
	req.Header.Set("baggage", "tenant=acme,env=dev")

	rec := httptest.NewRecorder()
	app.PublicHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 from /api/checkout, got %d: %s", rec.Code, rec.Body.String())
	}

	var checkoutResp struct {
		OrderID string            `json:"order_id"`
		Links   map[string]string `json:"links"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &checkoutResp); err != nil {
		t.Fatalf("decode checkout response: %v", err)
	}
	if checkoutResp.OrderID != "ord-123" {
		t.Fatalf("unexpected order_id: %q", checkoutResp.OrderID)
	}
	for name, href := range checkoutResp.Links {
		if strings.HasPrefix(href, "/") || strings.Contains(href, "://") {
			t.Errorf("link %q=%q must be relative for Gateway API ReplacePrefixMatch", name, href)
		}
	}

	mu.Lock()
	gotInvTP, gotOrdTP := invTraceparent, ordTraceparent
	gotInvBag, gotOrdBag := invBaggage, ordBaggage
	mu.Unlock()

	if !strings.Contains(gotInvTP, incomingTraceID) {
		t.Errorf("java-inventory-svc did not receive propagated trace ID %s; got %q", incomingTraceID, gotInvTP)
	}
	if !strings.Contains(gotOrdTP, incomingTraceID) {
		t.Errorf("node-orders-svc did not receive propagated trace ID %s; got %q", incomingTraceID, gotOrdTP)
	}
	if !strings.Contains(gotInvBag, "tenant=acme") || !strings.Contains(gotOrdBag, "tenant=acme") {
		t.Errorf("baggage not propagated: inv=%q ord=%q", gotInvBag, gotOrdBag)
	}

	// Verify GET /api/orders & /readyz & /livez & /metrics
	for _, tc := range []struct {
		path   string
		status int
	}{
		{"/livez", http.StatusOK},
		{"/readyz", http.StatusOK},
		{"/api/orders", http.StatusOK},
		{"/metrics", http.StatusOK},
		{"/openapi.yaml", http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodGet, tc.path, nil)
		w := httptest.NewRecorder()
		app.PublicHandler.ServeHTTP(w, r)
		if w.Code != tc.status {
			t.Errorf("GET %s: expected %d, got %d (body=%s)", tc.path, tc.status, w.Code, w.Body.String())
		}
	}

	// Drain async validator and confirm 0 contract violations for schema-compliant responses.
	app.Close()
	if got := testutil.CollectAndCount(app.Metrics.ContractViolations); got != 0 {
		t.Errorf("expected 0 contract violation series on valid responses, got %d", got)
	}
}

func TestAdminPprofEndpointAndMetrics(t *testing.T) {
	initTestTracer(t)

	app, err := server.New(newTestConfig("dev", "http://127.0.0.1:1", "http://127.0.0.1:1"), server.Options{})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	defer app.Close()

	rec := httptest.NewRecorder()
	app.AdminHandler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from admin /debug/pprof/, got %d", rec.Code)
	}

	recHeap := httptest.NewRecorder()
	app.AdminHandler.ServeHTTP(recHeap, httptest.NewRequest(http.MethodGet, "/debug/pprof/heap?debug=1", nil))
	if recHeap.Code != http.StatusOK {
		t.Fatalf("expected 200 from admin /debug/pprof/heap, got %d", recHeap.Code)
	}
	body, _ := io.ReadAll(recHeap.Body)
	if !strings.Contains(string(body), "heap profile:") {
		t.Errorf("expected pprof heap profile output, got %q", string(body[:min(len(body), 120)]))
	}
}

package server

import (
	"encoding/json"
	"net/http"
	"net/http/pprof"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"

	gogatewaysvc "github.com/discover-aiops/go-gateway-svc"
	"github.com/discover-aiops/go-gateway-svc/internal/chaos"
	"github.com/discover-aiops/go-gateway-svc/internal/config"
	"github.com/discover-aiops/go-gateway-svc/internal/downstream"
	"github.com/discover-aiops/go-gateway-svc/internal/telemetry"
	"github.com/discover-aiops/go-gateway-svc/internal/validator"
)

const maxPprofProfileSeconds = 5

// App wires the public HTTP handler (:8080) and internal admin handler (:6060).
type App struct {
	Config     config.Config
	Metrics    *telemetry.Metrics
	Downstream *downstream.Client
	Validator  *validator.AsyncResponseValidator
	Chaos      *chaos.Controller

	PublicHandler http.Handler
	AdminHandler  http.Handler

	pprofMu sync.Mutex
}

// Options configures optional hooks (e.g., custom exit function for unit tests).
type Options struct {
	ExitFn        func(int)
	BaseTransport http.RoundTripper
}

// New constructs the public and internal admin HTTP handlers for go-gateway-svc.
func New(cfg config.Config, opts Options) (*App, error) {
	metrics := telemetry.NewMetrics()
	ds := downstream.NewClient(cfg, opts.BaseTransport)

	app := &App{
		Config:     cfg,
		Metrics:    metrics,
		Downstream: ds,
	}

	// Non-blocking kin-openapi runtime response validator runs ONLY in dev/stage.
	if !cfg.IsProd() {
		v, err := validator.New(gogatewaysvc.OpenAPISpec, cfg.AppEnv, cfg.ServiceName, metrics.ContractViolations)
		if err != nil {
			return nil, err
		}
		app.Validator = v
		app.Chaos = chaos.NewController(cfg.AppEnv, metrics.ChaosInjectedTotal, opts.ExitFn)
	}

	app.PublicHandler = app.buildPublicHandler()
	app.AdminHandler = app.buildAdminHandler()
	return app, nil
}

// Close flushes asynchronous validators and releases any active chaos leaks.
func (a *App) Close() {
	if a.Validator != nil {
		a.Validator.Close()
	}
	if a.Chaos != nil {
		a.Chaos.Reset()
	}
}

func (a *App) buildPublicHandler() http.Handler {
	mux := http.NewServeMux()

	mux.Handle("/livez", a.instrument("/livez", http.HandlerFunc(a.handleLivez)))
	mux.Handle("/readyz", a.instrument("/readyz", http.HandlerFunc(a.handleReadyz)))
	mux.Handle("/metrics", a.Metrics.Handler())
	mux.HandleFunc("/openapi.yaml", a.handleOpenAPI)

	mux.Handle("/api/orders", a.instrument("/api/orders", http.HandlerFunc(a.handleOrders)))
	mux.Handle("/api/checkout", a.instrument("/api/checkout", http.HandlerFunc(a.handleCheckout)))

	// 3-Layer prod Chaos Exclusion (Layer 2):
	// /chaos/* handlers are NEVER registered when APP_ENV == "prod" (returns 404 naturally).
	if !a.Config.IsProd() && a.Chaos != nil {
		a.Chaos.RegisterRoutes(mux)
	}

	return otelhttp.NewHandler(mux, "go-gateway-svc")
}

func (a *App) buildAdminHandler() http.Handler {
	mux := http.NewServeMux()

	// Mutex-guarded pprof endpoints on cluster-internal port :6060 (never routed via Traefik).
	mux.Handle("/debug/pprof/", a.guardPprof(http.HandlerFunc(pprof.Index)))
	mux.Handle("/debug/pprof/cmdline", a.guardPprof(http.HandlerFunc(pprof.Cmdline)))
	mux.Handle("/debug/pprof/symbol", a.guardPprof(http.HandlerFunc(pprof.Symbol)))
	mux.Handle("/debug/pprof/trace", a.guardPprof(http.HandlerFunc(pprof.Trace)))
	mux.Handle("/debug/pprof/heap", a.guardPprof(pprof.Handler("heap")))
	mux.Handle("/debug/pprof/goroutine", a.guardPprof(pprof.Handler("goroutine")))
	mux.Handle("/debug/pprof/profile", a.guardPprof(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sec, err := strconv.Atoi(q.Get("seconds"))
		if err != nil || sec <= 0 || sec > maxPprofProfileSeconds {
			q.Set("seconds", strconv.Itoa(maxPprofProfileSeconds))
			r.URL.RawQuery = q.Encode()
		}
		pprof.Profile(w, r)
	})))

	return mux
}

func (a *App) guardPprof(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.pprofMu.TryLock() {
			writeJSON(w, http.StatusTooManyRequests, map[string]any{
				"error": "another pprof capture is already in progress on this pod",
				"code":  "PPROF_BUSY",
			})
			return
		}
		defer a.pprofMu.Unlock()
		next.ServeHTTP(w, r)
	})
}

func (a *App) instrument(route string, next http.Handler) http.Handler {
	h := next
	if a.Validator != nil {
		h = a.Validator.Middleware(route, h)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		h.ServeHTTP(sr, r)
		a.Metrics.HTTPRequestsTotal.WithLabelValues(r.Method, route, strconv.Itoa(sr.status)).Inc()
		a.Metrics.HTTPRequestLatency.WithLabelValues(r.Method, route).Observe(time.Since(start).Seconds())
	})
}

func (a *App) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/yaml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(gogatewaysvc.OpenAPISpec)
}

func (a *App) handleLivez(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "ok",
		"service":   a.Config.ServiceName,
		"env":       a.Config.AppEnv,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
	})
}

func (a *App) handleReadyz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	checks := map[string]string{
		"node-orders-svc":    "ok",
		"java-inventory-svc": "ok",
	}
	ready := true
	if err := a.Downstream.CheckHealth(r.Context(), a.Config.OrdersServiceURL, a.Config.OrdersTimeout); err != nil {
		checks["node-orders-svc"] = "unreachable"
		ready = false
	}
	if err := a.Downstream.CheckHealth(r.Context(), a.Config.InventoryServiceURL, a.Config.InventoryTimeout); err != nil {
		checks["java-inventory-svc"] = "unreachable"
		ready = false
	}

	status := http.StatusOK
	state := "ready"
	if !ready {
		status = http.StatusServiceUnavailable
		state = "degraded"
	}
	writeJSON(w, status, map[string]any{
		"status":  state,
		"service": a.Config.ServiceName,
		"env":     a.Config.AppEnv,
		"checks":  checks,
	})
}

func (a *App) handleOrders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if a.Chaos != nil && a.Chaos.ApplyFaults(w) {
		return
	}

	resp, err := a.Downstream.ListOrders(r.Context())
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "DOWNSTREAM_ORDERS_ERROR", err.Error())
		return
	}

	// Ensure every order carries relative hypermedia links compatible with ReplacePrefixMatch: /
	for i := range resp.Orders {
		if resp.Orders[i].Links == nil {
			resp.Orders[i].Links = map[string]string{}
		}
		resp.Orders[i].Links["self"] = "api/orders"
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"orders": resp.Orders,
		"count":  len(resp.Orders),
		"links": map[string]string{
			"self":     "api/orders",
			"checkout": "api/checkout",
		},
	})
}

type checkoutRequest struct {
	CustomerID  string `json:"customer_id"`
	SKU         string `json:"sku"`
	Quantity    int    `json:"quantity"`
	AmountCents int    `json:"amount_cents"`
	Currency    string `json:"currency"`
}

func (a *App) handleCheckout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "method not allowed")
		return
	}
	if a.Chaos != nil && a.Chaos.ApplyFaults(w) {
		return
	}

	var req checkoutRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, r, http.StatusBadRequest, "INVALID_JSON", "request body must be valid JSON")
		return
	}
	if strings.TrimSpace(req.CustomerID) == "" || strings.TrimSpace(req.SKU) == "" || req.Quantity < 1 || req.AmountCents < 1 {
		writeError(w, r, http.StatusBadRequest, "INVALID_CHECKOUT", "customer_id, sku, quantity>=1, and amount_cents>=1 are required")
		return
	}
	if req.Currency == "" {
		req.Currency = "USD"
	}

	// Hop 1: Check inventory in java-inventory-svc.
	inv, invStatus, err := a.Downstream.GetInventory(r.Context(), req.SKU)
	if err != nil {
		writeError(w, r, http.StatusBadGateway, "DOWNSTREAM_INVENTORY_ERROR", err.Error())
		return
	}
	if invStatus == http.StatusNotFound || inv.AvailableStock < req.Quantity {
		writeError(w, r, http.StatusConflict, "INSUFFICIENT_INVENTORY", "requested quantity exceeds available stock")
		return
	}

	// Hop 2: Create order in node-orders-svc (which fans out to java-inventory-svc + python-ml-risk-svc).
	order, orderStatus, err := a.Downstream.CreateOrder(r.Context(), downstream.CreateOrderRequest{
		CustomerID:  req.CustomerID,
		SKU:         req.SKU,
		Quantity:    req.Quantity,
		AmountCents: req.AmountCents,
		Currency:    req.Currency,
	})
	if err != nil {
		if orderStatus == http.StatusConflict {
			writeError(w, r, http.StatusConflict, "ORDER_REJECTED", err.Error())
			return
		}
		writeError(w, r, http.StatusBadGateway, "DOWNSTREAM_ORDERS_ERROR", err.Error())
		return
	}

	decision := order.RiskDecision
	if decision == "" {
		decision = "allow"
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"order_id":        order.OrderID,
		"customer_id":     order.CustomerID,
		"sku":             order.SKU,
		"quantity":        order.Quantity,
		"amount_cents":    order.AmountCents,
		"currency":        req.Currency,
		"status":          order.Status,
		"available_stock": inv.AvailableStock,
		"risk_score":      order.RiskScore,
		"risk_decision":   decision,
		"links": map[string]string{
			"self":   "api/checkout",
			"orders": "api/orders",
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	resp := map[string]any{
		"error": msg,
		"code":  code,
	}
	if sc := trace.SpanContextFromContext(r.Context()); sc.HasTraceID() {
		resp["trace_id"] = sc.TraceID().String()
	}
	writeJSON(w, status, resp)
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

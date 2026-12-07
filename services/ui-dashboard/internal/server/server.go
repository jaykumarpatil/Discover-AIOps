package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/auth"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/config"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/deadman"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Options configures the ui-dashboard HTTP BFF Server.
type Options struct {
	Config            config.Config
	Bus               events.Bus
	Poller            *deadman.Poller
	Sessions          *auth.SessionStore
	DistFS            fs.FS
	Registry          *prometheus.Registry
	UpstreamTransport http.RoundTripper
	SSEMinSeq         uint64
	SSEMaxGap         uint64
}

// Server serves the embedded Dark Mode SPA with per-request CSP nonces, BFF session auth,
// JetStream KV snapshots, filtered SSE streams, zero-RBAC log tail split, and reverse proxy
// to adk-orchestrator.
type Server struct {
	cfg       config.Config
	bus       events.Bus
	poller    *deadman.Poller
	sessions  *auth.SessionStore
	distFS    fs.FS
	indexHTML string
	proxy     http.Handler
	mux       *http.ServeMux
	registry  *prometheus.Registry
	sseMinSeq uint64
	sseMaxGap uint64

	httpRequestsTotal *prometheus.CounterVec
	sseClientsGauge   prometheus.Gauge
}

// New constructs a configured ui-dashboard BFF Server.
func New(opts Options) (*Server, error) {
	reg := opts.Registry
	if reg == nil {
		reg = prometheus.NewRegistry()
	}

	var indexHTML string
	if opts.DistFS != nil {
		raw, err := fs.ReadFile(opts.DistFS, "index.html")
		if err != nil {
			return nil, fmt.Errorf("server: read embedded index.html: %w", err)
		}
		indexHTML = string(raw)
	} else {
		indexHTML = `<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><meta name="color-scheme" content="dark"><script id="aiops-config" type="application/json">{}</script><script type="module" src="/app.js"></script></head><body><div id="app"></div></body></html>`
	}

	transport := opts.UpstreamTransport
	if transport == nil {
		var err error
		transport, err = buildUpstreamTransport(opts.Config.TLSCAFile, opts.Config.ProxyTimeout)
		if err != nil {
			return nil, err
		}
	}

	var proxyHandler http.Handler
	if strings.TrimSpace(opts.Config.OrchestratorURL) != "" {
		target, err := url.Parse(opts.Config.OrchestratorURL)
		if err != nil {
			return nil, fmt.Errorf("server: parse orchestrator URL %q: %w", opts.Config.OrchestratorURL, err)
		}
		proxyHandler = newOrchestratorProxy(target, transport, opts.Sessions)
	}

	httpReqs := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "aiops_ui_http_requests_total",
		Help: "Total HTTP requests served by ui-dashboard BFF.",
	}, []string{"method", "status"})
	sseClients := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "aiops_ui_sse_active_clients",
		Help: "Current number of active SSE event stream clients.",
	})
	_ = reg.Register(httpReqs)
	_ = reg.Register(sseClients)

	s := &Server{
		cfg:               opts.Config,
		bus:               opts.Bus,
		poller:            opts.Poller,
		sessions:          opts.Sessions,
		distFS:            opts.DistFS,
		indexHTML:         indexHTML,
		proxy:             proxyHandler,
		mux:               http.NewServeMux(),
		registry:          reg,
		sseMinSeq:         opts.SSEMinSeq,
		sseMaxGap:         opts.SSEMaxGap,
		httpRequestsTotal: httpReqs,
		sseClientsGauge:   sseClients,
	}
	s.registerRoutes()
	return s, nil
}

func (s *Server) registerRoutes() {
	// Probes & Prometheus metrics
	s.mux.HandleFunc("/livez", s.handleLivez)
	s.mux.HandleFunc("/readyz", s.handleReadyz)
	s.mux.Handle("/metrics", promhttp.HandlerFor(s.registry, promhttp.HandlerOpts{}))

	// Native BFF endpoints
	s.mux.HandleFunc("/api/v1/ui-config", s.handleUIConfig)
	s.mux.HandleFunc("/api/v1/auth/session", s.handleAuthSession)
	s.mux.HandleFunc("/api/v1/state/snapshot", s.handleSnapshot)
	s.mux.HandleFunc("/api/v1/events/stream", s.handleSSEStream)
	s.mux.HandleFunc("/api/v1/repos/{owner}/{repo}/logs/tail", s.handleLogsTail)

	// Reverse-proxied control-plane APIs, MCP, and Gitea webhooks
	s.mux.HandleFunc("/api/", s.proxyToOrchestrator)
	s.mux.HandleFunc("/mcp", s.proxyToOrchestrator)
	s.mux.HandleFunc("/webhooks/", s.proxyToOrchestrator)

	// Embedded Dark Mode SPA & static assets
	s.mux.HandleFunc("/", s.handleSPA)
}

// ServeHTTP dispatches requests through the BFF router and records HTTP metrics.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(rec, r)
	s.httpRequestsTotal.WithLabelValues(r.Method, strconv.Itoa(rec.status)).Inc()
}

func (s *Server) buildUIConfigForRequest(r *http.Request) config.UIConfig {
	authStatus := config.AuthStatus{Authenticated: false}
	if s.sessions != nil {
		if sess, ok := s.sessions.LookupRequest(r); ok {
			authStatus = config.AuthStatus{
				Authenticated: true,
				OperatorID:    sess.OperatorID,
			}
		}
	}
	return s.cfg.BuildUIConfig(authStatus)
}

func (s *Server) handleUIConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "GET is required for ui-config.", nil, false)
		return
	}
	SetSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, s.buildUIConfigForRequest(r))
}

func (s *Server) handleAuthSession(w http.ResponseWriter, r *http.Request) {
	SetSecurityHeaders(w)
	w.Header().Set("Cache-Control", "no-store")

	if s.sessions == nil {
		writeError(w, r, http.StatusServiceUnavailable, "AUTH_UNAVAILABLE", "Session store is not initialized.", nil, true)
		return
	}

	switch r.Method {
	case http.MethodGet:
		if sess, ok := s.sessions.LookupRequest(r); ok {
			writeJSON(w, http.StatusOK, config.AuthStatus{
				Authenticated: true,
				OperatorID:    sess.OperatorID,
			})
			return
		}
		writeJSON(w, http.StatusOK, config.AuthStatus{
			Authenticated: false,
			OperatorID:    "",
		})

	case http.MethodPost:
		var req struct {
			OperatorID string `json:"operator_id"`
			Token      string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req); err != nil {
			writeError(w, r, http.StatusBadRequest, "INVALID_JSON", "Request body must be valid JSON.", nil, false)
			return
		}
		if strings.TrimSpace(req.OperatorID) == "" {
			req.OperatorID = strings.TrimSpace(r.Header.Get("X-Operator-ID"))
		}
		if strings.TrimSpace(req.OperatorID) == "" || strings.TrimSpace(req.Token) == "" {
			writeError(w, r, http.StatusBadRequest, "MISSING_CREDENTIALS", "Both operator_id and token are required.", nil, false)
			return
		}

		sess, err := s.sessions.ValidateAndCreate(r.Context(), req.OperatorID, req.Token)
		if err != nil {
			if errors.Is(err, auth.ErrInvalidCredentials) {
				writeError(w, r, http.StatusUnauthorized, "INVALID_CREDENTIALS", "Operator token authentication failed.", nil, false)
				return
			}
			if errors.Is(err, auth.ErrValidatorUnavail) {
				writeError(w, r, http.StatusServiceUnavailable, "ORCHESTRATOR_UNAVAILABLE", "Unable to validate operator token against control plane.", nil, true)
				return
			}
			writeError(w, r, http.StatusInternalServerError, "SESSION_CREATE_FAILED", "Failed to create BFF session.", nil, true)
			return
		}

		s.sessions.SetSessionCookie(w, sess)
		writeJSON(w, http.StatusOK, config.AuthStatus{
			Authenticated: true,
			OperatorID:    sess.OperatorID,
		})

	case http.MethodDelete:
		if sess, ok := s.sessions.LookupRequest(r); ok {
			s.sessions.Delete(sess.ID)
		}
		s.sessions.ClearSessionCookie(w)
		w.Header().Set("Clear-Site-Data", `"cookies", "storage", "cache"`)
		w.WriteHeader(http.StatusNoContent)

	default:
		writeError(w, r, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "Use GET, POST, or DELETE for /api/v1/auth/session.", nil, false)
	}
}

func (s *Server) handleLivez(w http.ResponseWriter, _ *http.Request) {
	SetSecurityHeaders(w)
	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "alive",
		"service": "ui-dashboard",
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleReadyz(w http.ResponseWriter, _ *http.Request) {
	SetSecurityHeaders(w)
	dm := deadman.Status{
		Status:        deadman.StatusHealthy,
		NATSReachable: s.bus != nil,
	}
	if s.poller != nil {
		dm = s.poller.Status()
	}

	// ui-dashboard stays READY even when adk-orchestrator is down (dead_man_alert=true)
	// so operators can still view the crimson Dead-Man's Switch banner and read-only KV state.
	// Return 503 only when NATS itself is completely unreachable.
	httpStatus := http.StatusOK
	statusText := "ready"
	if !dm.NATSReachable {
		httpStatus = http.StatusServiceUnavailable
		statusText = "not_ready"
	} else if dm.DeadManAlert {
		statusText = "degraded_readonly"
	}

	writeJSON(w, httpStatus, map[string]any{
		"status":                   statusText,
		"service":                  "ui-dashboard",
		"nats_reachable":           dm.NATSReachable,
		"dead_man_alert":           dm.DeadManAlert,
		"orchestrator_age_seconds": dm.OrchestratorAgeSeconds,
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Flush() {
	if fl, ok := r.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

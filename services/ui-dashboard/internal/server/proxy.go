package server

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/ui-dashboard/internal/auth"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

func buildUpstreamTransport(caFile string, timeout time.Duration) (http.RoundTripper, error) {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ResponseHeaderTimeout: timeout,
	}

	if caFile != "" {
		pemBytes, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("proxy: read custom CA %q: %w", caFile, err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pemBytes) {
			return nil, fmt.Errorf("proxy: append custom CA %q: invalid PEM", caFile)
		}
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    pool,
		}
	}

	return tr, nil
}

func newOrchestratorProxy(target *url.URL, transport http.RoundTripper, sessions *auth.SessionStore) *httputil.ReverseProxy {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			// Preserve original Host semantics for upstream routing.
			pr.Out.Host = target.Host

			// Translate BFF HttpOnly session cookie into Authorization: Bearer + X-Operator-ID.
			if sessions != nil {
				if sess, ok := sessions.LookupRequest(pr.In); ok {
					pr.Out.Header.Set("Authorization", "Bearer "+sess.Token)
					pr.Out.Header.Set("X-Operator-ID", sess.OperatorID)
					if cleaned := auth.StripSessionCookies(pr.In); cleaned != "" {
						pr.Out.Header.Set("Cookie", cleaned)
					} else {
						pr.Out.Header.Del("Cookie")
					}
				}
			}

			// Propagate W3C traceparent/tracestate/baggage to adk-orchestrator.
			telemetry.InjectTraceContext(pr.In.Context(), propagation.HeaderCarrier(pr.Out.Header))
		},
		Transport: transport,
		ModifyResponse: func(resp *http.Response) error {
			// Defense-in-depth: never reflect Authorization headers back to the browser.
			resp.Header.Del("Authorization")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			SetSecurityHeaders(w)
			writeError(
				w,
				r,
				http.StatusServiceUnavailable,
				"ORCHESTRATOR_UNAVAILABLE",
				"Control plane orchestrator is unreachable.",
				map[string]any{"cause": err.Error()},
				true,
			)
		},
	}
	return proxy
}

// isProdChaosPath detects any request targeting /api/v1/chaos/prod or /api/v1/chaos/prod/...
func isProdChaosPath(p string) bool {
	trimmed := strings.TrimRight(strings.ToLower(strings.TrimSpace(p)), "/")
	return trimmed == "/api/v1/chaos/prod" || strings.HasPrefix(trimmed, "/api/v1/chaos/prod/")
}

func (s *Server) proxyToOrchestrator(w http.ResponseWriter, r *http.Request) {
	// Defensive Layer-1 BFF gate: unconditionally reject chaos calls targeting prod
	// before forwarding anything to adk-orchestrator.
	if isProdChaosPath(r.URL.Path) {
		SetSecurityHeaders(w)
		writeError(
			w,
			r,
			http.StatusForbidden,
			"CHAOS_FORBIDDEN_IN_PROD",
			"Chaos fault injection is strictly forbidden in prod.",
			map[string]any{"env": "prod", "path": r.URL.Path},
			false,
		)
		return
	}

	if s.proxy == nil {
		SetSecurityHeaders(w)
		writeError(
			w,
			r,
			http.StatusServiceUnavailable,
			"ORCHESTRATOR_UNAVAILABLE",
			"Orchestrator upstream URL is not configured.",
			nil,
			true,
		)
		return
	}

	// Extract incoming W3C traceparent and wrap the proxied hop in a child OTel span.
	ctx := telemetry.ExtractTraceContext(r.Context(), propagation.HeaderCarrier(r.Header))
	tracer := otel.Tracer("services/ui-dashboard")
	ctx, span := tracer.Start(
		ctx,
		"bff.proxy "+r.Method+" "+r.URL.Path,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("http.method", r.Method),
			attribute.String("url.path", r.URL.Path),
		),
	)
	defer span.End()

	SetSecurityHeaders(w)
	s.proxy.ServeHTTP(w, r.WithContext(ctx))
}

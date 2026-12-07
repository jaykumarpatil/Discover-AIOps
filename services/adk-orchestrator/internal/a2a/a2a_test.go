package a2a

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"go.opentelemetry.io/otel"
)

func TestA2ACoordinatorDiscoveryAndTraceBearerPropagation(t *testing.T) {
	ctx := context.Background()
	_, shutdown, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "adk-orchestrator-test",
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	defer func() { _ = shutdown(ctx) }()

	var seenAuth, seenTraceparent, seenSkill string
	var srv *httptest.Server

	mux := http.NewServeMux()
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == JSONRPCPath {
			seenAuth = r.Header.Get("Authorization")
			seenTraceparent = r.Header.Get("Traceparent")
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()

	coord, err := NewCoordinator(CoordinatorConfig{
		PublicURL: srv.URL,
		Version:   "1.0.0",
		Handler: func(_ context.Context, skill string, _ json.RawMessage) (any, error) {
			seenSkill = skill
			return map[string]any{"status": "ok", "skill": skill}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewCoordinator: %v", err)
	}
	coord.RegisterRoutes(mux, nil)

	// 1. Verify BOTH /.well-known/agent-card.json AND /.well-known/agent.json (B-02).
	for _, path := range []string{WellKnownAgentCardPath, WellKnownAgentCardCompatPath} {
		resp, err := srv.Client().Get(srv.URL + path)
		if err != nil {
			t.Fatalf("GET %s failed: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s expected 200, got %d", path, resp.StatusCode)
		}
	}

	// 2. Verify A2A v2 Client injects W3C traceparent + internal Bearer token!
	factory := NewPeerClientFactory(PeerClientConfig{
		BearerToken: "internal-secret-tok",
		HTTPClient:  srv.Client(),
	})
	spanCtx, span := otel.Tracer("test").Start(ctx, "dispatch-a2a")
	defer span.End()

	raw, err := factory.InvokeSkill(spanCtx, srv.URL, "orchestrate_release", map[string]any{"repo": "go-gateway-svc"})
	if err != nil {
		t.Fatalf("InvokeSkill failed: %v", err)
	}
	if seenAuth != "Bearer internal-secret-tok" {
		t.Fatalf("expected Bearer auth header, got %q", seenAuth)
	}
	if !strings.HasPrefix(seenTraceparent, "00-") {
		t.Fatalf("expected W3C traceparent header, got %q", seenTraceparent)
	}
	if seenSkill != "orchestrate_release" {
		t.Fatalf("expected skill orchestrate_release, got %q", seenSkill)
	}
	if !strings.Contains(string(raw), "orchestrate_release") {
		t.Fatalf("unexpected A2A response: %s", string(raw))
	}
}

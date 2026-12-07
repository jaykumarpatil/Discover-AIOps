package topology

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestCausalCascadeCollapseAndOTelSpanLinks(t *testing.T) {
	ctx := context.Background()

	// 1. Configure real OTel TracerProvider with RedactingSpanExporter + InMemoryExporter
	// so we can assert actual OTel Span Links (T1 Deploy -> T2 Incident -> T3 Rollback).
	memExp := tracetest.NewInMemoryExporter()
	tp, shutdown, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "incident-engine-test",
		Environment: "dev",
		Exporter:    memExp,
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	defer func() { _ = shutdown(ctx) }()

	// 2. Mock Jaeger /api/dependencies returning Go -> Node -> Python + Java edges.
	jaegerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/dependencies" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []telemetry.DependencyEdge{
				{Parent: "go-gateway-svc", Child: "node-orders-svc", CallCount: 420},
				{Parent: "node-orders-svc", Child: "python-ml-risk-svc", CallCount: 415},
			},
		})
	}))
	defer jaegerSrv.Close()
	jaegerClient := telemetry.NewJaegerClient(jaegerSrv.URL, jaegerSrv.Client())

	// 3. Seed strictly read-only Gitea RepoReader with .aiops.yaml files (adding Java edge).
	giteaMock := giteaadapter.NewMemoryMock()
	giteaMock.SeedRepo("admin", "go-gateway-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`
apiVersion: aiops.io/v1alpha1
service:
  name: go-gateway-svc
  language: go
  port: 8080
  admin_port: 6060
  profiler_path: /debug/pprof
dependencies:
  - service: node-orders-svc
    repo: admin/node-orders-svc
  - service: java-inventory-svc
    repo: admin/java-inventory-svc
`),
	})
	giteaMock.SeedRepo("admin", "node-orders-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`
apiVersion: aiops.io/v1alpha1
service:
  name: node-orders-svc
  language: node
  port: 3001
  admin_port: 3002
  profiler_path: /debug/heap
dependencies:
  - service: python-ml-risk-svc
    repo: admin/python-ml-risk-svc
  - service: java-inventory-svc
    repo: admin/java-inventory-svc
`),
	})
	giteaMock.SeedRepo("admin", "python-ml-risk-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`
apiVersion: aiops.io/v1alpha1
service:
  name: python-ml-risk-svc
  language: python
  port: 8000
  admin_port: 8001
  profiler_path: /debug/memory
dependencies: []
`),
	})
	readOnlyGitea := giteaadapter.WrapReadOnly(giteaMock)

	correlator := NewCorrelator(CorrelatorConfig{
		Jaeger:            jaegerClient,
		RepoReader:        readOnlyGitea,
		CorrelationWindow: 2 * time.Minute,
		Tracer:            tp.Tracer("test-correlator"),
	})

	graph, err := correlator.BuildGraph(ctx, "dev", nil, time.Hour)
	if err != nil {
		t.Fatalf("BuildGraph: %v", err)
	}
	if !graph.DependsOn("go-gateway-svc", "python-ml-risk-svc") {
		t.Fatal("expected transitive edge go-gateway-svc -> python-ml-risk-svc")
	}
	if !graph.DependsOn("go-gateway-svc", "java-inventory-svc") {
		t.Fatal("expected .aiops.yaml edge go-gateway-svc -> java-inventory-svc")
	}

	// 4. Create Deploy Trace Span (T1) for python-ml-risk-svc.
	_, deploySpan := tp.Tracer("test-deployer").Start(ctx, "deploy.python-ml-risk-svc")
	deploySC := deploySpan.SpanContext()
	deploySpan.End()

	now := time.Now().UTC()
	alerts := []AlertSignal{
		{
			Env:        "dev",
			Owner:      "admin",
			Repo:       "go-gateway-svc",
			Service:    "go-gateway-svc",
			SignalType: "slo_fast_burn",
			Severity:   "critical",
			ErrorRate:  0.18,
			BurnRate5m: 180.0,
			Summary:    "HTTP 500 spike on /checkout",
			Timestamp:  now.Add(4 * time.Second),
		},
		{
			Env:        "dev",
			Owner:      "admin",
			Repo:       "node-orders-svc",
			Service:    "node-orders-svc",
			SignalType: "http_500",
			Severity:   "critical",
			ErrorRate:  0.22,
			BurnRate5m: 220.0,
			Summary:    "Upstream risk scoring HTTP 500/502 failures",
			Timestamp:  now.Add(2 * time.Second),
		},
		{
			Env:               "dev",
			Owner:             "admin",
			Repo:              "python-ml-risk-svc",
			Service:           "python-ml-risk-svc",
			SignalType:        "http_500",
			Severity:          "critical",
			ErrorRate:         0.35,
			BurnRate5m:        350.0,
			Summary:           "Unhandled ZeroDivisionError in /risk/score",
			DeploySpanContext: deploySC,
			Timestamp:         now,
		},
	}

	// 5. Collapse all 3 correlated alerts into 1 Root Incident blaming python-ml-risk-svc!
	collapsed := correlator.CollapseAlerts(ctx, alerts)
	if len(collapsed) != 1 {
		t.Fatalf("expected 1 collapsed root incident, got %d: %+v", len(collapsed), collapsed)
	}
	inc := collapsed[0]
	if inc.RootService != "python-ml-risk-svc" {
		t.Fatalf("root_service = %q, want python-ml-risk-svc", inc.RootService)
	}
	wantVictims := []string{"node-orders-svc", "go-gateway-svc"}
	if !reflect.DeepEqual(inc.VictimServices, wantVictims) {
		t.Fatalf("victim_services = %v, want %v", inc.VictimServices, wantVictims)
	}
	wantChain := []string{"go-gateway-svc", "node-orders-svc", "python-ml-risk-svc"}
	if !reflect.DeepEqual(inc.CausalChain, wantChain) {
		t.Fatalf("causal_chain = %v, want %v", inc.CausalChain, wantChain)
	}
	if inc.DeployTraceID != deploySC.TraceID().String() {
		t.Fatalf("deploy_trace_id = %q, want %q", inc.DeployTraceID, deploySC.TraceID().String())
	}
	if inc.IncidentTraceID == "" || !inc.IncidentSpanContext.IsValid() {
		t.Fatalf("expected valid T2 IncidentSpanContext, got trace=%q", inc.IncidentTraceID)
	}

	// 6. Link T2 -> T3 rollback span and verify real OTel span links in exported spans!
	_, rollbackSpan := LinkRollbackSpan(ctx, tp.Tracer("test-rollback"), inc.IncidentSpanContext, inc.RootService, inc.Env)
	rollbackSpan.End()

	spans := memExp.GetSpans()
	foundT1ToT2 := false
	foundT2ToT3 := false
	for _, sp := range spans {
		if sp.Name == "incident.cascade_collapse" {
			for _, lnk := range sp.Links {
				if lnk.SpanContext.TraceID() == deploySC.TraceID() && lnk.SpanContext.SpanID() == deploySC.SpanID() {
					foundT1ToT2 = true
				}
			}
		}
		if sp.Name == "incident.rollback_recommendation" {
			for _, lnk := range sp.Links {
				if lnk.SpanContext.TraceID() == inc.IncidentSpanContext.TraceID() && lnk.SpanContext.SpanID() == inc.IncidentSpanContext.SpanID() {
					foundT2ToT3 = true
				}
			}
		}
	}
	if !foundT1ToT2 {
		t.Fatal("expected OTel Span Link from T1 deploy span to T2 incident span")
	}
	if !foundT2ToT3 {
		t.Fatal("expected OTel Span Link from T2 incident span to T3 rollback span")
	}
}

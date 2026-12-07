package telemetry

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSpanMetricsNetworkObserver(t *testing.T) {
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var result []any

		switch {
		case strings.Contains(q, `status_code="STATUS_CODE_ERROR"`):
			result = []any{
				map[string]any{
					"metric": map[string]string{"service_name": "go-gateway-svc", "peer_service": "node-orders-svc"},
					"value":  []any{1733588600.0, "2.5"},
				},
			}
		case strings.Contains(q, "traces_spanmetrics_calls_total"):
			result = []any{
				map[string]any{
					"metric": map[string]string{"service_name": "go-gateway-svc", "peer_service": "node-orders-svc"},
					"value":  []any{1733588600.0, "50.0"},
				},
				map[string]any{
					"metric": map[string]string{"service_name": "node-orders-svc", "peer_service": "python-ml-risk-svc"},
					"value":  []any{1733588600.0, "40.0"},
				},
			}
		case strings.Contains(q, "traces_spanmetrics_duration_milliseconds_bucket"):
			result = []any{
				map[string]any{
					"metric": map[string]string{"service_name": "go-gateway-svc", "peer_service": "node-orders-svc"},
					"value":  []any{1733588600.0, "142.5"},
				},
			}
		case strings.Contains(q, "coredns_dns_requests_total"):
			result = []any{map[string]any{"metric": map[string]string{}, "value": []any{1733588600.0, "200.0"}}}
		case strings.Contains(q, `rcode="NXDOMAIN"`):
			result = []any{map[string]any{"metric": map[string]string{}, "value": []any{1733588600.0, "4.0"}}}
		case strings.Contains(q, `rcode="SERVFAIL"`):
			result = []any{map[string]any{"metric": map[string]string{}, "value": []any{1733588600.0, "0.5"}}}
		case strings.Contains(q, "coredns_dns_request_duration_seconds_bucket"):
			result = []any{map[string]any{"metric": map[string]string{}, "value": []any{1733588600.0, "0.012"}}}
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result":     result,
			},
		})
	}))
	defer promSrv.Close()

	var obs NetworkObserver = NewSpanMetricsNetworkObserver(NewPromClient(promSrv.URL, promSrv.Client()), nil)

	edges, err := obs.QueryServiceEdges(context.Background(), "prod", 5*time.Minute)
	if err != nil {
		t.Fatalf("QueryServiceEdges() error = %v", err)
	}
	if len(edges) != 2 {
		t.Fatalf("expected 2 edges, got %d", len(edges))
	}
	if edges[0].SourceService != "go-gateway-svc" || edges[0].TargetService != "node-orders-svc" {
		t.Fatalf("unexpected edge[0]: %+v", edges[0])
	}
	if edges[0].RequestsPerSec != 50.0 || math.Abs(edges[0].ErrorRate-0.05) > 1e-6 || edges[0].P99LatencyMs != 142.5 {
		t.Errorf("unexpected edge[0] metrics: %+v", edges[0])
	}

	dns, err := obs.QueryDNSHealth(context.Background(), 5*time.Minute)
	if err != nil {
		t.Fatalf("QueryDNSHealth() error = %v", err)
	}
	if !dns.Healthy || dns.QueriesPerSec != 200.0 || math.Abs(dns.NXDomainRate-0.02) > 1e-6 || math.Abs(dns.ServFailRate-0.0025) > 1e-6 || math.Abs(dns.P99LatencyMs-12.0) > 1e-6 {
		t.Errorf("unexpected DNSHealthSummary: %+v", dns)
	}

	drops, err := obs.QueryPolicyDrops(context.Background(), "prod", 5*time.Minute)
	if err != nil {
		t.Fatalf("QueryPolicyDrops() error = %v", err)
	}
	if drops == nil || len(drops) != 0 {
		t.Fatalf("expected empty non-nil slice in Phase 1-5, got %#v", drops)
	}
}

func TestSpanMetricsNetworkObserverJaegerFallback(t *testing.T) {
	emptyProm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	defer emptyProm.Close()

	jaegerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"parent":"go-gateway-svc","child":"java-inventory-svc","callCount":300}]}`))
	}))
	defer jaegerSrv.Close()

	obs := NewSpanMetricsNetworkObserver(
		NewPromClient(emptyProm.URL, emptyProm.Client()),
		NewJaegerClient(jaegerSrv.URL, jaegerSrv.Client()),
	)

	edges, err := obs.QueryServiceEdges(context.Background(), "dev", 5*time.Minute)
	if err != nil {
		t.Fatalf("QueryServiceEdges() fallback error = %v", err)
	}
	if len(edges) != 1 || edges[0].SourceService != "go-gateway-svc" || edges[0].TargetService != "java-inventory-svc" || edges[0].RequestsPerSec != 1.0 {
		t.Fatalf("unexpected Jaeger fallback edge: %+v", edges)
	}
}

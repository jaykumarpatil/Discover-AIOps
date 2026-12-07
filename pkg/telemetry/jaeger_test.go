package telemetry

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestJaegerClientGetDependencies(t *testing.T) {
	var gotEndTs, gotLookback string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/dependencies" {
			http.NotFound(w, r)
			return
		}
		gotEndTs = r.URL.Query().Get("endTs")
		gotLookback = r.URL.Query().Get("lookback")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"data": [
				{"parent":"go-gateway-svc","child":"node-orders-svc","callCount":120},
				{"parent":"go-gateway-svc","child":"java-inventory-svc","callCount":80},
				{"parent":"node-orders-svc","child":"java-inventory-svc","callCount":95},
				{"parent":"node-orders-svc","child":"python-ml-risk-svc","callCount":95}
			],
			"total": 4,
			"limit": 0,
			"offset": 0,
			"errors": null
		}`))
	}))
	defer srv.Close()

	client := NewJaegerClient(srv.URL, srv.Client())
	end := time.UnixMilli(1733588600000).UTC()
	edges, err := client.GetDependencies(context.Background(), end, 30*time.Minute)
	if err != nil {
		t.Fatalf("GetDependencies() error = %v", err)
	}
	if gotEndTs != "1733588600000" {
		t.Errorf("endTs query = %q, want 1733588600000", gotEndTs)
	}
	if gotLookback != "1800000" {
		t.Errorf("lookback query = %q, want 1800000", gotLookback)
	}
	if len(edges) != 4 {
		t.Fatalf("expected 4 dependency edges, got %d", len(edges))
	}
	if edges[0].Parent != "go-gateway-svc" || edges[0].Child != "node-orders-svc" || edges[0].CallCount != 120 {
		t.Errorf("unexpected edge[0]: %+v", edges[0])
	}

	adj := BuildAdjacencyMap(edges)
	if len(adj["go-gateway-svc"]) != 2 || len(adj["node-orders-svc"]) != 2 {
		t.Errorf("unexpected adjacency map: %+v", adj)
	}
}

func TestJaegerClientErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"code":500,"msg":"storage backend unavailable"}]}`))
	}))
	defer srv.Close()

	client := NewJaegerClient(srv.URL, srv.Client())
	if _, err := client.GetDependencies(context.Background(), time.Now(), time.Hour); err == nil {
		t.Fatal("expected error on Jaeger API error envelope, got nil")
	}
}

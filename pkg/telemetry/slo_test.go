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

func TestEvaluateMultiWindowBurnRate(t *testing.T) {
	cfg := SLOConfig{
		Service:            "go-gateway-svc",
		Env:                "prod",
		AvailabilityTarget: 0.999, // error budget = 0.001
	}

	if b := ComputeErrorBudget(0.999); math.Abs(b-0.001) > 1e-9 {
		t.Fatalf("ComputeErrorBudget(0.999) = %v, want 0.001", b)
	}
	if br := ComputeBurnRate(0.0144, 0.999); math.Abs(br-14.4) > 1e-6 {
		t.Fatalf("ComputeBurnRate(0.0144, 0.999) = %v, want 14.4", br)
	}

	tests := []struct {
		name         string
		r5m, r1h, r6 float64
		wantSeverity BurnRateSeverity
		wantAlert    bool
	}{
		{
			name:         "healthy within budget",
			r5m:          0.0005,
			r1h:          0.0004,
			r6:           0.0002,
			wantSeverity: BurnSeverityOK,
			wantAlert:    false,
		},
		{
			name:         "transient 5m spike only does not page",
			r5m:          0.020, // 20x
			r1h:          0.002, // 2x
			r6:           0.001, // 1x
			wantSeverity: BurnSeverityOK,
			wantAlert:    false,
		},
		{
			name:         "slow burn 1h and 6h >= 6x",
			r5m:          0.007, // 7x
			r1h:          0.0065,
			r6:           0.0062,
			wantSeverity: BurnSeveritySlowBurn,
			wantAlert:    true,
		},
		{
			name:         "fast burn 5m and 1h >= 14.4x",
			r5m:          0.020,  // 20x
			r1h:          0.015,  // 15x
			r6:           0.003,  // 3x
			wantSeverity: BurnSeverityFastBurn,
			wantAlert:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			eval := EvaluateMultiWindowBurnRate(cfg, tc.r5m, tc.r1h, tc.r6)
			if eval.Severity != tc.wantSeverity {
				t.Errorf("Severity = %q, want %q (5m=%.2fx 1h=%.2fx 6h=%.2fx)", eval.Severity, tc.wantSeverity, eval.BurnRate5m, eval.BurnRate1h, eval.BurnRate6h)
			}
			if eval.Alerting != tc.wantAlert {
				t.Errorf("Alerting = %v, want %v", eval.Alerting, tc.wantAlert)
			}
			if len(eval.Windows) != 3 {
				t.Errorf("expected 3 windows (5m, 1h, 6h), got %d", len(eval.Windows))
			}
		})
	}
}

func TestPromClientAndSLOEvaluator(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/query":
			q := r.URL.Query().Get("query")
			val := "0.0005"
			switch {
			case strings.Contains(q, "[5m]"):
				val = "0.018" // 18x burn for 99.9%
			case strings.Contains(q, "[1h]"):
				val = "0.015" // 15x burn for 99.9%
			case strings.Contains(q, "[6h]"):
				val = "0.007" // 7x burn
			case strings.Contains(q, "fail_query"):
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"status":"error","errorType":"bad_data","error":"invalid syntax"}`))
				return
			}
			resp := map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "vector",
					"result": []any{
						map[string]any{
							"metric": map[string]string{"service_name": "node-orders-svc"},
							"value":  []any{1733588600.0, val},
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		case "/api/v1/query_range":
			resp := map[string]any{
				"status": "success",
				"data": map[string]any{
					"resultType": "matrix",
					"result": []any{
						map[string]any{
							"metric": map[string]string{"service_name": "node-orders-svc"},
							"values": []any{
								[]any{1733588000.0, "0.01"},
								[]any{1733588060.0, "0.02"},
							},
						},
					},
				},
			}
			_ = json.NewEncoder(w).Encode(resp)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prom := NewPromClient(srv.URL, srv.Client())

	// QueryRange check
	rangeRes, err := prom.QueryRange(context.Background(), "up", time.Now().Add(-5*time.Minute), time.Now(), time.Minute)
	if err != nil {
		t.Fatalf("QueryRange() error = %v", err)
	}
	if len(rangeRes) != 1 || len(rangeRes[0].Values) != 2 || rangeRes[0].Values[1].Value != 0.02 {
		t.Fatalf("unexpected QueryRange result: %+v", rangeRes)
	}

	// Error status check
	if _, err := prom.Query(context.Background(), "fail_query", time.Time{}); err == nil {
		t.Fatal("expected error for PromQL error response, got nil")
	}

	// Full SLOEvaluator multi-window evaluation
	evalr := NewSLOEvaluator(prom, nil)
	eval, err := evalr.Evaluate(context.Background(), SLOConfig{
		Service:            "node-orders-svc",
		Env:                "stage",
		AvailabilityTarget: 0.999,
	})
	if err != nil {
		t.Fatalf("SLOEvaluator.Evaluate() error = %v", err)
	}
	if eval.Severity != BurnSeverityFastBurn || !eval.Alerting {
		t.Fatalf("expected fast_burn alert, got %+v", eval)
	}
	if math.Abs(eval.BurnRate5m-18.0) > 1e-6 || math.Abs(eval.BurnRate1h-15.0) > 1e-6 || math.Abs(eval.BurnRate6h-7.0) > 1e-6 {
		t.Errorf("unexpected burn rates: 5m=%v 1h=%v 6h=%v", eval.BurnRate5m, eval.BurnRate1h, eval.BurnRate6h)
	}
}

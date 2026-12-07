package validator_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	gogatewaysvc "github.com/discover-aiops/go-gateway-svc"
	"github.com/discover-aiops/go-gateway-svc/internal/telemetry"
	"github.com/discover-aiops/go-gateway-svc/internal/validator"
)

func TestAsyncResponseValidatorDetectsContractViolation(t *testing.T) {
	metrics := telemetry.NewMetrics()
	v, err := validator.New(gogatewaysvc.OpenAPISpec, "dev", "go-gateway-svc", metrics.ContractViolations)
	if err != nil {
		t.Fatalf("validator.New: %v", err)
	}

	// Handler intentionally omits required fields from /livez HealthResponse schema.
	badHandler := v.Middleware("/livez", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"broken_enum_missing_fields"}`))
	}))

	req := httptest.NewRequest(http.MethodGet, "/livez", nil)
	rec := httptest.NewRecorder()
	badHandler.ServeHTTP(rec, req)

	// Response must not be blocked or mutated by async validator.
	if rec.Code != http.StatusOK {
		t.Fatalf("expected non-blocking 200 response, got %d", rec.Code)
	}

	// Close drains the async worker queue deterministically.
	v.Close()

	got := testutil.ToFloat64(metrics.ContractViolations.WithLabelValues(
		"dev", "go-gateway-svc", "GET", "/livez", "200", "schema_mismatch",
	))
	if got != 1 {
		t.Fatalf("expected aiops_contract_violations_total=1, got %v", got)
	}
}

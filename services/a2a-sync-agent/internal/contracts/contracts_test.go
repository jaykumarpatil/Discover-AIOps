package contracts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadSampleFile(t *testing.T, rel string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "..", "..", "samples", rel)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read sample file %s: %v", p, err)
	}
	return data
}

func TestDetector_RealJavaInventoryOpenAPI_BreakingAndNonBreaking(t *testing.T) {
	ctx := context.Background()
	baseSpec := loadSampleFile(t, filepath.Join("java-inventory-svc", "openapi.yaml"))
	detector := NewDetector()

	t.Run("identical spec has zero breaking changes", func(t *testing.T) {
		report, err := detector.CompareSpecs(ctx, baseSpec, baseSpec, "main", "pr-noop")
		if err != nil {
			t.Fatalf("CompareSpecs: %v", err)
		}
		if report.HasBreakingChanges {
			t.Fatalf("expected no breaking changes, got %+v", report.BreakingChanges)
		}
	})

	t.Run("renaming required response field available_quantity is breaking", func(t *testing.T) {
		renamed := strings.ReplaceAll(string(baseSpec), "available_quantity", "stock_available")
		report, err := detector.CompareSpecs(ctx, baseSpec, []byte(renamed), "main", "pr-rename")
		if err != nil {
			t.Fatalf("CompareSpecs: %v", err)
		}
		if !report.HasBreakingChanges {
			t.Fatalf("expected breaking change when renaming available_quantity, got report=%+v", report)
		}
		foundRemovedProp := false
		for _, ch := range report.BreakingChanges {
			if strings.Contains(ch.ID, "response") && strings.Contains(ch.Message, "available_quantity") {
				foundRemovedProp = true
				break
			}
		}
		if !foundRemovedProp {
			t.Fatalf("expected breaking change referencing available_quantity, got %+v", report.BreakingChanges)
		}
	})

	t.Run("removing endpoint /inventory/reserve is breaking", func(t *testing.T) {
		// Remove the /inventory/reserve path block cleanly.
		src := string(baseSpec)
		start := strings.Index(src, "  /inventory/reserve:")
		end := strings.Index(src, "components:")
		if start < 0 || end < 0 || end <= start {
			t.Fatalf("unexpected openapi.yaml structure")
		}
		removedPath := src[:start] + src[end:]
		report, err := detector.CompareSpecs(ctx, baseSpec, []byte(removedPath), "main", "pr-remove-path")
		if err != nil {
			t.Fatalf("CompareSpecs: %v", err)
		}
		if !report.HasBreakingChanges {
			t.Fatalf("expected breaking change for removed endpoint, got %+v", report)
		}
	})

	t.Run("adding optional response field is non-breaking", func(t *testing.T) {
		additive := strings.Replace(
			string(baseSpec),
			"        trace_id:\n          type: string\n        _links:",
			"        trace_id:\n          type: string\n        warehouse_zone:\n          type: string\n        _links:",
			1,
		)
		report, err := detector.CompareSpecs(ctx, baseSpec, []byte(additive), "main", "pr-additive")
		if err != nil {
			t.Fatalf("CompareSpecs: %v", err)
		}
		if report.HasBreakingChanges {
			t.Fatalf("expected additive optional field to be non-breaking, got %+v", report.BreakingChanges)
		}
	})
}

func TestValidateOpenAPISubset_B08Rejection(t *testing.T) {
	ctx := context.Background()
	withDynamicRef := []byte(`
openapi: 3.0.3
info:
  title: Bad
  version: 1.0.0
paths: {}
components:
  schemas:
    Item:
      $dynamicRef: "#meta"
`)
	if err := ValidateOpenAPISubset(ctx, withDynamicRef); err == nil || !strings.Contains(err.Error(), "$dynamicRef") {
		t.Fatalf("expected B-08 rejection for $dynamicRef, got %v", err)
	}

	withPathItems := []byte(`
openapi: 3.0.3
info:
  title: Bad
  version: 1.0.0
paths: {}
components:
  pathItems:
    Shared: {}
`)
	if err := ValidateOpenAPISubset(ctx, withPathItems); err == nil || !strings.Contains(err.Error(), "components.pathItems") {
		t.Fatalf("expected B-08 rejection for components.pathItems, got %v", err)
	}
}

func TestEvaluateGraphBudgets_RealPolyglotSamplesPass(t *testing.T) {
	sampleDirs := []string{
		"go-gateway-svc",
		"node-orders-svc",
		"java-inventory-svc",
		"python-ml-risk-svc",
	}
	manifests := make(map[string]*Manifest, len(sampleDirs))
	for _, dir := range sampleDirs {
		raw := loadSampleFile(t, filepath.Join(dir, ".aiops.yaml"))
		m, err := ParseManifest(raw)
		if err != nil {
			t.Fatalf("ParseManifest(%s): %v", dir, err)
		}
		manifests[m.Service.Name] = m
	}

	report, err := EvaluateGraphBudgets(manifests)
	if err != nil {
		t.Fatalf("expected real sample graph to pass timeout & retry budgets, got err=%v report=%+v", err, report)
	}
	if !report.Compliant {
		t.Fatalf("expected Compliant=true, got %+v", report)
	}
	if report.MaxAmplification != 4 {
		t.Fatalf("expected MaxAmplification=4 for Go(1)->Node(1)->Java/Python, got %d", report.MaxAmplification)
	}
}

func TestEvaluateGraphBudgets_RetryStormViolation(t *testing.T) {
	manifests := map[string]*Manifest{
		"go-gateway-svc": {
			APIVersion: SupportedAPIVersion,
			Service:    ServiceSpec{Name: "go-gateway-svc", Language: "go", Port: 8080},
			Contracts:  ContractsSpec{InboundTimeoutMS: 20000},
			Dependencies: []DependencySpec{
				{Service: "node-orders-svc", Repo: "admin/node-orders-svc", TimeoutMS: 3000, MaxRetries: 2, BackoffMS: 100, ExpectedProviderP99MS: 500},
			},
		},
		"node-orders-svc": {
			APIVersion: SupportedAPIVersion,
			Service:    ServiceSpec{Name: "node-orders-svc", Language: "node", Port: 3001},
			Contracts:  ContractsSpec{InboundTimeoutMS: 8000},
			Dependencies: []DependencySpec{
				{Service: "java-inventory-svc", Repo: "admin/java-inventory-svc", TimeoutMS: 1000, MaxRetries: 2, BackoffMS: 100, ExpectedProviderP99MS: 300},
			},
		},
		"java-inventory-svc": {
			APIVersion: SupportedAPIVersion,
			Service:    ServiceSpec{Name: "java-inventory-svc", Language: "java", Port: 8081},
			Contracts:  ContractsSpec{InboundTimeoutMS: 1000},
		},
	}

	report, err := EvaluateGraphBudgets(manifests)
	if err == nil {
		t.Fatalf("expected TIMEOUT_BUDGET_VIOLATION for 3x3=9 retry storm, got nil")
	}
	var budgetErr *BudgetError
	if !errors.As(err, &budgetErr) {
		t.Fatalf("expected *BudgetError, got %T: %v", err, err)
	}
	if budgetErr.Code != ErrorCodeTimeoutBudgetViolation {
		t.Fatalf("expected code %s, got %s", ErrorCodeTimeoutBudgetViolation, budgetErr.Code)
	}
	if budgetErr.HTTPStatus != 422 {
		t.Fatalf("expected HTTP 422, got %d", budgetErr.HTTPStatus)
	}
	if report.MaxAmplification != 9 {
		t.Fatalf("expected amplification 9, got %d", report.MaxAmplification)
	}
}

func TestEvaluateGraphBudgets_SerialVsParallelFanoutAndP99(t *testing.T) {
	// Two callees each with T_worst = 1000*2 + 100 = 2100ms.
	// Serial needs >= 4200 + 200 = 4400ms.
	// Parallel needs >= 2100 + 200 = 2300ms.
	base := func(mode FanoutMode, inbound int) *Manifest {
		return &Manifest{
			APIVersion: SupportedAPIVersion,
			Service:    ServiceSpec{Name: "caller", Language: "go", Port: 8080},
			Contracts:  ContractsSpec{InboundTimeoutMS: inbound, FanoutMode: mode},
			Dependencies: []DependencySpec{
				{Service: "a", Repo: "admin/a", TimeoutMS: 1000, MaxRetries: 1, BackoffMS: 100, ExpectedProviderP99MS: 400},
				{Service: "b", Repo: "admin/b", TimeoutMS: 1000, MaxRetries: 1, BackoffMS: 100, ExpectedProviderP99MS: 400},
			},
		}
	}

	// Parallel with 2500ms passes (>= 2300ms).
	if rep, err := EvaluateManifestBudgets(base(FanoutParallel, 2500)); err != nil || !rep.Compliant {
		t.Fatalf("expected parallel fanout with 2500ms to pass, got err=%v rep=%+v", err, rep)
	}

	// Serial with 2500ms fails (< 4400ms).
	if _, err := EvaluateManifestBudgets(base(FanoutSerial, 2500)); err == nil {
		t.Fatalf("expected serial fanout with 2500ms to fail TIMEOUT_BUDGET_VIOLATION")
	}

	// Provider P99 margin violation: timeout_ms 500 < 2 * 300 (600).
	p99Bad := &Manifest{
		APIVersion: SupportedAPIVersion,
		Service:    ServiceSpec{Name: "caller", Language: "go", Port: 8080},
		Contracts:  ContractsSpec{InboundTimeoutMS: 3000},
		Dependencies: []DependencySpec{
			{Service: "java-inventory-svc", Repo: "admin/java-inventory-svc", TimeoutMS: 500, MaxRetries: 1, BackoffMS: 50, ExpectedProviderP99MS: 300},
		},
	}
	_, err := EvaluateManifestBudgets(p99Bad)
	var budgetErr *BudgetError
	if !errors.As(err, &budgetErr) || budgetErr.Code != ErrorCodeTimeoutBudgetViolation {
		t.Fatalf("expected TIMEOUT_BUDGET_VIOLATION for p99 margin, got %v", err)
	}
}

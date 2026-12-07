package finops

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
)

func TestPolyglotFinOpsRightSizing_GoNodeJavaPython(t *testing.T) {
	ctx := context.Background()

	// Mock VictoriaMetrics returning P95 CPU, P95 working-set memory, and Java Micrometer JVM heap metrics.
	vmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		var val float64
		switch {
		case strings.Contains(q, "jvm_memory_used_bytes"):
			// Java Micrometer P95 heap = 350 MiB
			val = 350 * float64(MiB)
		case strings.Contains(q, "go-gateway-svc") && strings.Contains(q, "container_cpu"):
			val = 0.08 // 80m P95 CPU (currently allocated 500m)
		case strings.Contains(q, "go-gateway-svc") && strings.Contains(q, "container_memory"):
			val = 96 * float64(MiB) // 96Mi P95 mem (currently allocated 512Mi)
		case strings.Contains(q, "node-orders-svc") && strings.Contains(q, "container_cpu"):
			val = 0.14 // 140m P95 CPU (currently allocated 600m)
		case strings.Contains(q, "node-orders-svc") && strings.Contains(q, "container_memory"):
			val = 180 * float64(MiB) // 180Mi P95 mem (currently allocated 768Mi)
		case strings.Contains(q, "java-inventory-svc") && strings.Contains(q, "container_cpu"):
			val = 0.30 // 300m P95 CPU (currently allocated 1000m)
		case strings.Contains(q, "java-inventory-svc") && strings.Contains(q, "container_memory"):
			val = 420 * float64(MiB) // 420Mi RSS, but 350Mi JVM heap -> 500Mi estimated total (currently allocated 2048Mi)
		case strings.Contains(q, "python-ml-risk-svc") && strings.Contains(q, "container_cpu"):
			val = 0.45 // 450m P95 CPU (currently under-provisioned at 200m -> upsize!)
		case strings.Contains(q, "python-ml-risk-svc") && strings.Contains(q, "container_memory"):
			val = 480 * float64(MiB) // 480Mi P95 mem (currently under-provisioned at 256Mi -> upsize!)
		default:
			val = 0.1
		}

		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success",
			"data": map[string]any{
				"resultType": "vector",
				"result": []map[string]any{
					{
						"metric": map[string]string{"service": "finops"},
						"value":  []any{float64(time.Now().Unix()), fmt.Sprintf("%.4f", val)},
					},
				},
			},
		})
	}))
	defer vmSrv.Close()

	advisor := NewAdvisor(telemetry.NewPromClient(vmSrv.URL, vmSrv.Client()))

	cases := []struct {
		name           string
		spec           WorkloadSpec
		wantAction     string
		expectSavings  bool
		expectJVMHeap  bool
	}{
		{
			name: "Go over-provisioned downsize",
			spec: WorkloadSpec{
				Env: "prod", Owner: "admin", Repo: "go-gateway-svc", Service: "go-gateway-svc",
				Language: telemetry.LangGo, Replicas: 4,
				CurrentCPUReqM: 500, CurrentCPULimM: 1000, CurrentMemReqMiB: 512, CurrentMemLimMiB: 1024,
			},
			wantAction:    "downsize",
			expectSavings: true,
		},
		{
			name: "Node over-provisioned downsize",
			spec: WorkloadSpec{
				Env: "prod", Owner: "admin", Repo: "node-orders-svc", Service: "node-orders-svc",
				Language: telemetry.LangNode, Replicas: 3,
				CurrentCPUReqM: 600, CurrentCPULimM: 1200, CurrentMemReqMiB: 768, CurrentMemLimMiB: 1536,
			},
			wantAction:    "downsize",
			expectSavings: true,
		},
		{
			name: "Java JVM heap-aware downsize",
			spec: WorkloadSpec{
				Env: "prod", Owner: "admin", Repo: "java-inventory-svc", Service: "java-inventory-svc",
				Language: telemetry.LangJava, Replicas: 3,
				CurrentCPUReqM: 1000, CurrentCPULimM: 2000, CurrentMemReqMiB: 2048, CurrentMemLimMiB: 3072,
			},
			wantAction:    "downsize",
			expectSavings: true,
			expectJVMHeap: true,
		},
		{
			name: "Python under-provisioned upsize",
			spec: WorkloadSpec{
				Env: "stage", Owner: "admin", Repo: "python-ml-risk-svc", Service: "python-ml-risk-svc",
				Language: telemetry.LangPython, Replicas: 2,
				CurrentCPUReqM: 200, CurrentCPULimM: 400, CurrentMemReqMiB: 256, CurrentMemLimMiB: 512,
			},
			wantAction:    "upsize",
			expectSavings: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec, err := advisor.AnalyzeService(ctx, tc.spec)
			if err != nil {
				t.Fatalf("AnalyzeService: %v", err)
			}
			if rec.Action != tc.wantAction {
				t.Fatalf("action = %q, want %q (rec=%+v)", rec.Action, tc.wantAction, rec)
			}
			if tc.expectSavings && rec.EstimatedMonthlySavingsUSD <= 0 {
				t.Fatalf("expected positive monthly savings, got %.2f", rec.EstimatedMonthlySavingsUSD)
			}
			if !tc.expectSavings && rec.EstimatedMonthlySavingsUSD >= 0 {
				t.Fatalf("expected negative savings (cost increase) on upsize, got %.2f", rec.EstimatedMonthlySavingsUSD)
			}
			if tc.expectJVMHeap {
				if rec.ObservedP95JVMHeapMiB != 350 {
					t.Fatalf("expected JVM heap 350Mi, got %.2f", rec.ObservedP95JVMHeapMiB)
				}
				if !strings.Contains(rec.RecommendedJVMOpts, "MaxRAMPercentage=75.0") {
					t.Fatalf("expected JVM MaxRAMPercentage guidance, got %q", rec.RecommendedJVMOpts)
				}
				// Verify JVM non-heap headroom pushed memory request above raw RSS*1.4 (500Mi * 1.4 = 700Mi -> 704Mi).
				if rec.Recommended.MemoryRequestMiB < 672 {
					t.Fatalf("expected JVM heap-aware memory request >= 672Mi, got %dMi", rec.Recommended.MemoryRequestMiB)
				}
			}
			if rec.Recommended.CPURequestK8s == "" || rec.Recommended.MemoryRequestK8s == "" {
				t.Fatalf("expected formatted K8s quantities, got %+v", rec.Recommended)
			}
		})
	}
}

package graph

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
)

func loadSampleManifestBytes(t *testing.T, svc string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "..", "..", "samples", svc, ".aiops.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return data
}

func TestGraph_BuildFromGiteaAndKahnsTopologicalOrder(t *testing.T) {
	ctx := context.Background()
	mockGitea := giteaadapter.NewMemoryMock()

	svcs := []string{
		"go-gateway-svc",
		"node-orders-svc",
		"java-inventory-svc",
		"python-ml-risk-svc",
	}
	for _, svc := range svcs {
		mockGitea.SeedRepo("admin", svc, "main", map[string][]byte{
			".aiops.yaml": loadSampleManifestBytes(t, svc),
		})
	}
	// Seed a blank repo without .aiops.yaml — must be skipped cleanly.
	mockGitea.SeedRepo("admin", "blank-sandbox-svc", "main", map[string][]byte{
		"README.md": []byte("# blank"),
	})

	g, err := BuildFromGitea(ctx, mockGitea, "")
	if err != nil {
		t.Fatalf("BuildFromGitea: %v", err)
	}

	plan, err := g.ComputePlan()
	if err != nil {
		t.Fatalf("ComputePlan: %v", err)
	}

	wantWaves := [][]string{
		{"java-inventory-svc", "python-ml-risk-svc"},
		{"node-orders-svc"},
		{"go-gateway-svc"},
	}
	if !reflect.DeepEqual(plan.RolloutWaves, wantWaves) {
		t.Fatalf("RolloutWaves mismatch:\ngot:  %v\nwant: %v", plan.RolloutWaves, wantWaves)
	}

	wantRollout := []string{"java-inventory-svc", "python-ml-risk-svc", "node-orders-svc", "go-gateway-svc"}
	if !reflect.DeepEqual(plan.RolloutOrder, wantRollout) {
		t.Fatalf("RolloutOrder mismatch:\ngot:  %v\nwant: %v", plan.RolloutOrder, wantRollout)
	}

	wantRollback := []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc", "python-ml-risk-svc"}
	if !reflect.DeepEqual(plan.RollbackOrder, wantRollback) {
		t.Fatalf("RollbackOrder mismatch:\ngot:  %v\nwant: %v", plan.RollbackOrder, wantRollback)
	}

	// Impacted consumers of java-inventory-svc: node-orders-svc and go-gateway-svc (NOT python-ml-risk-svc).
	impacted := g.ImpactedConsumers("java-inventory-svc")
	wantImpacted := []string{"go-gateway-svc", "node-orders-svc"}
	if !reflect.DeepEqual(impacted, wantImpacted) {
		t.Fatalf("ImpactedConsumers(java-inventory-svc) = %v, want %v", impacted, wantImpacted)
	}

	javaPlan, err := g.ImpactedPlan("java-inventory-svc")
	if err != nil {
		t.Fatalf("ImpactedPlan: %v", err)
	}
	wantJavaRollout := []string{"java-inventory-svc", "node-orders-svc", "go-gateway-svc"}
	wantJavaRollback := []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc"}
	if !reflect.DeepEqual(javaPlan.RolloutOrder, wantJavaRollout) {
		t.Fatalf("ImpactedPlan RolloutOrder = %v, want %v", javaPlan.RolloutOrder, wantJavaRollout)
	}
	if !reflect.DeepEqual(javaPlan.RollbackOrder, wantJavaRollback) {
		t.Fatalf("ImpactedPlan RollbackOrder = %v, want %v", javaPlan.RollbackOrder, wantJavaRollback)
	}
}

func TestGraph_CycleDetection(t *testing.T) {
	manifests := map[string]*contracts.Manifest{
		"svc-a": {
			APIVersion: contracts.SupportedAPIVersion,
			Service:    contracts.ServiceSpec{Name: "svc-a", Language: "go", Port: 8080},
			Contracts:  contracts.ContractsSpec{InboundTimeoutMS: 4000},
			Dependencies: []contracts.DependencySpec{
				{Service: "svc-b", Repo: "admin/svc-b", TimeoutMS: 1000, MaxRetries: 1},
			},
		},
		"svc-b": {
			APIVersion: contracts.SupportedAPIVersion,
			Service:    contracts.ServiceSpec{Name: "svc-b", Language: "node", Port: 3001},
			Contracts:  contracts.ContractsSpec{InboundTimeoutMS: 4000},
			Dependencies: []contracts.DependencySpec{
				{Service: "svc-a", Repo: "admin/svc-a", TimeoutMS: 1000, MaxRetries: 1},
			},
		},
	}

	g, err := Build(manifests, nil)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if _, err := g.ComputePlan(); !errors.Is(err, ErrCycleDetected) {
		t.Fatalf("expected ErrCycleDetected, got %v", err)
	}
}

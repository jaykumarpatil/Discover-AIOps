package train

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/prsync"
)

func loadSampleBytes(t *testing.T, rel string) []byte {
	t.Helper()
	p := filepath.Join("..", "..", "..", "..", "samples", rel)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read sample %s: %v", p, err)
	}
	return data
}

func seedPolyglotSampleRepos(t *testing.T) (*giteaadapter.MemoryMock, []byte) {
	t.Helper()
	mockGitea := giteaadapter.NewMemoryMock()
	javaOpenAPI := loadSampleBytes(t, filepath.Join("java-inventory-svc", "openapi.yaml"))

	for _, svc := range []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc", "python-ml-risk-svc"} {
		files := map[string][]byte{
			".aiops.yaml": loadSampleBytes(t, filepath.Join(svc, ".aiops.yaml")),
		}
		if svc == "java-inventory-svc" {
			files["openapi.yaml"] = javaOpenAPI
		}
		mockGitea.SeedRepo("admin", svc, "main", files)
	}
	return mockGitea, javaOpenAPI
}

func TestEndToEnd_JavaInventoryBreakingChange_SyncTrain_MergeBlock_TopologicalRolloutAndRollback(t *testing.T) {
	ctx := context.Background()
	mockGitea, javaBaseOpenAPI := seedPolyglotSampleRepos(t)
	mockBus := events.NewMemoryMock()
	if err := mockBus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	coord := NewCoordinator(CoordinatorConfig{
		Gitea:      mockGitea,
		Bus:        mockBus,
		HolderID:   "a2a-sync-pod-1:run-1",
		BaseDomain: "demo.test",
	})

	// 1. Open a breaking PR in java-inventory-svc renaming `available_quantity` -> `stock_available`.
	breakingSpec := []byte(strings.ReplaceAll(string(javaBaseOpenAPI), "available_quantity", "stock_available"))
	providerPR, err := mockGitea.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:      "admin",
		Repo:       "java-inventory-svc",
		BaseBranch: "main",
		HeadBranch: "feat/rename-available-quantity",
		Title:      "feat: rename available_quantity to stock_available",
		Body:       "Renames response field in InventoryItemResponse",
		Files: []giteaadapter.FileChange{
			{Path: "openapi.yaml", Content: breakingSpec},
		},
	})
	if err != nil {
		t.Fatalf("OpenFixPR provider: %v", err)
	}

	// 2. Run check_contract_breaking_change using real oasdiff.
	checkRes, err := coord.CheckContractBreakingChange(ctx, CheckBreakingRequest{
		Service:  "java-inventory-svc",
		Owner:    "admin",
		Repo:     "java-inventory-svc",
		PRNumber: providerPR.Number,
		BaseRef:  "main",
		HeadRef:  providerPR.HeadBranch,
		HeadSHA:  providerPR.HeadSHA,
	})
	if err != nil {
		t.Fatalf("CheckContractBreakingChange: %v", err)
	}
	if !checkRes.HasBreaking || !checkRes.MergeBlocked || checkRes.Train == nil {
		t.Fatalf("expected breaking change + SyncTrain, got %+v", checkRes)
	}
	trainID := checkRes.Train.TrainID

	// Verify commit statuses posted on provider PR: aiops/timeout-budget=success & aiops/sync-train=pending.
	statuses, err := mockGitea.GetCommitChecks(ctx, "admin", "java-inventory-svc", providerPR.HeadSHA)
	if err != nil {
		t.Fatalf("GetCommitChecks: %v", err)
	}
	gotStatuses := make(map[string]string)
	for _, st := range statuses {
		gotStatuses[st.Context] = st.State
	}
	if gotStatuses[prsync.StatusContextTimeoutBudget] != "success" {
		t.Fatalf("expected %s=success, got %v", prsync.StatusContextTimeoutBudget, gotStatuses)
	}
	if gotStatuses[prsync.StatusContextSyncTrain] != "pending" {
		t.Fatalf("expected %s=pending, got %v", prsync.StatusContextSyncTrain, gotStatuses)
	}

	// 3. Verify independent merge of breaking PR is BLOCKED with SYNC_TRAIN_BLOCKED (409).
	mergeBlockErr := coord.CheckIndependentMergeAllowed(ctx, "admin", "java-inventory-svc", providerPR.Number)
	var trainErr *TrainError
	if !errors.As(mergeBlockErr, &trainErr) || trainErr.Code != ErrorCodeSyncTrainBlocked || trainErr.HTTPStatus != 409 {
		t.Fatalf("expected SYNC_TRAIN_BLOCKED (409), got %v", mergeBlockErr)
	}

	// 4. Verify Kahn's rollout order (java -> node -> go) and reverse rollback order (go -> node -> java).
	wantRollout := []string{"java-inventory-svc", "node-orders-svc", "go-gateway-svc"}
	wantRollback := []string{"go-gateway-svc", "node-orders-svc", "java-inventory-svc"}
	if !reflect.DeepEqual(checkRes.RolloutOrder, wantRollout) {
		t.Fatalf("RolloutOrder = %v, want %v", checkRes.RolloutOrder, wantRollout)
	}
	if !reflect.DeepEqual(checkRes.RollbackOrder, wantRollback) {
		t.Fatalf("RollbackOrder = %v, want %v", checkRes.RollbackOrder, wantRollback)
	}

	// 5. Run sync_dependent_repos — opens linked compatibility PRs in node-orders-svc & go-gateway-svc.
	synced, err := coord.SyncDependentRepos(ctx, SyncDependentReposRequest{TrainID: trainID})
	if err != nil {
		t.Fatalf("SyncDependentRepos: %v", err)
	}
	if synced.State != StatePRsOpened {
		t.Fatalf("expected state %s, got %s", StatePRsOpened, synced.State)
	}
	if len(synced.LinkedPRs) != 3 {
		t.Fatalf("expected 3 linked PRs (java + node + go), got %d: %+v", len(synced.LinkedPRs), synced.LinkedPRs)
	}

	nodePRs, err := mockGitea.ListPullRequests(ctx, "admin", "node-orders-svc", "open")
	if err != nil || len(nodePRs) != 1 {
		t.Fatalf("expected 1 open compatibility PR in node-orders-svc, got %d err=%v", len(nodePRs), err)
	}
	goPRs, err := mockGitea.ListPullRequests(ctx, "admin", "go-gateway-svc", "open")
	if err != nil || len(goPRs) != 1 {
		t.Fatalf("expected 1 open compatibility PR in go-gateway-svc, got %d err=%v", len(goPRs), err)
	}
	// python-ml-risk-svc does NOT depend on java-inventory-svc -> 0 PRs.
	pyPRs, err := mockGitea.ListPullRequests(ctx, "admin", "python-ml-risk-svc", "open")
	if err != nil || len(pyPRs) != 0 {
		t.Fatalf("expected 0 PRs in python-ml-risk-svc, got %d err=%v", len(pyPRs), err)
	}

	// 6. Verify SyncTrain persisted in aiops_sync_trains KV bucket.
	persisted, err := coord.GetSyncTrain(ctx, trainID)
	if err != nil {
		t.Fatalf("GetSyncTrain: %v", err)
	}
	if persisted.State != StatePRsOpened || len(persisted.LinkedPRs) != 3 {
		t.Fatalf("unexpected persisted train: %+v", persisted)
	}

	// 7. Coordinated topological merge of the SyncTrain.
	merged, err := coord.MergeSyncTrain(ctx, trainID)
	if err != nil {
		t.Fatalf("MergeSyncTrain: %v", err)
	}
	if merged.State != StateMerged {
		t.Fatalf("expected state merged, got %s", merged.State)
	}
	for _, lp := range merged.LinkedPRs {
		if !lp.Merged || lp.MergeCommitSHA == "" {
			t.Fatalf("expected linked PR merged with SHA, got %+v", lp)
		}
	}

	// 8. Coordinated cross-repo rollback in reverse-topological order (go -> node -> java).
	rb, err := coord.CoordinateCrossRepoRollback(ctx, RollbackRequest{
		TrainID: trainID,
		Reason:  "stage fast-burn SLO regression",
	})
	if err != nil {
		t.Fatalf("CoordinateCrossRepoRollback: %v", err)
	}
	if rb.State != StateRolledBack {
		t.Fatalf("expected state rolled_back, got %s", rb.State)
	}
	if !reflect.DeepEqual(rb.RollbackOrder, wantRollback) {
		t.Fatalf("RollbackOrder = %v, want %v", rb.RollbackOrder, wantRollback)
	}
	if len(rb.RevertPRs) != 3 {
		t.Fatalf("expected 3 revert PRs opened in reverse order, got %d", len(rb.RevertPRs))
	}
	gotRevertServices := []string{rb.RevertPRs[0].Service, rb.RevertPRs[1].Service, rb.RevertPRs[2].Service}
	if !reflect.DeepEqual(gotRevertServices, wantRollback) {
		t.Fatalf("revert PR order = %v, want %v", gotRevertServices, wantRollback)
	}
}

func TestLeaseContention_ReturnsLeaseLocked409(t *testing.T) {
	ctx := context.Background()
	mockGitea, javaBaseOpenAPI := seedPolyglotSampleRepos(t)
	mockBus := events.NewMemoryMock()
	_ = mockBus.EnsureTopology(ctx)

	coord := NewCoordinator(CoordinatorConfig{
		Gitea:    mockGitea,
		Bus:      mockBus,
		HolderID: "pod-b",
	})

	breakingSpec := []byte(strings.ReplaceAll(string(javaBaseOpenAPI), "available_quantity", "stock_available"))
	res, err := coord.CheckContractBreakingChange(ctx, CheckBreakingRequest{
		Service:          "java-inventory-svc",
		Owner:            "admin",
		Repo:             "java-inventory-svc",
		BaseSpecYAML:     string(javaBaseOpenAPI),
		RevisionSpecYAML: string(breakingSpec),
	})
	if err != nil {
		t.Fatalf("CheckContractBreakingChange: %v", err)
	}

	// Another worker holds the train.<id> lease.
	_, err = mockBus.Leases().Acquire(ctx, events.TrainLeaseKey(res.Train.TrainID), "pod-a", events.DefaultLeaseTTL)
	if err != nil {
		t.Fatalf("Acquire lease: %v", err)
	}

	_, err = coord.SyncDependentRepos(ctx, SyncDependentReposRequest{TrainID: res.Train.TrainID})
	var trainErr *TrainError
	if !errors.As(err, &trainErr) || trainErr.Code != ErrorCodeLeaseLocked || trainErr.HTTPStatus != 409 {
		t.Fatalf("expected LEASE_LOCKED (409), got %v", err)
	}
}

func TestTimeoutBudgetViolation_SetsFailureCommitStatus(t *testing.T) {
	ctx := context.Background()
	mockGitea := giteaadapter.NewMemoryMock()
	mockBus := events.NewMemoryMock()
	_ = mockBus.EnsureTopology(ctx)

	// Seed a retry-storm graph (3x3 = 9 > 4).
	mockGitea.SeedRepo("admin", "go-gateway-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`apiVersion: aiops.io/v1alpha1
service:
  name: go-gateway-svc
  language: go
  port: 8080
contracts:
  openapi: openapi.yaml
  inbound_timeout_ms: 20000
dependencies:
  - service: node-orders-svc
    repo: admin/node-orders-svc
    timeout_ms: 2000
    max_retries: 2
    backoff_ms: 100
    expected_provider_p99_ms: 500
`),
	})
	mockGitea.SeedRepo("admin", "node-orders-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`apiVersion: aiops.io/v1alpha1
service:
  name: node-orders-svc
  language: node
  port: 3001
contracts:
  openapi: openapi.yaml
  inbound_timeout_ms: 8000
dependencies:
  - service: java-inventory-svc
    repo: admin/java-inventory-svc
    timeout_ms: 1000
    max_retries: 2
    backoff_ms: 100
    expected_provider_p99_ms: 300
`),
	})
	mockGitea.SeedRepo("admin", "java-inventory-svc", "main", map[string][]byte{
		".aiops.yaml": []byte(`apiVersion: aiops.io/v1alpha1
service:
  name: java-inventory-svc
  language: java
  port: 8081
contracts:
  openapi: openapi.yaml
  inbound_timeout_ms: 1000
dependencies: []
`),
	})

	coord := NewCoordinator(CoordinatorConfig{Gitea: mockGitea, Bus: mockBus})
	_, err := coord.CheckContractBreakingChange(ctx, CheckBreakingRequest{
		Service: "go-gateway-svc",
		Owner:   "admin",
		Repo:    "go-gateway-svc",
		HeadSHA: "deadbeef1234",
	})
	var budgetErr *contracts.BudgetError
	if !errors.As(err, &budgetErr) || budgetErr.Code != contracts.ErrorCodeTimeoutBudgetViolation {
		t.Fatalf("expected TIMEOUT_BUDGET_VIOLATION, got %v", err)
	}

	checks, err := mockGitea.GetCommitChecks(ctx, "admin", "go-gateway-svc", "deadbeef1234")
	if err != nil || len(checks) == 0 || checks[0].Context != prsync.StatusContextTimeoutBudget || checks[0].State != "failure" {
		t.Fatalf("expected aiops/timeout-budget=failure commit status, got %+v err=%v", checks, err)
	}
}

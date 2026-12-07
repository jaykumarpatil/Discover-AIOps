package rollout

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	gwfake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"
)

func TestCanaryPodFailoverCheckpointResumptionAndRiskSteps(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "rollout.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = st.Close() }()

	bus := events.NewMemoryMock()
	kube := k8sfake.NewSimpleClientset()
	gw := gwfake.NewSimpleClientset()
	mutator := k8sdeployer.NewClient(kube, gw, k8sdeployer.WithBaseDomain("demo.test"))

	// Seed stable deployment first so Gateway API route has stable backend.
	if _, err := mutator.ApplyWorkload(ctx, k8sdeployer.DesiredWorkloadSpec{
		Namespace:   "stage",
		Owner:       "admin",
		Repo:        "node-orders-svc",
		Track:       "stable",
		Image:       "gitea.demo.test/admin/node-orders-svc:v1",
		Replicas:    2,
		Port:        3001,
		ExposeRoute: true,
	}, 0); err != nil {
		t.Fatalf("seed stable: %v", err)
	}

	// Pod A starts a high-risk canary (risk_score=75 -> [5, 25, 50, 100]).
	podA := NewCheckpointedCanaryRunner("adk-orchestrator-pod-a", st, bus, mutator)
	canaryID, err := podA.StartCanaryRollout(ctx, CanaryRolloutSpec{
		Env:       "stage",
		Owner:     "admin",
		Repo:      "node-orders-svc",
		CommitSHA: "d4e5f6a",
		RiskScore: 75,
		Port:      3001,
	})
	if err != nil {
		t.Fatalf("StartCanaryRollout: %v", err)
	}

	stA, err := podA.GetWorkflowStatus(ctx, canaryID)
	if err != nil {
		t.Fatalf("GetWorkflowStatus: %v", err)
	}
	if len(stA.Steps) != 4 || stA.Steps[0] != 5 || stA.CanaryWeight != 5 || stA.StableWeight != 95 {
		t.Fatalf("expected high-risk 5/95 initial split, got %+v", stA)
	}

	// Verify aiops_canaries KV bucket received checkpoint.
	entry, err := bus.Get(ctx, events.BucketCanaries, events.EnvRepoKey("stage", "admin", "node-orders-svc"))
	if err != nil {
		t.Fatalf("expected aiops_canaries KV entry: %v", err)
	}
	var kvCP store.RolloutCheckpoint
	if err := json.Unmarshal(entry.Value, &kvCP); err != nil || kvCP.CanaryWeight != 5 {
		t.Fatalf("unexpected KV checkpoint: %+v err=%v", kvCP, err)
	}

	// Simulate Pod A crash! Pod B (surviving replica) picks up from persisted checkpoint!
	podB := NewCheckpointedCanaryRunner("adk-orchestrator-pod-b", st, bus, mutator)
	finalCP, err := podB.ResumeCanaryToCompletion(ctx, canaryID, 0)
	if err != nil {
		t.Fatalf("Pod B ResumeCanaryToCompletion failed: %v", err)
	}
	if finalCP.Status != "completed" || finalCP.StableWeight != 100 || finalCP.CanaryWeight != 0 {
		t.Fatalf("expected completed 100/0 rollout after Pod B resume, got %+v", finalCP)
	}
	if finalCP.FencingToken <= stA.FencingToken {
		t.Fatalf("expected strictly monotonic fencing token on Pod B takeover: podA=%d podB=%d", stA.FencingToken, finalCP.FencingToken)
	}

	// Verify Gateway API HTTPRoute reflects final 100/0 state.
	route, err := mutator.GetHTTPRoute(ctx, "stage", k8sdeployer.RouteName("node-orders-svc"))
	if err != nil {
		t.Fatalf("GetHTTPRoute: %v", err)
	}
	if route.FencingToken != finalCP.FencingToken {
		t.Fatalf("HTTPRoute fencing token mismatch: route=%d cp=%d", route.FencingToken, finalCP.FencingToken)
	}
}

func TestProdCanaryRequiresHITLAndVerifiedRollbackRejectsForgedToken(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "rollout-prod.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = st.Close() }()

	bus := events.NewMemoryMock()
	kube := k8sfake.NewSimpleClientset()
	gw := gwfake.NewSimpleClientset()
	mutator := k8sdeployer.NewClient(kube, gw)

	runner := NewCheckpointedCanaryRunner("pod-a", st, bus, mutator)

	// Unapproved prod canary MUST fail with ErrProdRequiresHITL.
	if _, err := runner.StartCanaryRollout(ctx, CanaryRolloutSpec{
		Env:       "prod",
		Owner:     "admin",
		Repo:      "go-gateway-svc",
		CommitSHA: "a1b2c3d",
		RiskScore: 20,
	}); !errors.Is(err, guardrails.ErrProdRequiresHITL) {
		t.Fatalf("expected ErrProdRequiresHITL for unapproved prod canary, got %v", err)
	}

	// ExecuteVerifiedRollback rejects zero-value / forged AuthorizedAction.
	var forged guardrails.AuthorizedAction
	if err := ExecuteVerifiedRollback(ctx, mutator, forged, 1); !errors.Is(err, guardrails.ErrInvalidActionToken) {
		t.Fatalf("expected ErrInvalidActionToken for forged rollback token, got %v", err)
	}

	// Approved prod HITL canary with standard risk_score=20 uses [10, 50, 100].
	now := time.Now().UTC()
	act, err := guardrails.Authorize(ctx, guardrails.AuthorizationRequest{
		Evidence: guardrails.CorroborationEvidence{Env: "prod", Owner: "admin", Repo: "go-gateway-svc"},
		HITL: &guardrails.HITLApproval{
			ApprovalID:     "APR-PROD-1",
			OperatorID:     "jay",
			BearerVerified: true,
			ApprovedAt:     now,
			ExpiresAt:      now.Add(15 * time.Minute),
		},
		Now: now,
	})
	if err != nil {
		t.Fatalf("Authorize prod HITL: %v", err)
	}
	cid, err := runner.StartCanaryRollout(ctx, CanaryRolloutSpec{
		Env:        "prod",
		Owner:      "admin",
		Repo:       "go-gateway-svc",
		CommitSHA:  "a1b2c3d",
		RiskScore:  20,
		Authorized: &act,
	})
	if err != nil {
		t.Fatalf("StartCanaryRollout prod HITL: %v", err)
	}
	status, err := runner.GetWorkflowStatus(ctx, cid)
	if err != nil || len(status.Steps) != 3 || status.Steps[0] != 10 {
		t.Fatalf("expected standard [10,50,100] steps, got %+v err=%v", status, err)
	}
}

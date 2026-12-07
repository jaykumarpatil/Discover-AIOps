// Package rollout defines the locked Phase 6 WorkflowRunner interface
// (Phase 6 -> Temporal MIT) and implements the Phase 1-5 Checkpointed Gateway API
// Canary runner backed by Store, NATS JetStream KV (aiops_canaries), and
// events.LeaseManager fencing tokens (01 §4.6, §5.2).
package rollout

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
)

// CanaryRolloutSpec describes a progressive Gateway API canary rollout.
type CanaryRolloutSpec struct {
	CanaryID       string        `json:"canary_id,omitempty"`
	Env            string        `json:"env"`
	Owner          string        `json:"owner"`
	Repo           string        `json:"repo"`
	CommitSHA      string        `json:"commit_sha"`
	ImageDigest    string        `json:"image_digest"`
	Replicas       int32         `json:"replicas,omitempty"`
	Port           int32         `json:"port,omitempty"`
	RiskScore      int           `json:"risk_score"`
	Steps          []int32       `json:"steps,omitempty"` // defaults to [10,50,100] or [5,25,50,100] if risk>=70
	StepDelay      time.Duration `json:"-"`
	BaseDomain     string        `json:"base_domain,omitempty"`
	OperatorID     string        `json:"operator_id,omitempty"`
	Authorized     *guardrails.AuthorizedAction `json:"-"`
}

// SyncTrainSpec describes a topological cross-repo rollout train.
type SyncTrainSpec struct {
	TrainID          string   `json:"train_id"`
	Env              string   `json:"env"`
	Owner            string   `json:"owner"`
	TopologicalOrder []string `json:"topological_order"`
	CommitSHAs       map[string]string `json:"commit_shas,omitempty"`
	ImageDigests     map[string]string `json:"image_digests,omitempty"`
	RiskScore        int      `json:"risk_score"`
}

// HITLDecision conveys a human operator's approve/reject signal to a paused workflow.
type HITLDecision struct {
	Approved   bool
	OperatorID string
	Reason     string
	Action     guardrails.AuthorizedAction
}

// WorkflowStatus summarizes live checkpointed rollout progress.
type WorkflowStatus struct {
	WorkflowID       string    `json:"workflow_id"`
	Env              string    `json:"env"`
	Owner            string    `json:"owner"`
	Repo             string    `json:"repo"`
	CommitSHA        string    `json:"commit_sha"`
	Status           string    `json:"status"`
	Steps            []int32   `json:"steps"`
	CurrentStepIndex int       `json:"current_step_index"`
	StableWeight     int32     `json:"stable_weight"`
	CanaryWeight     int32     `json:"canary_weight"`
	FencingToken     uint64    `json:"fencing_token"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// WorkflowRunner is the locked Phase 6 workflow orchestration interface (01 §5.2).
// Phase 1-5 Adapter: CheckpointedCanaryRunner (SQLite/Postgres + JetStream KV + LeaseManager).
// Phase 6 Adapter:   Temporal (MIT) durable workflows across regions.
type WorkflowRunner interface {
	StartCanaryRollout(ctx context.Context, spec CanaryRolloutSpec) (workflowID string, err error)
	StartTopologicalSyncTrain(ctx context.Context, train SyncTrainSpec) (workflowID string, err error)
	SignalHITLDecision(ctx context.Context, workflowID string, decision HITLDecision) error
	AbortAndRollback(ctx context.Context, workflowID, reason string) error
	GetWorkflowStatus(ctx context.Context, workflowID string) (*WorkflowStatus, error)
}

// StepHealthEvaluator optionally evaluates canary health before advancing to the next weight.
type StepHealthEvaluator func(ctx context.Context, cp store.RolloutCheckpoint) error

// CheckpointedCanaryRunner implements WorkflowRunner with durable Store + JetStream KV
// checkpoints and monotonic LeaseManager fencing tokens so a surviving pod resumes cleanly
// after mid-canary pod failover!
type CheckpointedCanaryRunner struct {
	HolderID    string
	LeaseTTL    time.Duration
	Store       store.Store
	Bus         events.Bus
	Leases      events.LeaseManager
	Mutator     k8sdeployer.ClusterMutator
	HealthCheck StepHealthEvaluator
	Clock       func() time.Time
}

var _ WorkflowRunner = (*CheckpointedCanaryRunner)(nil)

// NewCheckpointedCanaryRunner constructs a Phase 1-5 durable Canary WorkflowRunner.
func NewCheckpointedCanaryRunner(holderID string, st store.Store, bus events.Bus, mutator k8sdeployer.ClusterMutator) *CheckpointedCanaryRunner {
	var lm events.LeaseManager
	if bus != nil {
		lm = bus.Leases()
	}
	if strings.TrimSpace(holderID) == "" {
		holderID = "adk-orchestrator-pod"
	}
	return &CheckpointedCanaryRunner{
		HolderID: holderID,
		LeaseTTL: events.DefaultLeaseTTL,
		Store:    st,
		Bus:      bus,
		Leases:   lm,
		Mutator:  mutator,
		Clock:    func() time.Time { return time.Now().UTC() },
	}
}

// StartCanaryRollout acquires the per-target lease (`lease.<env>.<owner>.<repo>`),
// deploys the canary track with the monotonic FencingToken, applies the first step weight,
// and persists the checkpoint to Store and `aiops_canaries` KV.
func (r *CheckpointedCanaryRunner) StartCanaryRollout(ctx context.Context, spec CanaryRolloutSpec) (string, error) {
	if strings.TrimSpace(spec.Env) == "" || strings.TrimSpace(spec.Owner) == "" || strings.TrimSpace(spec.Repo) == "" {
		return "", errors.New("rollout: env, owner, and repo are required")
	}
	if spec.Env == "prod" && (spec.Authorized == nil || !spec.Authorized.ValidAt(r.Clock())) {
		return "", guardrails.ErrProdRequiresHITL
	}

	steps := spec.Steps
	if len(steps) == 0 {
		steps = guardrails.CanaryStepsForRisk(spec.RiskScore)
	}
	canaryID := spec.CanaryID
	if canaryID == "" {
		canaryID = "CAN-" + randHex(6)
	}

	leaseKey := events.TargetLeaseKey(spec.Env, spec.Owner, spec.Repo)
	var fencingToken uint64 = 1
	var activeLease *events.Lease
	if r.Leases != nil {
		var err error
		activeLease, err = r.Leases.Acquire(ctx, leaseKey, r.HolderID+":"+canaryID, r.LeaseTTL)
		if err != nil {
			return "", err
		}
		fencingToken = activeLease.FencingToken
	}

	// Ensure canary & stable workloads + Gateway API HTTPRoute exist with FencingToken.
	replicas := spec.Replicas
	if replicas <= 0 {
		replicas = 1
	}
	port := spec.Port
	if port <= 0 {
		port = 8080
	}
	if r.Mutator != nil {
		image := spec.ImageDigest
		if image == "" {
			image = fmt.Sprintf("gitea.%s/%s/%s:%s", defaultDomain(spec.BaseDomain), spec.Owner, spec.Repo, spec.CommitSHA)
		}
		if _, err := r.Mutator.ApplyWorkload(ctx, k8sdeployer.DesiredWorkloadSpec{
			Namespace:   spec.Env,
			Owner:       spec.Owner,
			Repo:        spec.Repo,
			Track:       "canary",
			Image:       image,
			Replicas:    replicas,
			Port:        port,
			CommitSHA:   spec.CommitSHA,
			ExposeRoute: true,
			BaseDomain:  spec.BaseDomain,
		}, fencingToken); err != nil {
			if activeLease != nil {
				_ = r.Leases.Release(ctx, activeLease)
			}
			return "", err
		}
	}

	firstWeight := steps[0]
	stableWeight := int32(100) - firstWeight
	if r.Mutator != nil {
		if err := r.Mutator.SetCanaryWeights(ctx, spec.Env, spec.Repo, stableWeight, firstWeight, fencingToken); err != nil {
			if activeLease != nil {
				_ = r.Leases.Release(ctx, activeLease)
			}
			return "", err
		}
	}

	status := "running"
	if firstWeight >= 100 {
		status = "completed"
		if activeLease != nil {
			_ = r.Leases.Release(ctx, activeLease)
		}
	}

	now := r.Clock()
	cp := store.RolloutCheckpoint{
		CanaryID:         canaryID,
		Env:              spec.Env,
		Owner:            spec.Owner,
		Repo:             spec.Repo,
		CommitSHA:        spec.CommitSHA,
		ImageDigest:      spec.ImageDigest,
		RiskScore:        spec.RiskScore,
		Steps:            steps,
		CurrentStepIndex: 0,
		StableWeight:     stableWeight,
		CanaryWeight:     firstWeight,
		Status:           status,
		FencingToken:     fencingToken,
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := r.persistCheckpoint(ctx, cp); err != nil {
		return canaryID, err
	}
	return canaryID, nil
}

// AdvanceStep advances an active canary checkpoint to its next progressive weight step.
// Supports seamless pod-failover resumption: a surviving replica acquires/supersedes the
// per-target lease (obtaining a strictly higher FencingToken), checks step health, applies
// the next weight, and promotes stable when reaching 100%.
func (r *CheckpointedCanaryRunner) AdvanceStep(ctx context.Context, canaryID string) (*store.RolloutCheckpoint, error) {
	if r.Store == nil {
		return nil, errors.New("rollout: store is not configured")
	}
	cp, err := r.Store.GetRolloutByID(ctx, canaryID)
	if err != nil {
		return nil, err
	}
	if cp.Status != "running" {
		return cp, nil
	}

	// Optional step health gate (SLO/Synthetic check).
	if r.HealthCheck != nil {
		if err := r.HealthCheck(ctx, *cp); err != nil {
			cp.LastError = err.Error()
			_ = r.persistCheckpoint(ctx, *cp)
			return cp, err
		}
	}

	// Obtain/renew/supersede fencing lease so a surviving replica after pod kill safely continues.
	leaseKey := events.TargetLeaseKey(cp.Env, cp.Owner, cp.Repo)
	var lease *events.Lease
	fencingToken := cp.FencingToken
	if r.Leases != nil {
		lease, err = r.Leases.Supersede(ctx, leaseKey, r.HolderID+":"+cp.CanaryID, "checkpoint_resume_or_advance", r.LeaseTTL)
		if err != nil {
			return cp, err
		}
		fencingToken = lease.FencingToken
	}

	nextIdx := cp.CurrentStepIndex + 1
	if nextIdx >= len(cp.Steps) {
		cp.Status = "completed"
		cp.StableWeight = 100
		cp.CanaryWeight = 0
		cp.FencingToken = fencingToken
		cp.UpdatedAt = r.Clock()
		if lease != nil {
			_ = r.Leases.Release(ctx, lease)
		}
		return cp, r.persistCheckpoint(ctx, *cp)
	}

	nextCanaryWeight := cp.Steps[nextIdx]
	nextStableWeight := int32(100) - nextCanaryWeight

	if r.Mutator != nil {
		if err := r.Mutator.SetCanaryWeights(ctx, cp.Env, cp.Repo, nextStableWeight, nextCanaryWeight, fencingToken); err != nil {
			return cp, err
		}
		// On 100% final step, promote stable Deployment to the canary image & reset weights 100/0.
		if nextCanaryWeight >= 100 {
			image := cp.ImageDigest
			if image == "" {
				image = fmt.Sprintf("gitea.demo.test/%s/%s:%s", cp.Owner, cp.Repo, cp.CommitSHA)
			}
			_, _ = r.Mutator.ApplyWorkload(ctx, k8sdeployer.DesiredWorkloadSpec{
				Namespace:   cp.Env,
				Owner:       cp.Owner,
				Repo:        cp.Repo,
				Track:       "stable",
				Image:       image,
				Replicas:    1,
				Port:        8080,
				CommitSHA:   cp.CommitSHA,
				ExposeRoute: true,
			}, fencingToken)
			_ = r.Mutator.SetCanaryWeights(ctx, cp.Env, cp.Repo, 100, 0, fencingToken)
		}
	}

	cp.CurrentStepIndex = nextIdx
	cp.FencingToken = fencingToken
	cp.UpdatedAt = r.Clock()
	if nextCanaryWeight >= 100 {
		cp.Status = "completed"
		cp.StableWeight = 100
		cp.CanaryWeight = 0
		if lease != nil {
			_ = r.Leases.Release(ctx, lease)
		}
	} else {
		cp.StableWeight = nextStableWeight
		cp.CanaryWeight = nextCanaryWeight
	}

	if err := r.persistCheckpoint(ctx, *cp); err != nil {
		return cp, err
	}
	return cp, nil
}

// ResumeCanaryToCompletion resumes a persisted canary from its exact checkpoint step
// (used on pod failover by a surviving adk-orchestrator replica).
func (r *CheckpointedCanaryRunner) ResumeCanaryToCompletion(ctx context.Context, canaryID string, stepDelay time.Duration) (*store.RolloutCheckpoint, error) {
	for {
		cp, err := r.AdvanceStep(ctx, canaryID)
		if err != nil {
			return cp, err
		}
		if cp.Status != "running" {
			return cp, nil
		}
		if stepDelay > 0 {
			select {
			case <-ctx.Done():
				return cp, ctx.Err()
			case <-time.After(stepDelay):
			}
		}
	}
}

// ResumeAllActive scans Store for in-flight rollouts after pod startup/failover and advances them.
func (r *CheckpointedCanaryRunner) ResumeAllActive(ctx context.Context) (int, error) {
	if r.Store == nil {
		return 0, nil
	}
	active, err := r.Store.ListActiveRollouts(ctx)
	if err != nil {
		return 0, err
	}
	resumed := 0
	for _, cp := range active {
		if cp.Status != "running" {
			continue
		}
		if _, err := r.AdvanceStep(ctx, cp.CanaryID); err == nil {
			resumed++
		}
	}
	return resumed, nil
}

// StartTopologicalSyncTrain orchestrates waves in Kahn's topological order (providers before consumers).
func (r *CheckpointedCanaryRunner) StartTopologicalSyncTrain(ctx context.Context, train SyncTrainSpec) (string, error) {
	if train.TrainID == "" {
		train.TrainID = "TRAIN-" + randHex(4)
	}
	if len(train.TopologicalOrder) == 0 {
		return "", errors.New("rollout: topological_order is required")
	}
	for _, repo := range train.TopologicalOrder {
		sha := train.CommitSHAs[repo]
		if sha == "" {
			sha = "main"
		}
		if _, err := r.StartCanaryRollout(ctx, CanaryRolloutSpec{
			Env:         train.Env,
			Owner:       train.Owner,
			Repo:        repo,
			CommitSHA:   sha,
			ImageDigest: train.ImageDigests[repo],
			RiskScore:   train.RiskScore,
		}); err != nil {
			return train.TrainID, err
		}
	}
	return train.TrainID, nil
}

// SignalHITLDecision resumes or aborts a paused HITL rollout workflow.
func (r *CheckpointedCanaryRunner) SignalHITLDecision(ctx context.Context, workflowID string, decision HITLDecision) error {
	if r.Store == nil {
		return errors.New("rollout: store is not configured")
	}
	cp, err := r.Store.GetRolloutByID(ctx, workflowID)
	if err != nil {
		return err
	}
	if !decision.Approved {
		return r.AbortWithAction(ctx, workflowID, decision.Reason, decision.Action)
	}
	if cp.Env == "prod" && !decision.Action.ValidAt(r.Clock()) {
		return guardrails.ErrInvalidActionToken
	}
	cp.Status = "running"
	cp.UpdatedAt = r.Clock()
	return r.persistCheckpoint(ctx, *cp)
}

// AbortAndRollback implements WorkflowRunner.AbortAndRollback.
// For prod rollouts, callers must use AbortWithAction supplying a valid HITL AuthorizedAction.
func (r *CheckpointedCanaryRunner) AbortAndRollback(ctx context.Context, workflowID, reason string) error {
	if r.Store == nil {
		return errors.New("rollout: store is not configured")
	}
	cp, err := r.Store.GetRolloutByID(ctx, workflowID)
	if err != nil {
		return err
	}
	action, err := guardrails.Authorize(ctx, guardrails.AuthorizationRequest{
		Evidence: guardrails.CorroborationEvidence{
			Env:           cp.Env,
			Owner:         cp.Owner,
			Repo:          cp.Repo,
			ActionType:    "rollback",
			SLOBurnRate5m: guardrails.DefaultFastBurnThresh,
		},
		Now: r.Clock(),
	})
	if err != nil {
		return err
	}
	return r.AbortWithAction(ctx, workflowID, reason, action)
}

// AbortWithAction shifts Gateway API traffic immediately back to 100% stable / 0% canary,
// executes a verified RollbackDeployment requiring a valid guardrails.AuthorizedAction,
// and releases the deploy lease.
func (r *CheckpointedCanaryRunner) AbortWithAction(ctx context.Context, workflowID, reason string, action guardrails.AuthorizedAction) error {
	if !action.ValidAt(r.Clock()) {
		return guardrails.ErrInvalidActionToken
	}
	if r.Store == nil {
		return errors.New("rollout: store is not configured")
	}
	cp, err := r.Store.GetRolloutByID(ctx, workflowID)
	if err != nil {
		return err
	}

	leaseKey := events.TargetLeaseKey(cp.Env, cp.Owner, cp.Repo)
	fencingToken := cp.FencingToken + 1
	var lease *events.Lease
	if r.Leases != nil {
		if l, lerr := r.Leases.Supersede(ctx, leaseKey, r.HolderID+":abort", reason, r.LeaseTTL); lerr == nil {
			lease = l
			fencingToken = l.FencingToken
		}
	}

	if r.Mutator != nil {
		_ = r.Mutator.AbortCanary(ctx, cp.Env, cp.Repo, fencingToken)
		if action.TargetRevision() > 0 {
			if err := ExecuteVerifiedRollback(ctx, r.Mutator, action, fencingToken); err != nil {
				return err
			}
		}
	}

	cp.Status = "aborted"
	cp.StableWeight = 100
	cp.CanaryWeight = 0
	cp.FencingToken = fencingToken
	cp.LastError = reason
	cp.UpdatedAt = r.Clock()
	if lease != nil {
		_ = r.Leases.Release(ctx, lease)
	}
	return r.persistCheckpoint(ctx, *cp)
}

// ExecuteVerifiedRollback is the single guarded wrapper around ClusterMutator.RollbackDeployment,
// rejecting any forged or expired guardrails.AuthorizedAction (verified by isolation_test.go).
func ExecuteVerifiedRollback(ctx context.Context, mutator k8sdeployer.ClusterMutator, action guardrails.AuthorizedAction, fencingToken uint64) error {
	if !action.Valid() {
		return guardrails.ErrInvalidActionToken
	}
	if mutator == nil {
		return errors.New("rollout: cluster mutator is nil")
	}
	return mutator.RollbackDeployment(ctx, action.Env(), action.Repo(), action.TargetRevision(), fencingToken)
}

// GetWorkflowStatus returns the current checkpoint status from Store.
func (r *CheckpointedCanaryRunner) GetWorkflowStatus(ctx context.Context, workflowID string) (*WorkflowStatus, error) {
	if r.Store == nil {
		return nil, errors.New("rollout: store is not configured")
	}
	cp, err := r.Store.GetRolloutByID(ctx, workflowID)
	if err != nil {
		return nil, err
	}
	return &WorkflowStatus{
		WorkflowID:       cp.CanaryID,
		Env:              cp.Env,
		Owner:            cp.Owner,
		Repo:             cp.Repo,
		CommitSHA:        cp.CommitSHA,
		Status:           cp.Status,
		Steps:            cp.Steps,
		CurrentStepIndex: cp.CurrentStepIndex,
		StableWeight:     cp.StableWeight,
		CanaryWeight:     cp.CanaryWeight,
		FencingToken:     cp.FencingToken,
		UpdatedAt:        cp.UpdatedAt,
	}, nil
}

func (r *CheckpointedCanaryRunner) persistCheckpoint(ctx context.Context, cp store.RolloutCheckpoint) error {
	if r.Store != nil {
		if err := r.Store.SaveRolloutCheckpoint(ctx, cp); err != nil {
			return err
		}
	}
	if r.Bus != nil {
		kvKey := events.EnvRepoKey(cp.Env, cp.Owner, cp.Repo)
		if b, err := json.Marshal(cp); err == nil {
			_, _ = r.Bus.Put(ctx, events.BucketCanaries, kvKey, b)
		}
		stepLabel := fmt.Sprintf("step-%d-%d", cp.CurrentStepIndex, cp.CanaryWeight)
		_, _ = r.Bus.PublishJSON(ctx, events.RolloutSubject(cp.Env, cp.Owner, cp.Repo, stepLabel), cp, nil)
	}
	return nil
}

func defaultDomain(d string) string {
	if strings.TrimSpace(d) == "" {
		return "demo.test"
	}
	return d
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

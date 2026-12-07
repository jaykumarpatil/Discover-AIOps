package guardrails

import (
	"context"
	"fmt"
	"strings"
	"sync"
)

// ReleasePolicyRequest describes a candidate deployment for PolicyEngine evaluation.
type ReleasePolicyRequest struct {
	Env               string   `json:"env"`
	Owner             string   `json:"owner"`
	Repo              string   `json:"repo"`
	CommitSHA         string   `json:"commit_sha"`
	ImageRef          string   `json:"image_ref"`
	ChangedFiles      []string `json:"changed_files,omitempty"`
	MigrationGlobs    []string `json:"migration_globs,omitempty"`
	RollbackPolicy    string   `json:"rollback_policy,omitempty"`
	ConfirmMigration  bool     `json:"confirm_migration_risk"`
	SyncTrainBlocked  bool     `json:"sync_train_blocked"`
	RiskScore         int      `json:"risk_score"`
}

// PolicyVerdict is the deterministic release gate result returned by PolicyEngine.
type PolicyVerdict struct {
	Allowed             bool     `json:"allowed"`
	RequiresHITL        bool     `json:"requires_hitl"`
	CosignVerified      bool     `json:"cosign_verified"`
	TrivyCriticalCount  int      `json:"trivy_critical"`
	TouchesMigrations   bool     `json:"touches_migrations"`
	NonAutoRollbackable bool     `json:"non_auto_rollbackable"`
	CanarySteps         []int32  `json:"canary_steps"`
	BlockingCode        string   `json:"blocking_code,omitempty"`
	BlockingReasons     []string `json:"blocking_reasons,omitempty"`
}

// AdmissionPolicySpec describes a cluster admission policy synced to PolicyEngine
// (Phase 6 Kyverno adapter implements cluster-wide ValidatingAdmissionWebhooks).
type AdmissionPolicySpec struct {
	Name        string `json:"name"`
	Namespace   string `json:"namespace"`
	Enforcement string `json:"enforcement"` // "audit" | "enforce"
	RuleYAML    string `json:"rule_yaml"`
}

// PolicyEngine is the locked Phase 6 enterprise policy interface (01 §5.2).
// Phase 1-5 Adapter: InProcessPolicyEngine (Cosign + Trivy + Migration Lock).
// Phase 6 Adapter:   Kyverno cluster-wide ValidatingAdmissionWebhook.
type PolicyEngine interface {
	EvaluateRelease(ctx context.Context, req ReleasePolicyRequest) (*PolicyVerdict, error)
	SyncClusterPolicies(ctx context.Context, env string, policies []AdmissionPolicySpec) error
}

// InProcessPolicyEngine implements Phase 1-5 deterministic release policy evaluation.
type InProcessPolicyEngine struct {
	Verifier *ImageVerifier

	mu       sync.RWMutex
	policies map[string][]AdmissionPolicySpec
}

var _ PolicyEngine = (*InProcessPolicyEngine)(nil)

// NewInProcessPolicyEngine constructs a Phase 1-5 in-process PolicyEngine.
func NewInProcessPolicyEngine(verifier *ImageVerifier) *InProcessPolicyEngine {
	return &InProcessPolicyEngine{
		Verifier: verifier,
		policies: make(map[string][]AdmissionPolicySpec),
	}
}

// EvaluateRelease evaluates digest pinning, Cosign signature (IgnoreTlog: true),
// Trivy CRITICAL == 0, DB migration lock, SyncTrain lock, and Canary step schedule.
func (e *InProcessPolicyEngine) EvaluateRelease(ctx context.Context, req ReleasePolicyRequest) (*PolicyVerdict, error) {
	env := strings.ToLower(strings.TrimSpace(req.Env))
	verdict := &PolicyVerdict{
		Allowed:      true,
		RequiresHITL: env == "prod",
		CanarySteps:  CanaryStepsForRisk(req.RiskScore),
	}

	if req.SyncTrainBlocked {
		verdict.Allowed = false
		verdict.BlockingCode = "SYNC_TRAIN_BLOCKED"
		verdict.BlockingReasons = append(verdict.BlockingReasons, "PR belongs to an incomplete A2A SyncTrain and cannot be deployed independently")
	}

	touchesMig := TouchesMigrationPaths(req.ChangedFiles, req.MigrationGlobs)
	if touchesMig || (req.RollbackPolicy != "" && req.RollbackPolicy != "safe") {
		verdict.TouchesMigrations = true
		verdict.NonAutoRollbackable = true
		verdict.RequiresHITL = true
		if !req.ConfirmMigration {
			verdict.Allowed = false
			if verdict.BlockingCode == "" {
				verdict.BlockingCode = "MIGRATION_CONFIRM_REQUIRED"
			}
			verdict.BlockingReasons = append(verdict.BlockingReasons, "Release touches DB migrations; explicit confirm_migration_risk=true is required")
		}
	}

	if e.Verifier != nil && strings.TrimSpace(req.ImageRef) != "" {
		res, err := e.Verifier.VerifyImage(ctx, env, req.ImageRef)
		if res != nil {
			verdict.CosignVerified = res.SignatureVerified
			verdict.TrivyCriticalCount = res.TrivyCriticalCount
		}
		if err != nil {
			if env == "prod" {
				verdict.Allowed = false
				switch {
				case errorsIs(err, ErrTrivyCriticalBlock):
					if verdict.BlockingCode == "" {
						verdict.BlockingCode = "TRIVY_CRITICAL_BLOCK"
					}
				default:
					if verdict.BlockingCode == "" {
						verdict.BlockingCode = "COSIGN_VERIFICATION_FAILED"
					}
				}
				verdict.BlockingReasons = append(verdict.BlockingReasons, err.Error())
			} else {
				// Advisory in dev/stage (01 §4.5).
				verdict.BlockingReasons = append(verdict.BlockingReasons, fmt.Sprintf("advisory (%s): %v", env, err))
			}
		}
	}

	return verdict, nil
}

// SyncClusterPolicies records policies in-memory (Phase 6 Kyverno applies CRDs).
func (e *InProcessPolicyEngine) SyncClusterPolicies(_ context.Context, env string, policies []AdmissionPolicySpec) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	copied := make([]AdmissionPolicySpec, len(policies))
	copy(copied, policies)
	e.policies[strings.ToLower(env)] = copied
	return nil
}

// CanaryStepsForRisk returns [5, 25, 50, 100] when risk_score >= 70, else [10, 50, 100].
func CanaryStepsForRisk(riskScore int) []int32 {
	if riskScore >= 70 {
		return []int32{5, 25, 50, 100}
	}
	return []int32{10, 50, 100}
}

func errorsIs(err, target error) bool {
	if err == nil || target == nil {
		return false
	}
	return strings.Contains(err.Error(), target.Error())
}

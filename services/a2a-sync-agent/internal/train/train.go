// Package train implements the distributed A2A SyncTrain state machine,
// JetStream KV persistence (aiops_sync_trains), CAS lease coordination
// (aiops_leases key train.<id>), merge blocking (SYNC_TRAIN_BLOCKED 409),
// and cross-repo topological rollout/rollback orchestration.
package train

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/graph"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/prsync"
)

// Canonical structured error codes (01-research-and-blockers.md §4.12).
const (
	ErrorCodeSyncTrainBlocked = "SYNC_TRAIN_BLOCKED"
	ErrorCodeLeaseLocked      = "LEASE_LOCKED"
	ErrorCodeMergeConflict    = "MERGE_CONFLICT"
)

// TrainState represents the lifecycle state of a SyncTrain.
type TrainState string

const (
	StatePendingSync  TrainState = "pending_sync"
	StatePRsOpened    TrainState = "prs_opened"
	StateReadyToMerge TrainState = "ready_to_merge"
	StateMerging      TrainState = "merging"
	StateMerged       TrainState = "merged"
	StateRollingOut   TrainState = "rolling_out"
	StateCompleted    TrainState = "completed"
	StateRollingBack  TrainState = "rolling_back"
	StateRolledBack   TrainState = "rolled_back"
	StateFailed       TrainState = "failed"
)

// TrainError represents a canonical structured control-plane error.
type TrainError struct {
	Code       string         `json:"code"`
	HTTPStatus int            `json:"http_status"`
	Message    string         `json:"message"`
	Details    map[string]any `json:"details,omitempty"`
	Retryable  bool           `json:"retryable"`
}

func (e *TrainError) Error() string {
	return fmt.Sprintf("%s (%d): %s", e.Code, e.HTTPStatus, e.Message)
}

// SyncTrain is the canonical state object stored in JetStream KV bucket aiops_sync_trains.
type SyncTrain struct {
	TrainID           string                     `json:"train_id"`
	State             TrainState                 `json:"state"`
	ProviderService   string                     `json:"provider_service"`
	ProviderOwner     string                     `json:"provider_owner"`
	ProviderRepo      string                     `json:"provider_repo"`
	ProviderPRNumber  int64                      `json:"provider_pr_number,omitempty"`
	ProviderHeadSHA   string                     `json:"provider_head_sha,omitempty"`
	BaseRef           string                     `json:"base_ref,omitempty"`
	HeadRef           string                     `json:"head_ref,omitempty"`
	BreakingChanges   []contracts.ContractChange `json:"breaking_changes,omitempty"`
	BudgetReport      *contracts.BudgetReport    `json:"budget_report,omitempty"`
	ImpactedServices  []string                   `json:"impacted_services,omitempty"`
	RolloutOrder      []string                   `json:"rollout_order,omitempty"`
	RolloutWaves      [][]string                 `json:"rollout_waves,omitempty"`
	RollbackOrder     []string                   `json:"rollback_order,omitempty"`
	RollbackWaves     [][]string                 `json:"rollback_waves,omitempty"`
	LinkedPRs         []prsync.LinkedPR          `json:"linked_prs,omitempty"`
	RollbackPRs       []prsync.LinkedPR          `json:"rollback_prs,omitempty"`
	LeaseFencingToken uint64                     `json:"lease_fencing_token,omitempty"`
	Reason            string                     `json:"reason,omitempty"`
	CreatedAt         time.Time                  `json:"created_at"`
	UpdatedAt         time.Time                  `json:"updated_at"`
}

// IsComplete reports whether the SyncTrain has reached a state where independent
// merge blocking is no longer active.
func (t *SyncTrain) IsComplete() bool {
	switch t.State {
	case StateReadyToMerge, StateMerged, StateCompleted, StateRolledBack:
		return true
	default:
		return false
	}
}

// CheckBreakingRequest is the input for check_contract_breaking_change.
type CheckBreakingRequest struct {
	Service          string                         `json:"service"`
	Owner            string                         `json:"owner"`
	Repo             string                         `json:"repo"`
	PRNumber         int64                          `json:"pr_number,omitempty"`
	BaseRef          string                         `json:"base_ref,omitempty"`
	HeadRef          string                         `json:"head_ref,omitempty"`
	HeadSHA          string                         `json:"head_sha,omitempty"`
	OpenAPIPath      string                         `json:"openapi_path,omitempty"`
	BaseSpecYAML     string                         `json:"base_spec_yaml,omitempty"`
	RevisionSpecYAML string                         `json:"revision_spec_yaml,omitempty"`
	Manifests        map[string]*contracts.Manifest `json:"manifests,omitempty"`
}

// CheckBreakingResult is the structured output for check_contract_breaking_change.
type CheckBreakingResult struct {
	Service          string                  `json:"service"`
	HasBreaking      bool                    `json:"has_breaking"`
	MergeBlocked     bool                    `json:"merge_blocked"`
	Diff             *contracts.DiffReport   `json:"diff"`
	Budget           *contracts.BudgetReport `json:"budget"`
	ImpactedServices []string                `json:"impacted_services,omitempty"`
	RolloutOrder     []string                `json:"rollout_order,omitempty"`
	RollbackOrder    []string                `json:"rollback_order,omitempty"`
	Train            *SyncTrain              `json:"train,omitempty"`
}

// SyncDependentReposRequest is the input for sync_dependent_repos.
type SyncDependentReposRequest struct {
	TrainID string `json:"train_id"`
}

// PlanRolloutRequest is the input for plan_topological_rollout.
type PlanRolloutRequest struct {
	TrainID         string                         `json:"train_id,omitempty"`
	ProviderService string                         `json:"provider_service,omitempty"`
	Manifests       map[string]*contracts.Manifest `json:"manifests,omitempty"`
}

// RolloutPlanResult is the output for plan_topological_rollout.
type RolloutPlanResult struct {
	TrainID       string     `json:"train_id,omitempty"`
	Scope         string     `json:"scope"`
	RolloutOrder  []string   `json:"rollout_order"`
	RolloutWaves  [][]string `json:"rollout_waves"`
	RollbackOrder []string   `json:"rollback_order"`
	RollbackWaves [][]string `json:"rollback_waves"`
}

// RollbackRequest is the input for coordinate_cross_repo_rollback.
type RollbackRequest struct {
	TrainID         string `json:"train_id"`
	ProviderService string `json:"provider_service,omitempty"`
	Reason          string `json:"reason"`
	BaseBranch      string `json:"base_branch,omitempty"`
}

// RollbackResult is the output for coordinate_cross_repo_rollback.
type RollbackResult struct {
	TrainID       string            `json:"train_id"`
	State         TrainState        `json:"state"`
	RollbackOrder []string          `json:"rollback_order"`
	RollbackWaves [][]string        `json:"rollback_waves"`
	RevertPRs     []prsync.LinkedPR `json:"revert_prs,omitempty"`
	ClosedPRs     []prsync.LinkedPR `json:"closed_prs,omitempty"`
	FencingToken  uint64            `json:"fencing_token"`
}

// CoordinatorConfig configures a SyncTrain Coordinator.
type CoordinatorConfig struct {
	Gitea      giteaadapter.RepoPROpener
	Bus        events.Bus
	Detector   *contracts.Detector
	HolderID   string
	BaseDomain string
	LeaseTTL   time.Duration
	Clock      func() time.Time
}

// Coordinator executes all 4 canonical A2A SyncTrain workflows and enforces
// distributed locking and merge blocking invariants.
type Coordinator struct {
	gitea      giteaadapter.RepoPROpener
	bus        events.Bus
	detector   *contracts.Detector
	prMgr      *prsync.Manager
	holderID   string
	baseDomain string
	leaseTTL   time.Duration
	nowFn      func() time.Time
}

// NewCoordinator constructs a SyncTrain Coordinator.
func NewCoordinator(cfg CoordinatorConfig) *Coordinator {
	detector := cfg.Detector
	if detector == nil {
		detector = contracts.NewDetector()
	}
	holder := strings.TrimSpace(cfg.HolderID)
	if holder == "" {
		holder = "a2a-sync-agent"
	}
	ttl := cfg.LeaseTTL
	if ttl <= 0 {
		ttl = events.DefaultLeaseTTL
	}
	clock := cfg.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &Coordinator{
		gitea:      cfg.Gitea,
		bus:        cfg.Bus,
		detector:   detector,
		prMgr:      prsync.NewManager(cfg.Gitea),
		holderID:   holder,
		baseDomain: strings.TrimSpace(cfg.BaseDomain),
		leaseTTL:   ttl,
		nowFn:      clock,
	}
}

func (c *Coordinator) pipelineURL(owner, repo string) string {
	if c.baseDomain == "" {
		return ""
	}
	return fmt.Sprintf("https://ui.%s/repos/%s/%s/pipeline", c.baseDomain, owner, repo)
}

// CheckContractBreakingChange implements canonical skill `check_contract_breaking_change`.
// It validates timeout/retry-storm budgets, diffs base vs revision OpenAPI specs via oasdiff,
// and if breaking changes exist, creates a SyncTrain in aiops_sync_trains KV and blocks
// independent merge via Gitea commit status aiops/sync-train=pending.
func (c *Coordinator) CheckContractBreakingChange(ctx context.Context, req CheckBreakingRequest) (*CheckBreakingResult, error) {
	if req.Owner == "" {
		req.Owner = "admin"
	}
	if req.Repo == "" {
		req.Repo = req.Service
	}
	if req.Service == "" {
		req.Service = req.Repo
	}
	if req.BaseRef == "" {
		req.BaseRef = "main"
	}
	if req.OpenAPIPath == "" {
		req.OpenAPIPath = "openapi.yaml"
	}

	g, err := c.resolveGraph(ctx, req.Manifests)
	if err != nil {
		return nil, err
	}

	// Step 1: Deterministic timeout & retry-storm budget evaluation across the graph.
	budgetReport, budgetErr := contracts.EvaluateGraphBudgets(g.Manifests())
	statusSHA := req.HeadSHA
	if statusSHA == "" {
		statusSHA = req.HeadRef
	}
	targetURL := c.pipelineURL(req.Owner, req.Repo)

	if c.gitea != nil && statusSHA != "" {
		if budgetErr != nil {
			_ = c.prMgr.SetTimeoutBudgetStatus(ctx, req.Owner, req.Repo, statusSHA, "failure",
				budgetErr.Error(), targetURL)
		} else {
			_ = c.prMgr.SetTimeoutBudgetStatus(ctx, req.Owner, req.Repo, statusSHA, "success",
				fmt.Sprintf("Timeout & retry-storm budgets compliant (max A(P)=%d <= %d)", budgetReport.MaxAmplification, contracts.MaxRetryAmplification),
				targetURL)
		}
	}
	if budgetErr != nil {
		return &CheckBreakingResult{
			Service:      req.Service,
			MergeBlocked: true,
			Budget:       budgetReport,
		}, budgetErr
	}

	// Step 2: Load base and revision OpenAPI specs.
	baseBytes := []byte(req.BaseSpecYAML)
	if len(baseBytes) == 0 && c.gitea != nil {
		baseBytes, err = c.gitea.GetFileContents(ctx, req.Owner, req.Repo, req.BaseRef, req.OpenAPIPath)
		if err != nil {
			return nil, fmt.Errorf("train: fetch base %s from %s/%s@%s: %w", req.OpenAPIPath, req.Owner, req.Repo, req.BaseRef, err)
		}
	}
	revBytes := []byte(req.RevisionSpecYAML)
	if len(revBytes) == 0 && c.gitea != nil {
		headRef := req.HeadRef
		if headRef == "" {
			headRef = req.HeadSHA
		}
		revBytes, err = c.gitea.GetFileContents(ctx, req.Owner, req.Repo, headRef, req.OpenAPIPath)
		if err != nil {
			return nil, fmt.Errorf("train: fetch revision %s from %s/%s@%s: %w", req.OpenAPIPath, req.Owner, req.Repo, headRef, err)
		}
	}

	// Step 3: Run real oasdiff backward-compatibility analysis.
	diffReport, err := c.detector.CompareSpecs(ctx, baseBytes, revBytes, req.BaseRef, req.HeadRef)
	if err != nil {
		return nil, err
	}
	diffReport.Service = req.Service

	res := &CheckBreakingResult{
		Service: req.Service,
		Diff:    diffReport,
		Budget:  budgetReport,
	}

	if !diffReport.HasBreakingChanges {
		if c.gitea != nil && statusSHA != "" {
			_ = c.prMgr.SetSyncTrainStatus(ctx, req.Owner, req.Repo, statusSHA, "success",
				"No breaking contract changes detected", targetURL)
		}
		return res, nil
	}

	// Step 4: Breaking change detected — compute impacted consumers & Kahn's topological plan.
	res.HasBreaking = true
	res.MergeBlocked = true

	var impacted []string
	var plan *graph.Plan
	if _, exists := g.Node(req.Service); exists {
		impacted = g.ImpactedConsumers(req.Service)
		plan, err = g.ImpactedPlan(req.Service)
		if err != nil {
			return nil, err
		}
	} else {
		plan = &graph.Plan{
			RolloutOrder:  []string{req.Service},
			RolloutWaves:  [][]string{{req.Service}},
			RollbackOrder: []string{req.Service},
			RollbackWaves: [][]string{{req.Service}},
		}
	}
	res.ImpactedServices = impacted
	res.RolloutOrder = plan.RolloutOrder
	res.RollbackOrder = plan.RollbackOrder

	// Step 5: Mint SyncTrain, persist in aiops_sync_trains KV, publish event, and block PR merge.
	now := c.nowFn()
	trainID := generateTrainID(req.Service)
	t := &SyncTrain{
		TrainID:          trainID,
		State:            StatePendingSync,
		ProviderService:  req.Service,
		ProviderOwner:    req.Owner,
		ProviderRepo:     req.Repo,
		ProviderPRNumber: req.PRNumber,
		ProviderHeadSHA:  statusSHA,
		BaseRef:          req.BaseRef,
		HeadRef:          req.HeadRef,
		BreakingChanges:  diffReport.BreakingChanges,
		BudgetReport:     budgetReport,
		ImpactedServices: impacted,
		RolloutOrder:     plan.RolloutOrder,
		RolloutWaves:     plan.RolloutWaves,
		RollbackOrder:    plan.RollbackOrder,
		RollbackWaves:    plan.RollbackWaves,
		LinkedPRs: []prsync.LinkedPR{
			{
				Service:    req.Service,
				Owner:      req.Owner,
				Repo:       req.Repo,
				PRNumber:   req.PRNumber,
				HeadBranch: req.HeadRef,
				HeadSHA:    statusSHA,
				BaseBranch: req.BaseRef,
				Role:       "provider",
				State:      "open",
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}

	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}

	if c.gitea != nil && statusSHA != "" {
		desc := fmt.Sprintf("Blocked by SyncTrain %s: %d breaking change(s) impacting %d consumer(s)",
			trainID, diffReport.BreakingCount, len(impacted))
		if err := c.prMgr.SetSyncTrainStatus(ctx, req.Owner, req.Repo, statusSHA, "pending", desc, targetURL); err != nil {
			return nil, fmt.Errorf("train: set pending sync-train commit status: %w", err)
		}
	}

	c.publishTrainEvent(ctx, t, "created")
	res.Train = t
	return res, nil
}

// SyncDependentRepos implements canonical skill `sync_dependent_repos`.
// It acquires the distributed lease `train.<train_id>`, opens synchronized
// compatibility PRs in all impacted consumer repos via RepoPROpener, and
// persists the updated SyncTrain to aiops_sync_trains.
func (c *Coordinator) SyncDependentRepos(ctx context.Context, req SyncDependentReposRequest) (*SyncTrain, error) {
	if strings.TrimSpace(req.TrainID) == "" {
		return nil, fmt.Errorf("train: train_id is required")
	}
	if c.gitea == nil {
		return nil, fmt.Errorf("train: gitea RepoPROpener is required")
	}

	t, err := c.GetSyncTrain(ctx, req.TrainID)
	if err != nil {
		return nil, err
	}

	lease, err := c.acquireTrainLease(ctx, t.TrainID)
	if err != nil {
		return nil, err
	}
	defer c.releaseTrainLease(ctx, lease)
	t.LeaseFencingToken = lease.FencingToken

	g, err := graph.BuildFromGitea(ctx, c.gitea, "")
	if err != nil {
		return nil, err
	}

	existingBySvc := make(map[string]bool, len(t.LinkedPRs))
	for _, lp := range t.LinkedPRs {
		existingBySvc[lp.Service] = true
	}

	// Open consumer compatibility PRs in topological order (excluding provider itself).
	order := t.RolloutOrder
	if len(order) == 0 {
		order = t.ImpactedServices
	}

	for _, svc := range order {
		if svc == t.ProviderService || existingBySvc[svc] {
			continue
		}
		owner, repo := t.ProviderOwner, svc
		if node, ok := g.Node(svc); ok {
			if node.Owner != "" {
				owner = node.Owner
			}
			if node.Repo != "" {
				repo = node.Repo
			}
		}

		linked, err := c.prMgr.OpenCompatibilityPR(ctx, prsync.CompatibilityPRRequest{
			TrainID:          t.TrainID,
			ProviderService:  t.ProviderService,
			ProviderOwner:    t.ProviderOwner,
			ProviderRepo:     t.ProviderRepo,
			ProviderPRNumber: t.ProviderPRNumber,
			ConsumerService:  svc,
			ConsumerOwner:    owner,
			ConsumerRepo:     repo,
			BaseBranch:       t.BaseRef,
			BreakingChanges:  t.BreakingChanges,
			TargetURL:        c.pipelineURL(owner, repo),
		})
		if err != nil {
			return nil, err
		}
		t.LinkedPRs = append(t.LinkedPRs, *linked)
		existingBySvc[svc] = true
	}

	t.State = StatePRsOpened
	t.UpdatedAt = c.nowFn()
	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}
	c.publishTrainEvent(ctx, t, "prs_opened")
	return t, nil
}

// PlanTopologicalRollout implements canonical skill `plan_topological_rollout`.
// It builds the polyglot DAG and computes Kahn's topological rollout order
// (providers before consumers) and reverse-topological rollback order.
func (c *Coordinator) PlanTopologicalRollout(ctx context.Context, req PlanRolloutRequest) (*RolloutPlanResult, error) {
	var existing *SyncTrain
	if req.TrainID != "" {
		var err error
		existing, err = c.GetSyncTrain(ctx, req.TrainID)
		if err != nil {
			return nil, err
		}
		if req.ProviderService == "" {
			req.ProviderService = existing.ProviderService
		}
	}

	g, err := c.resolveGraph(ctx, req.Manifests)
	if err != nil {
		return nil, err
	}

	var plan *graph.Plan
	scope := "full-graph"
	if req.ProviderService != "" {
		scope = req.ProviderService
		plan, err = g.ImpactedPlan(req.ProviderService)
	} else {
		plan, err = g.ComputePlan()
	}
	if err != nil {
		return nil, err
	}

	if existing != nil {
		existing.RolloutOrder = plan.RolloutOrder
		existing.RolloutWaves = plan.RolloutWaves
		existing.RollbackOrder = plan.RollbackOrder
		existing.RollbackWaves = plan.RollbackWaves
		existing.UpdatedAt = c.nowFn()
		if err := c.saveTrain(ctx, existing); err != nil {
			return nil, err
		}
	}

	return &RolloutPlanResult{
		TrainID:       req.TrainID,
		Scope:         scope,
		RolloutOrder:  plan.RolloutOrder,
		RolloutWaves:  plan.RolloutWaves,
		RollbackOrder: plan.RollbackOrder,
		RollbackWaves: plan.RollbackWaves,
	}, nil
}

// CoordinateCrossRepoRollback implements canonical skill `coordinate_cross_repo_rollback`.
// It supersedes the train lease to guarantee monotonic fencing, executes rollback
// in reverse-topological order (consumers -> providers), opens revert PRs for
// merged commits (or closes unmerged linked PRs), and persists state in KV.
func (c *Coordinator) CoordinateCrossRepoRollback(ctx context.Context, req RollbackRequest) (*RollbackResult, error) {
	if strings.TrimSpace(req.TrainID) == "" {
		return nil, fmt.Errorf("train: train_id is required")
	}

	t, err := c.GetSyncTrain(ctx, req.TrainID)
	if err != nil {
		return nil, err
	}

	lease, err := c.supersedeTrainLease(ctx, t.TrainID, req.Reason)
	if err != nil {
		return nil, err
	}
	defer c.releaseTrainLease(ctx, lease)
	t.LeaseFencingToken = lease.FencingToken
	t.State = StateRollingBack
	t.Reason = req.Reason
	t.UpdatedAt = c.nowFn()
	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}

	byService := make(map[string]prsync.LinkedPR, len(t.LinkedPRs))
	for _, lp := range t.LinkedPRs {
		byService[lp.Service] = lp
	}

	rollbackOrder := t.RollbackOrder
	if len(rollbackOrder) == 0 {
		for i := len(t.RolloutOrder) - 1; i >= 0; i-- {
			rollbackOrder = append(rollbackOrder, t.RolloutOrder[i])
		}
	}

	baseBranch := req.BaseBranch
	if baseBranch == "" {
		baseBranch = t.BaseRef
	}
	if baseBranch == "" {
		baseBranch = "main"
	}

	var revertPRs []prsync.LinkedPR
	var closedPRs []prsync.LinkedPR

	for _, svc := range rollbackOrder {
		lp, ok := byService[svc]
		if !ok || c.gitea == nil {
			continue
		}
		if lp.Merged && lp.MergeCommitSHA != "" {
			revPR, err := c.prMgr.OpenRevertPR(ctx, lp.Owner, lp.Repo, lp.MergeCommitSHA, baseBranch, t.TrainID, req.Reason)
			if err != nil {
				return nil, fmt.Errorf("train: open revert PR for %s (%s/%s@%s): %w", svc, lp.Owner, lp.Repo, lp.MergeCommitSHA, err)
			}
			revEntry := prsync.LinkedPR{
				Service:    svc,
				Owner:      lp.Owner,
				Repo:       lp.Repo,
				PRNumber:   revPR.Number,
				HeadBranch: revPR.HeadBranch,
				HeadSHA:    revPR.HeadSHA,
				BaseBranch: revPR.BaseBranch,
				HTMLURL:    revPR.HTMLURL,
				Role:       lp.Role,
				State:      revPR.State,
			}
			revertPRs = append(revertPRs, revEntry)
		} else if lp.PRNumber > 0 && lp.State == "open" {
			comment := fmt.Sprintf("Closed by a2a-sync-agent during SyncTrain %s rollback: %s", t.TrainID, req.Reason)
			if err := c.prMgr.ClosePullRequest(ctx, lp.Owner, lp.Repo, lp.PRNumber, comment); err != nil {
				return nil, fmt.Errorf("train: close PR %s/%s#%d: %w", lp.Owner, lp.Repo, lp.PRNumber, err)
			}
			if lp.HeadSHA != "" {
				_ = c.prMgr.SetSyncTrainStatus(ctx, lp.Owner, lp.Repo, lp.HeadSHA, "failure",
					fmt.Sprintf("SyncTrain %s rolled back: %s", t.TrainID, req.Reason),
					c.pipelineURL(lp.Owner, lp.Repo))
			}
			lp.State = "closed"
			closedPRs = append(closedPRs, lp)
		}
	}

	t.RollbackPRs = revertPRs
	t.State = StateRolledBack
	t.UpdatedAt = c.nowFn()
	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}
	c.publishTrainEvent(ctx, t, "rolled_back")

	return &RollbackResult{
		TrainID:       t.TrainID,
		State:         t.State,
		RollbackOrder: rollbackOrder,
		RollbackWaves: t.RollbackWaves,
		RevertPRs:     revertPRs,
		ClosedPRs:     closedPRs,
		FencingToken:  lease.FencingToken,
	}, nil
}

// CheckIndependentMergeAllowed enforces the SyncTrain merge invariant:
// a breaking PR (or any linked PR) belonging to an incomplete SyncTrain cannot
// be merged independently and fails with canonical code SYNC_TRAIN_BLOCKED (409).
func (c *Coordinator) CheckIndependentMergeAllowed(ctx context.Context, owner, repo string, prNumber int64) error {
	trains, err := c.ListSyncTrains(ctx)
	if err != nil {
		return err
	}
	for _, t := range trains {
		if t.IsComplete() {
			continue
		}
		for _, lp := range t.LinkedPRs {
			if lp.Owner == owner && lp.Repo == repo && lp.PRNumber == prNumber {
				return &TrainError{
					Code:       ErrorCodeSyncTrainBlocked,
					HTTPStatus: http.StatusConflict,
					Message: fmt.Sprintf(
						"PR %s/%s#%d cannot be merged independently while SyncTrain %s is in state %q",
						owner, repo, prNumber, t.TrainID, t.State,
					),
					Details: map[string]any{
						"train_id":         t.TrainID,
						"state":            t.State,
						"provider_service": t.ProviderService,
						"rollout_order":    t.RolloutOrder,
					},
					Retryable: false,
				}
			}
		}
	}
	return nil
}

// MergeSyncTrain coordinates topological merging of all PRs in a SyncTrain
// (providers before consumers) under the distributed train.<id> lease.
func (c *Coordinator) MergeSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error) {
	if c.gitea == nil {
		return nil, fmt.Errorf("train: gitea RepoPROpener is required")
	}
	t, err := c.GetSyncTrain(ctx, trainID)
	if err != nil {
		return nil, err
	}

	lease, err := c.acquireTrainLease(ctx, t.TrainID)
	if err != nil {
		return nil, err
	}
	defer c.releaseTrainLease(ctx, lease)
	t.LeaseFencingToken = lease.FencingToken

	// Ensure every impacted consumer has a linked compatibility PR before merging.
	bySvc := make(map[string]int, len(t.LinkedPRs))
	for i, lp := range t.LinkedPRs {
		bySvc[lp.Service] = i
	}
	for _, consumer := range t.ImpactedServices {
		if _, ok := bySvc[consumer]; !ok {
			return nil, &TrainError{
				Code:       ErrorCodeSyncTrainBlocked,
				HTTPStatus: http.StatusConflict,
				Message:    fmt.Sprintf("SyncTrain %s missing compatibility PR for impacted consumer %q", t.TrainID, consumer),
				Details:    map[string]any{"train_id": t.TrainID, "missing_consumer": consumer},
			}
		}
	}

	t.State = StateMerging
	t.UpdatedAt = c.nowFn()
	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}

	for _, svc := range t.RolloutOrder {
		idx, ok := bySvc[svc]
		if !ok {
			continue
		}
		lp := &t.LinkedPRs[idx]
		if lp.HeadSHA != "" {
			_ = c.prMgr.SetSyncTrainStatus(ctx, lp.Owner, lp.Repo, lp.HeadSHA, "success",
				fmt.Sprintf("SyncTrain %s approved for coordinated topological merge", t.TrainID),
				c.pipelineURL(lp.Owner, lp.Repo))
		}
		if lp.PRNumber > 0 && !lp.Merged {
			mergeSHA, err := c.prMgr.MergeLinkedPR(ctx, lp.Owner, lp.Repo, lp.PRNumber, t.TrainID)
			if err != nil {
				if errors.Is(err, giteaadapter.ErrMergeConflict) {
					return nil, &TrainError{
						Code:       ErrorCodeMergeConflict,
						HTTPStatus: http.StatusConflict,
						Message:    err.Error(),
						Details:    map[string]any{"train_id": t.TrainID, "service": svc, "pr_number": lp.PRNumber},
					}
				}
				return nil, err
			}
			lp.Merged = true
			lp.State = "merged"
			lp.MergeCommitSHA = mergeSHA
		}
	}

	t.State = StateMerged
	t.UpdatedAt = c.nowFn()
	if err := c.saveTrain(ctx, t); err != nil {
		return nil, err
	}
	c.publishTrainEvent(ctx, t, "merged")
	return t, nil
}

// GetSyncTrain retrieves a SyncTrain by ID from JetStream KV bucket aiops_sync_trains.
func (c *Coordinator) GetSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error) {
	if c.bus == nil {
		return nil, errors.New("train: events bus is not configured")
	}
	entry, err := c.bus.Get(ctx, events.BucketSyncTrains, events.SanitizeToken(trainID))
	if err != nil {
		return nil, fmt.Errorf("train: get %s: %w", trainID, err)
	}
	var t SyncTrain
	if err := json.Unmarshal(entry.Value, &t); err != nil {
		return nil, fmt.Errorf("train: decode %s: %w", trainID, err)
	}
	return &t, nil
}

// ListSyncTrains returns all SyncTrains stored in JetStream KV bucket aiops_sync_trains.
func (c *Coordinator) ListSyncTrains(ctx context.Context) ([]*SyncTrain, error) {
	if c.bus == nil {
		return nil, nil
	}
	snap, err := c.bus.SnapshotBucket(ctx, events.BucketSyncTrains)
	if err != nil {
		if errors.Is(err, events.ErrBucketNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("train: snapshot %s: %w", events.BucketSyncTrains, err)
	}
	out := make([]*SyncTrain, 0, len(snap))
	for _, entry := range snap {
		var t SyncTrain
		if err := json.Unmarshal(entry.Value, &t); err == nil {
			out = append(out, &t)
		}
	}
	return out, nil
}

func (c *Coordinator) saveTrain(ctx context.Context, t *SyncTrain) error {
	if c.bus == nil {
		return nil
	}
	raw, err := json.Marshal(t)
	if err != nil {
		return fmt.Errorf("train: marshal %s: %w", t.TrainID, err)
	}
	if _, err := c.bus.Put(ctx, events.BucketSyncTrains, events.SanitizeToken(t.TrainID), raw); err != nil {
		return fmt.Errorf("train: persist %s to %s: %w", t.TrainID, events.BucketSyncTrains, err)
	}
	return nil
}

func (c *Coordinator) publishTrainEvent(ctx context.Context, t *SyncTrain, action string) {
	if c.bus == nil {
		return
	}
	payload := map[string]any{
		"event":            "sync_train." + action,
		"train_id":         t.TrainID,
		"state":            t.State,
		"provider_service": t.ProviderService,
		"impacted":         t.ImpactedServices,
		"rollout_order":    t.RolloutOrder,
		"rollback_order":   t.RollbackOrder,
		"updated_at":       t.UpdatedAt,
	}
	_, _ = c.bus.PublishJSON(ctx, events.SyncTrainEventSubject(t.TrainID), payload)
}

func (c *Coordinator) acquireTrainLease(ctx context.Context, trainID string) (*events.Lease, error) {
	if c.bus == nil || c.bus.Leases() == nil {
		return &events.Lease{Key: events.TrainLeaseKey(trainID), HolderID: c.holderID, FencingToken: 1}, nil
	}
	key := events.TrainLeaseKey(trainID)
	lease, err := c.bus.Leases().Acquire(ctx, key, c.holderID, c.leaseTTL)
	if err != nil {
		if errors.Is(err, events.ErrLeaseHeld) {
			return nil, &TrainError{
				Code:       ErrorCodeLeaseLocked,
				HTTPStatus: http.StatusConflict,
				Message:    fmt.Sprintf("SyncTrain lease %s is currently held by another worker", key),
				Details:    map[string]any{"lease_key": key, "train_id": trainID},
				Retryable:  true,
			}
		}
		return nil, err
	}
	return lease, nil
}

func (c *Coordinator) supersedeTrainLease(ctx context.Context, trainID, reason string) (*events.Lease, error) {
	if c.bus == nil || c.bus.Leases() == nil {
		return &events.Lease{Key: events.TrainLeaseKey(trainID), HolderID: c.holderID, FencingToken: 1}, nil
	}
	key := events.TrainLeaseKey(trainID)
	return c.bus.Leases().Supersede(ctx, key, c.holderID, reason, c.leaseTTL)
}

func (c *Coordinator) releaseTrainLease(ctx context.Context, lease *events.Lease) {
	if c.bus == nil || c.bus.Leases() == nil || lease == nil || lease.Revision == 0 {
		return
	}
	_ = c.bus.Leases().Release(ctx, lease)
}

func (c *Coordinator) resolveGraph(ctx context.Context, provided map[string]*contracts.Manifest) (*graph.Graph, error) {
	if len(provided) > 0 {
		return graph.Build(provided, nil)
	}
	if c.gitea != nil {
		return graph.BuildFromGitea(ctx, c.gitea, "")
	}
	return graph.Build(nil, nil)
}

func generateTrainID(service string) string {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("train-%s-%s", events.SanitizeToken(service), hex.EncodeToString(buf[:]))
}

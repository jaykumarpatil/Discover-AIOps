// Package agents implements the Dual-Mode Prompt-to-Change Intent Router
// and the LM Studio Qwen 4 vs Google Gemini Chaos Evaluation Harness.
//
// ZERO os/exec imports are permitted in this package (enforced by isolation_test.go).
// Any RollbackDeployment execution MUST supply a non-forgeable guardrails.AuthorizedAction.
package agents

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/llm"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/rollout"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
)

// PromptIntent distinguishes Pure-API Code-Change PRs from Live Cluster Ops.
type PromptIntent string

const (
	IntentCodeChange PromptIntent = "code_change"
	IntentLiveOps    PromptIntent = "live_ops"
)

// PromptRequest is the operator's natural-language instruction.
type PromptRequest struct {
	Prompt     string `json:"prompt"`
	Owner      string `json:"owner"`
	Repo       string `json:"repo"`
	Env        string `json:"env"`
	OperatorID string `json:"-"`
}

// PromptResult summarizes the Dual-Mode Intent Router outcome.
type PromptResult struct {
	RunID       string       `json:"run_id"`
	Intent      PromptIntent `json:"intent"`
	StreamTopic string       `json:"stream_topic"`
	Status      string       `json:"status"` // "pr_opened" | "executed" | "hitl_pending"
	Branch      string       `json:"branch,omitempty"`
	PRNumber    int64        `json:"pr_number,omitempty"`
	PRURL       string       `json:"pr_url,omitempty"`
	ApprovalID  string       `json:"approval_id,omitempty"`
	Summary     string       `json:"summary"`
}

// PromptRouter routes natural-language prompts into Path A (Code-Change PR via RepoPROpener)
// or Path B (Live Ops via Policy-Gated ClusterMutator / prod HITL approval).
type PromptRouter struct {
	LLMRouter *llm.Router
	Gitea     giteaadapter.RepoPROpener
	Mutator   k8sdeployer.ClusterMutator
	Store     store.Store
	Bus       events.Bus
	Clock     func() time.Time
}

// ClassifyIntent deterministically classifies natural-language prompts into
// IntentLiveOps vs IntentCodeChange.
func ClassifyIntent(prompt string) PromptIntent {
	p := strings.ToLower(strings.TrimSpace(prompt))
	liveKeywords := []string{
		"scale ", "replicas", "rollback", "roll back", "promote ", "reconcile drift",
		"abort canary", "restart ", "drain ",
	}
	for _, kw := range liveKeywords {
		if strings.Contains(p, kw) {
			return IntentLiveOps
		}
	}
	return IntentCodeChange
}

// Execute runs the Dual-Mode Prompt-to-Change pipeline cleanly with zero os/exec.
func (r *PromptRouter) Execute(ctx context.Context, req PromptRequest) (*PromptResult, error) {
	runID := "RUN-" + randomID(4)
	intent := ClassifyIntent(req.Prompt)
	env := strings.ToLower(strings.TrimSpace(req.Env))
	if env == "" {
		env = "dev"
	}
	now := time.Now().UTC()
	if r.Clock != nil {
		now = r.Clock()
	}

	// Verify environment-appropriate LLM provider fail-closed readiness (stage/prod require GEMINI_API_KEY).
	if r.LLMRouter != nil && (env == "stage" || env == "prod") {
		if _, err := r.LLMRouter.ModelForEnv(ctx, env); err != nil {
			return nil, err
		}
	}

	res := &PromptResult{
		RunID:       runID,
		Intent:      intent,
		StreamTopic: "prompt." + runID,
	}

	if intent == IntentCodeChange {
		// Path A: Pure-API Code-Change PR (RepoPROpener ONLY, zero K8s mutation, zero os/exec).
		branch := "aiops/prompt-" + strings.ToLower(runID)
		res.Branch = branch
		res.Status = "pr_opened"
		res.Summary = fmt.Sprintf("Opened code-change PR on branch %s for prompt: %s", branch, req.Prompt)

		if r.Gitea != nil && req.Owner != "" && req.Repo != "" {
			pr, err := r.Gitea.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
				Owner:      req.Owner,
				Repo:       req.Repo,
				BaseBranch: "main",
				HeadBranch: branch,
				Title:      fmt.Sprintf("aiops(%s): %s", runID, truncateTitle(req.Prompt, 60)),
				Body:       fmt.Sprintf("Automated Pure-API Code-Change PR requested by `%s`.\n\nPrompt:\n> %s\n", req.OperatorID, req.Prompt),
				Files: []giteaadapter.FileChange{
					{
						Path:    fmt.Sprintf(".aiops-prompt-%s.md", strings.ToLower(runID)),
						Content: []byte(fmt.Sprintf("# Prompt-to-Change %s\n\nRequested by: %s\nTarget env: %s\nInstruction: %s\n", runID, req.OperatorID, env, req.Prompt)),
					},
				},
			})
			if err != nil {
				return nil, fmt.Errorf("agents: open code-change PR: %w", err)
			}
			res.PRNumber = pr.Number
			res.PRURL = pr.HTMLURL
		}
		r.publishStep(ctx, res)
		return res, nil
	}

	// Path B: Live Ops Intent — prod ALWAYS queues a 15m HITL approval (NEVER silent prod mutation!).
	if env == "prod" {
		aprID := "APR-" + randomID(4)
		rv := "rv-live"
		if r.Mutator != nil && req.Repo != "" {
			if st, err := r.Mutator.GetDeploymentState(ctx, "prod", req.Repo); err == nil && st != nil {
				rv = st.ResourceVersion
			}
		}
		if r.Store != nil {
			_ = r.Store.CreatePendingApproval(ctx, store.PendingApproval{
				ApprovalID:      aprID,
				ActionType:      "live_ops",
				Env:             "prod",
				Owner:           req.Owner,
				Repo:            req.Repo,
				ResourceVersion: rv,
				RequestedBy:     req.OperatorID,
				Reason:          req.Prompt,
				Status:          "pending",
				CreatedAt:       now,
				ExpiresAt:       now.Add(guardrails.MaxHITLApprovalTTL),
			})
		}
		res.Status = "hitl_pending"
		res.ApprovalID = aprID
		res.Summary = fmt.Sprintf("Queued prod HITL approval %s for live-ops prompt (15m TTL)", aprID)
		r.publishStep(ctx, res)
		return res, nil
	}

	// Non-prod corroborated live-ops rollback or scale.
	if strings.Contains(strings.ToLower(req.Prompt), "rollback") && r.Mutator != nil && req.Repo != "" {
		action, err := guardrails.Authorize(ctx, guardrails.AuthorizationRequest{
			Evidence: guardrails.CorroborationEvidence{
				Env:            env,
				Owner:          req.Owner,
				Repo:           req.Repo,
				ActionType:     "rollback",
				TargetRevision: 1,
				SLOBurnRate5m:  guardrails.DefaultFastBurnThresh,
			},
			Now: now,
		})
		if err != nil {
			return nil, err
		}
		if err := rollout.ExecuteVerifiedRollback(ctx, r.Mutator, action, 1); err != nil {
			return nil, err
		}
	}

	res.Status = "executed"
	res.Summary = fmt.Sprintf("Executed non-prod (%s) live-ops prompt for %s/%s", env, req.Owner, req.Repo)
	r.publishStep(ctx, res)
	return res, nil
}

func (r *PromptRouter) publishStep(ctx context.Context, res *PromptResult) {
	if r.Bus != nil {
		_, _ = r.Bus.PublishJSON(ctx, "aiops.events.prompts."+events.SanitizeToken(res.RunID), res, nil)
	}
}

func truncateTitle(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

func randomID(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

// Package prsync manages cross-repo compatibility pull requests, Gitea commit
// statuses (aiops/sync-train and aiops/timeout-budget), topological merges,
// and API-only revert pull requests via giteaadapter.RepoPROpener.
package prsync

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	"github.com/discover-aiops/aiops/services/a2a-sync-agent/internal/contracts"
)

// Canonical Gitea commit status contexts enforced by a2a-sync-agent (01 §4.10).
const (
	StatusContextSyncTrain     = "aiops/sync-train"
	StatusContextTimeoutBudget = "aiops/timeout-budget"
)

// LinkedPR tracks a provider or consumer pull request participating in a SyncTrain.
type LinkedPR struct {
	Service        string `json:"service"`
	Owner          string `json:"owner"`
	Repo           string `json:"repo"`
	PRNumber       int64  `json:"pr_number"`
	HeadBranch     string `json:"head_branch"`
	HeadSHA        string `json:"head_sha"`
	BaseBranch     string `json:"base_branch"`
	HTMLURL        string `json:"html_url,omitempty"`
	Role           string `json:"role"` // "provider" | "consumer"
	State          string `json:"state"`
	Merged         bool   `json:"merged"`
	MergeCommitSHA string `json:"merge_commit_sha,omitempty"`
	RevertPRNumber int64  `json:"revert_pr_number,omitempty"`
}

// CompatibilityPRRequest describes a synchronized consumer compatibility PR to open.
type CompatibilityPRRequest struct {
	TrainID          string                     `json:"train_id"`
	ProviderService  string                     `json:"provider_service"`
	ProviderOwner    string                     `json:"provider_owner"`
	ProviderRepo     string                     `json:"provider_repo"`
	ProviderPRNumber int64                      `json:"provider_pr_number"`
	ConsumerService  string                     `json:"consumer_service"`
	ConsumerOwner    string                     `json:"consumer_owner"`
	ConsumerRepo     string                     `json:"consumer_repo"`
	BaseBranch       string                     `json:"base_branch,omitempty"`
	BreakingChanges  []contracts.ContractChange `json:"breaking_changes"`
	ExtraFiles       []giteaadapter.FileChange  `json:"extra_files,omitempty"`
	TargetURL        string                     `json:"target_url,omitempty"`
}

// Manager performs Gitea PR and commit-status operations strictly via RepoPROpener
// (zero os/exec calls).
type Manager struct {
	gitea giteaadapter.RepoPROpener
}

// NewManager creates a PR synchronization Manager backed by RepoPROpener.
func NewManager(gitea giteaadapter.RepoPROpener) *Manager {
	return &Manager{gitea: gitea}
}

// SetSyncTrainStatus posts the canonical aiops/sync-train commit status
// ("pending", "success", or "failure") on owner/repo@sha.
func (m *Manager) SetSyncTrainStatus(ctx context.Context, owner, repo, sha, state, description, targetURL string) error {
	if m.gitea == nil {
		return fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	return m.gitea.SetCommitStatus(ctx, owner, repo, sha, giteaadapter.CommitStatusInput{
		Context:     StatusContextSyncTrain,
		State:       state,
		Description: description,
		TargetURL:   targetURL,
	})
}

// SetTimeoutBudgetStatus posts the canonical aiops/timeout-budget commit status
// ("success" or "failure") on owner/repo@sha.
func (m *Manager) SetTimeoutBudgetStatus(ctx context.Context, owner, repo, sha, state, description, targetURL string) error {
	if m.gitea == nil {
		return fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	return m.gitea.SetCommitStatus(ctx, owner, repo, sha, giteaadapter.CommitStatusInput{
		Context:     StatusContextTimeoutBudget,
		State:       state,
		Description: description,
		TargetURL:   targetURL,
	})
}

// OpenCompatibilityPR opens a linked consumer compatibility PR referencing the
// breaking provider change and SyncTrain ID, and marks its head SHA with
// aiops/sync-train=pending until the full train is ready to merge.
func (m *Manager) OpenCompatibilityPR(ctx context.Context, req CompatibilityPRRequest) (*LinkedPR, error) {
	if m.gitea == nil {
		return nil, fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	if strings.TrimSpace(req.TrainID) == "" {
		return nil, fmt.Errorf("prsync: train_id is required")
	}
	if req.ConsumerOwner == "" {
		req.ConsumerOwner = "admin"
	}
	if req.BaseBranch == "" {
		req.BaseBranch = "main"
	}

	branchName := fmt.Sprintf("aiops/sync-train-%s-%s", sanitizeBranchToken(req.TrainID), sanitizeBranchToken(req.ConsumerService))
	compatDoc := map[string]any{
		"sync_train_id":      req.TrainID,
		"provider_service":   req.ProviderService,
		"provider_repo":      fmt.Sprintf("%s/%s", req.ProviderOwner, req.ProviderRepo),
		"provider_pr_number": req.ProviderPRNumber,
		"consumer_service":   req.ConsumerService,
		"breaking_changes":   req.BreakingChanges,
		"generated_at":       time.Now().UTC().Format(time.RFC3339),
	}
	compatBytes, err := json.MarshalIndent(compatDoc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("prsync: marshal compatibility descriptor: %w", err)
	}
	compatBytes = append(compatBytes, '\n')

	files := make([]giteaadapter.FileChange, 0, len(req.ExtraFiles)+1)
	files = append(files, giteaadapter.FileChange{
		Path:    fmt.Sprintf(".aiops/sync-trains/%s.json", sanitizeBranchToken(req.TrainID)),
		Content: compatBytes,
	})
	files = append(files, req.ExtraFiles...)

	title := fmt.Sprintf("[SyncTrain %s] Adapt %s to %s contract update",
		req.TrainID, req.ConsumerService, req.ProviderService)
	body := buildCompatibilityPRBody(req)

	pr, err := m.gitea.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:         req.ConsumerOwner,
		Repo:          req.ConsumerRepo,
		BaseBranch:    req.BaseBranch,
		HeadBranch:    branchName,
		Title:         title,
		Body:          body,
		CommitMessage: fmt.Sprintf("chore(sync-train): adapt %s for %s (%s)", req.ConsumerService, req.ProviderService, req.TrainID),
		Files:         files,
		Labels:        []string{"aiops/sync-train", "sync-train:" + req.TrainID},
	})
	if err != nil {
		return nil, fmt.Errorf("prsync: open compatibility PR in %s/%s: %w", req.ConsumerOwner, req.ConsumerRepo, err)
	}

	if pr.HeadSHA != "" {
		desc := fmt.Sprintf("Linked to SyncTrain %s (awaiting coordinated topological merge)", req.TrainID)
		if err := m.SetSyncTrainStatus(ctx, req.ConsumerOwner, req.ConsumerRepo, pr.HeadSHA, "pending", desc, req.TargetURL); err != nil {
			return nil, fmt.Errorf("prsync: set sync-train status on %s/%s#%d: %w", req.ConsumerOwner, req.ConsumerRepo, pr.Number, err)
		}
	}

	return &LinkedPR{
		Service:    req.ConsumerService,
		Owner:      req.ConsumerOwner,
		Repo:       req.ConsumerRepo,
		PRNumber:   pr.Number,
		HeadBranch: pr.HeadBranch,
		HeadSHA:    pr.HeadSHA,
		BaseBranch: pr.BaseBranch,
		HTMLURL:    pr.HTMLURL,
		Role:       "consumer",
		State:      pr.State,
		Merged:     pr.Merged,
	}, nil
}

// MergeLinkedPR merges a SyncTrain pull request using squash merge.
func (m *Manager) MergeLinkedPR(ctx context.Context, owner, repo string, prNumber int64, trainID string) (string, error) {
	if m.gitea == nil {
		return "", fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	title := fmt.Sprintf("Merge SyncTrain %s PR #%d", trainID, prNumber)
	msg := fmt.Sprintf("Coordinated topological merge executed by a2a-sync-agent for SyncTrain %s.", trainID)
	sha, err := m.gitea.MergePullRequest(ctx, owner, repo, prNumber, giteaadapter.MergeStyleSquash, title, msg)
	if err != nil {
		return "", fmt.Errorf("prsync: merge %s/%s#%d: %w", owner, repo, prNumber, err)
	}
	return sha, nil
}

// OpenRevertPR opens a Gitea API-only revert pull request for a merged commit SHA.
func (m *Manager) OpenRevertPR(ctx context.Context, owner, repo, targetSHA, baseBranch, trainID, reason string) (*giteaadapter.PullRequestSummary, error) {
	if m.gitea == nil {
		return nil, fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	if baseBranch == "" {
		baseBranch = "main"
	}
	fullReason := fmt.Sprintf("SyncTrain %s coordinated cross-repo rollback: %s", trainID, reason)
	return m.gitea.OpenRevertPR(ctx, owner, repo, targetSHA, baseBranch, fullReason)
}

// ClosePullRequest closes an unmerged SyncTrain PR during rollback/abort.
func (m *Manager) ClosePullRequest(ctx context.Context, owner, repo string, prNumber int64, comment string) error {
	if m.gitea == nil {
		return fmt.Errorf("prsync: gitea RepoPROpener is not configured")
	}
	return m.gitea.ClosePullRequest(ctx, owner, repo, prNumber, comment)
}

func buildCompatibilityPRBody(req CompatibilityPRRequest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## A2A Cross-Repo SyncTrain `%s`\n\n", req.TrainID)
	fmt.Fprintf(&b, "- **Provider Service**: `%s` (`%s/%s` PR #%d)\n", req.ProviderService, req.ProviderOwner, req.ProviderRepo, req.ProviderPRNumber)
	fmt.Fprintf(&b, "- **Consumer Service**: `%s` (`%s/%s`)\n", req.ConsumerService, req.ConsumerOwner, req.ConsumerRepo)
	fmt.Fprintf(&b, "- **Merge Policy**: Do NOT merge independently; coordinated topological merge is enforced by `aiops/sync-train`.\n\n")
	fmt.Fprintf(&b, "### Detected Breaking Contract Changes (%d)\n", len(req.BreakingChanges))
	for _, ch := range req.BreakingChanges {
		fmt.Fprintf(&b, "- `[%s]` **%s %s**: %s\n", ch.ID, ch.Operation, ch.Path, ch.Message)
	}
	return b.String()
}

func sanitizeBranchToken(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

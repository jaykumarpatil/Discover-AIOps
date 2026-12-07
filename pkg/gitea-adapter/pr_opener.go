package giteaadapter

import (
	"context"
	"fmt"
	"strings"
)

// BlankRepoMode controls whether CreateBlankRepo initializes an empty bare repo
// or commits a starter README.md on the default branch.
type BlankRepoMode string

const (
	// BlankRepoMinimal creates a repository initialized with a starter README.md on main
	// so developers and workspace-sync have an immediate valid HEAD.
	BlankRepoMinimal BlankRepoMode = "blank_minimal"
	// BlankRepoEmpty creates a completely bare repository with zero commits.
	BlankRepoEmpty BlankRepoMode = "blank_empty"
)

// MergeStyle specifies how Gitea merges a pull request.
type MergeStyle string

const (
	MergeStyleMerge  MergeStyle = "merge"
	MergeStyleSquash MergeStyle = "squash"
	MergeStyleRebase MergeStyle = "rebase"
)

// ReviewState specifies a pull request review verdict.
type ReviewState string

const (
	ReviewStateApprove        ReviewState = "APPROVED"
	ReviewStateRequestChanges ReviewState = "REQUEST_CHANGES"
	ReviewStateComment        ReviewState = "COMMENT"
)

// CreateBlankRepoOptions configures CreateBlankRepo.
type CreateBlankRepoOptions struct {
	Owner         string        `json:"owner,omitempty"`
	IsOrg         bool          `json:"is_org,omitempty"`
	Name          string        `json:"name"`
	Description   string        `json:"description,omitempty"`
	Private       bool          `json:"private"`
	DefaultBranch string        `json:"default_branch,omitempty"` // defaults to "main"
	Mode          BlankRepoMode `json:"mode"`                     // BlankRepoMinimal (default) or BlankRepoEmpty
	ReadmeContent string        `json:"readme_content,omitempty"` // optional custom README.md for BlankRepoMinimal
}

// FileChange describes a single file creation, update, or deletion in OpenFixPR.
type FileChange struct {
	Path    string `json:"path"`
	Content []byte `json:"content,omitempty"`
	Delete  bool   `json:"delete,omitempty"`
}

// OpenFixPROptions configures OpenFixPR, which creates a branch, commits one or
// more file changes via Gitea HTTP APIs, and opens a pull request.
type OpenFixPROptions struct {
	Owner         string       `json:"owner"`
	Repo          string       `json:"repo"`
	BaseBranch    string       `json:"base_branch,omitempty"` // defaults to "main"
	HeadBranch    string       `json:"head_branch"`
	Title         string       `json:"title"`
	Body          string       `json:"body"`
	CommitMessage string       `json:"commit_message,omitempty"`
	Files         []FileChange `json:"files"`
	Labels        []string     `json:"labels,omitempty"`
}

// CommitStatusInput describes a commit status update posted via SetCommitStatus.
type CommitStatusInput struct {
	Context     string `json:"context"` // e.g. "aiops/sync-train", "aiops/timeout-budget"
	State       string `json:"state"`   // "pending", "success", "failure", "error", "warning"
	Description string `json:"description,omitempty"`
	TargetURL   string `json:"target_url,omitempty"`
}

// RepoPROpener performs Git, repository, webhook, tag, commit-status, and PR
// mutations strictly over the Gitea HTTP REST API (zero os/exec git CLI).
//
// ONLY adk-orchestrator and a2a-sync-agent may import RepoPROpener.
type RepoPROpener interface {
	RepoReader
	CreateBlankRepo(ctx context.Context, opts CreateBlankRepoOptions) (*RepoSummary, error)
	EnsureWebhook(ctx context.Context, owner, repo, targetURL, secret string, events []string) (int64, error)
	DeleteWebhook(ctx context.Context, owner, repo string, hookID int64) error
	OpenFixPR(ctx context.Context, opts OpenFixPROptions) (*PullRequestSummary, error)
	MergePullRequest(ctx context.Context, owner, repo string, prNumber int64, style MergeStyle, title, message string) (string, error)
	ClosePullRequest(ctx context.Context, owner, repo string, prNumber int64, comment string) error
	ReviewPullRequest(ctx context.Context, owner, repo string, prNumber int64, state ReviewState, body string) error
	OpenRevertPR(ctx context.Context, owner, repo, targetSHA, baseBranch, reason string) (*PullRequestSummary, error)
	CherryPickToBranch(ctx context.Context, owner, repo, commitSHA, targetBranch string) (string, error)
	CreateTag(ctx context.Context, owner, repo, tagName, targetSHA, message string) error
	SetCommitStatus(ctx context.Context, owner, repo, sha string, status CommitStatusInput) error
	CreateOrUpdateFile(ctx context.Context, owner, repo, branch, filePath, message string, content []byte) (string, error)
	EnsureBranch(ctx context.Context, owner, repo, newBranch, fromRef string) error
}

// validateMergeStyle checks that style is one of merge, squash, or rebase.
func validateMergeStyle(style MergeStyle) (MergeStyle, error) {
	if style == "" {
		return MergeStyleSquash, nil
	}
	switch style {
	case MergeStyleMerge, MergeStyleSquash, MergeStyleRebase:
		return style, nil
	default:
		return "", fmt.Errorf("%w: unsupported merge style %q", ErrInvalidArgument, style)
	}
}

// validateReviewState checks that state is APPROVED, REQUEST_CHANGES, or COMMENT.
func validateReviewState(state ReviewState) error {
	switch state {
	case ReviewStateApprove, ReviewStateRequestChanges, ReviewStateComment:
		return nil
	default:
		return fmt.Errorf("%w: unsupported review state %q", ErrInvalidArgument, state)
	}
}

// validateStatusState checks that state is a valid Gitea commit status state.
func validateStatusState(state string) error {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "pending", "success", "failure", "error", "warning":
		return nil
	default:
		return fmt.Errorf("%w: unsupported commit status state %q", ErrInvalidArgument, state)
	}
}

// validateBlankRepoOptions normalizes defaults and validates CreateBlankRepoOptions.
func validateBlankRepoOptions(opts CreateBlankRepoOptions) (CreateBlankRepoOptions, error) {
	opts.Name = strings.TrimSpace(opts.Name)
	if opts.Name == "" {
		return opts, fmt.Errorf("%w: repository name is required", ErrInvalidArgument)
	}
	if opts.DefaultBranch == "" {
		opts.DefaultBranch = "main"
	}
	if opts.Mode == "" {
		opts.Mode = BlankRepoMinimal
	}
	switch opts.Mode {
	case BlankRepoMinimal, BlankRepoEmpty:
	default:
		return opts, fmt.Errorf("%w: unsupported blank repo mode %q", ErrInvalidArgument, opts.Mode)
	}
	return opts, nil
}

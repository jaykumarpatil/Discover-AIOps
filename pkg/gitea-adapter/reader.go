// Package giteaadapter provides a pure-HTTP Gitea REST API adapter with
// compile-time and runtime read-only isolation (RepoReader vs RepoPROpener),
// custom CA TLS trust, bootstrap initialization helpers, and an in-memory mock.
//
// Zero os/exec or local git CLI invocations are used anywhere in this package.
package giteaadapter

import (
	"context"
	"errors"
	"time"
)

// Sentinel errors returned by RepoReader, RepoPROpener, and initialization helpers.
var (
	// ErrNotFound indicates the requested Gitea resource (repo, file, branch, PR, hook, org) was not found.
	ErrNotFound = errors.New("gitea resource not found")
	// ErrMergeConflict indicates Gitea rejected a pull request merge (HTTP 409 / non-mergeable).
	ErrMergeConflict = errors.New("gitea pull request merge conflict")
	// ErrInvalidArgument indicates a caller supplied an empty or invalid parameter.
	ErrInvalidArgument = errors.New("invalid gitea adapter argument")
	// ErrInvalidCAPEM indicates the supplied CA PEM bundle contained no valid X.509 certificates.
	ErrInvalidCAPEM = errors.New("invalid CA certificate PEM bundle")
	// ErrBasicAuthRequired indicates an endpoint (such as access token creation) requires BasicAuth credentials.
	ErrBasicAuthRequired = errors.New("gitea basic auth credentials required")
)

// RepoSummary describes a Gitea repository discovered or created through the API.
type RepoSummary struct {
	ID            int64     `json:"id"`
	Owner         string    `json:"owner"`
	Name          string    `json:"name"`
	FullName      string    `json:"full_name"`
	Description   string    `json:"description,omitempty"`
	DefaultBranch string    `json:"default_branch"`
	Private       bool      `json:"private"`
	Empty         bool      `json:"empty"`
	Archived      bool      `json:"archived"`
	CloneURL      string    `json:"clone_url,omitempty"`
	HTMLURL       string    `json:"html_url,omitempty"`
	CreatedAt     time.Time `json:"created_at,omitempty"`
	UpdatedAt     time.Time `json:"updated_at,omitempty"`
}

// CommitSummary describes a commit returned by ListCommits or CompareCommits.
type CommitSummary struct {
	SHA          string    `json:"sha"`
	Message      string    `json:"message"`
	AuthorName   string    `json:"author_name,omitempty"`
	AuthorEmail  string    `json:"author_email,omitempty"`
	Timestamp    time.Time `json:"timestamp,omitempty"`
	HTMLURL      string    `json:"html_url,omitempty"`
	Parents      []string  `json:"parents,omitempty"`
	ChangedFiles []string  `json:"changed_files,omitempty"`
}

// CommitDiff summarizes the commits and changed file paths between baseSHA and headSHA.
type CommitDiff struct {
	BaseSHA      string          `json:"base_sha"`
	HeadSHA      string          `json:"head_sha"`
	TotalCommits int             `json:"total_commits"`
	Commits      []CommitSummary `json:"commits,omitempty"`
	ChangedFiles []string        `json:"changed_files,omitempty"`
	RawDiff      string          `json:"raw_diff,omitempty"`
}

// PullRequestSummary describes a Gitea pull request.
type PullRequestSummary struct {
	ID             int64      `json:"id"`
	Number         int64      `json:"number"`
	Title          string     `json:"title"`
	Body           string     `json:"body,omitempty"`
	State          string     `json:"state"` // "open", "closed", or "merged"
	Draft          bool       `json:"draft"`
	Mergeable      bool       `json:"mergeable"`
	Merged         bool       `json:"merged"`
	MergeCommitSHA string     `json:"merge_commit_sha,omitempty"`
	HeadBranch     string     `json:"head_branch"`
	HeadSHA        string     `json:"head_sha,omitempty"`
	BaseBranch     string     `json:"base_branch"`
	BaseSHA        string     `json:"base_sha,omitempty"`
	Author         string     `json:"author,omitempty"`
	Labels         []string   `json:"labels,omitempty"`
	HTMLURL        string     `json:"html_url,omitempty"`
	CreatedAt      time.Time  `json:"created_at,omitempty"`
	UpdatedAt      time.Time  `json:"updated_at,omitempty"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
}

// CommitStatus describes a single CI or governance commit status on a git ref/SHA
// (e.g. "aiops/sync-train", "aiops/timeout-budget").
type CommitStatus struct {
	ID          int64     `json:"id"`
	Context     string    `json:"context"`
	State       string    `json:"state"` // "pending", "success", "error", "failure", "warning"
	Description string    `json:"description,omitempty"`
	TargetURL   string    `json:"target_url,omitempty"`
	Creator     string    `json:"creator,omitempty"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

// RepoReader is the strictly read-only Gitea interface.
//
// Services such as incident-engine import ONLY RepoReader (enforced via
// compile-time AST isolation tests) so they cannot create, modify, or merge
// branches, files, webhooks, or pull requests.
type RepoReader interface {
	DiscoverRepos(ctx context.Context) ([]RepoSummary, error)
	GetFileContents(ctx context.Context, owner, repo, ref, filePath string) ([]byte, error)
	ListCommits(ctx context.Context, owner, repo, branch string, limit int) ([]CommitSummary, error)
	GetCommitDiff(ctx context.Context, owner, repo, sha string) (string, error)
	CompareCommits(ctx context.Context, owner, repo, baseSHA, headSHA string) (*CommitDiff, error)
	ListPullRequests(ctx context.Context, owner, repo, state string) ([]PullRequestSummary, error)
	GetPullRequestDiff(ctx context.Context, owner, repo string, prNumber int64) (string, error)
	GetCommitChecks(ctx context.Context, owner, repo, ref string) ([]CommitStatus, error)
}

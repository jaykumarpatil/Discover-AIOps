package giteaadapter

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"code.gitea.io/sdk/gitea"
)

const (
	defaultHTTPTimeout = 30 * time.Second
	defaultPageSize    = 50
)

// Compile-time interface assertions.
var (
	_ RepoReader   = (*Client)(nil)
	_ RepoPROpener = (*Client)(nil)
	_ RepoReader   = (*readOnlyClient)(nil)
)

// Config configures a Gitea HTTP API client.
type Config struct {
	// BaseURL is the Gitea server URL (e.g. "https://gitea.demo.test"). Required.
	BaseURL string
	// Token is a Gitea personal access token or OAuth2 token.
	Token string
	// Username and Password enable HTTP BasicAuth (required for bootstrap CreateAccessToken).
	Username string
	Password string
	// CAPEM is an optional PEM-encoded Root CA certificate bundle (e.g. aiops-root-ca-pub).
	CAPEM []byte
	// CACertFile is an optional filesystem path to a PEM CA certificate (e.g. /etc/ssl/aiops/ca.crt).
	CACertFile string
	// HTTPClient optionally overrides the constructed HTTP client.
	HTTPClient *http.Client
	// Timeout sets the HTTP client request timeout (defaults to 30s).
	Timeout time.Duration
	// ServerVersion optionally pins the Gitea version string to avoid an initial /api/v1/version call.
	ServerVersion string
	// SkipVersionCheck skips the initial /api/v1/version call when ServerVersion is empty.
	SkipVersionCheck bool
}

// NewCustomCAHTTPClient returns an *http.Client that trusts the system root CAs
// plus any certificates in caPEM (for example the aiops-root-ca-pub bundle).
//
// TLS certificate verification is NEVER disabled (InsecureSkipVerify is always false)
// and TLS 1.2 is enforced as the minimum protocol version.
func NewCustomCAHTTPClient(caPEM []byte, timeout time.Duration) (*http.Client, error) {
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}

	rootCAs, err := x509.SystemCertPool()
	if err != nil || rootCAs == nil {
		rootCAs = x509.NewCertPool()
	}

	if len(caPEM) > 0 {
		if ok := rootCAs.AppendCertsFromPEM(caPEM); !ok {
			return nil, fmt.Errorf("%w: failed to parse any certificates from PEM data", ErrInvalidCAPEM)
		}
	}

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS12,
			RootCAs:    rootCAs,
		},
	}

	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}, nil
}

// NewCustomCAHTTPClientFromFile reads a CA PEM certificate file (such as mounted
// aiops-root-ca-pub at /etc/ssl/aiops/ca.crt) and returns a custom-CA *http.Client.
func NewCustomCAHTTPClientFromFile(caCertPath string, timeout time.Duration) (*http.Client, error) {
	if strings.TrimSpace(caCertPath) == "" {
		return nil, fmt.Errorf("%w: caCertPath is required", ErrInvalidArgument)
	}
	caPEM, err := os.ReadFile(caCertPath)
	if err != nil {
		return nil, fmt.Errorf("read CA certificate file %q: %w", caCertPath, err)
	}
	return NewCustomCAHTTPClient(caPEM, timeout)
}

// Client is a thread-safe Gitea REST API client implementing both RepoReader
// and RepoPROpener using strictly HTTP requests (zero os/exec calls).
type Client struct {
	baseURL       string
	token         string
	username      string
	password      string
	httpClient    *http.Client
	serverVersion string
}

// NewClient constructs a Gitea REST API client trusting the configured custom CA.
func NewClient(cfg Config) (*Client, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("%w: BaseURL is required", ErrInvalidArgument)
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		caPEM := cfg.CAPEM
		if len(caPEM) == 0 && strings.TrimSpace(cfg.CACertFile) != "" {
			var err error
			caPEM, err = os.ReadFile(cfg.CACertFile)
			if err != nil {
				return nil, fmt.Errorf("read CACertFile %q: %w", cfg.CACertFile, err)
			}
		}
		var err error
		httpClient, err = NewCustomCAHTTPClient(caPEM, cfg.Timeout)
		if err != nil {
			return nil, err
		}
	}

	c := &Client{
		baseURL:       baseURL,
		token:         cfg.Token,
		username:      cfg.Username,
		password:      cfg.Password,
		httpClient:    httpClient,
		serverVersion: cfg.ServerVersion,
	}

	// Probe server version once unless caller pinned it or requested SkipVersionCheck.
	// Using gitea.NewClient with SetHTTPClient guarantees TLS verification uses our custom CA.
	if cfg.ServerVersion == "" && !cfg.SkipVersionCheck {
		opts := c.baseSDKOptions(context.Background(), false)
		sdk, err := gitea.NewClient(c.baseURL, opts...)
		if err != nil {
			return nil, fmt.Errorf("initialize gitea SDK client: %w", err)
		}
		if ver, _, verErr := sdk.ServerVersion(); verErr == nil && ver != "" {
			c.serverVersion = ver
		}
	}

	return c, nil
}

// NewReadOnlyClient returns a strictly read-only RepoReader wrapper backed by
// Client. Even a runtime type assertion to RepoPROpener fails (returns false).
func NewReadOnlyClient(cfg Config) (RepoReader, error) {
	c, err := NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return WrapReadOnly(c), nil
}

// WrapReadOnly wraps any RepoReader into an unexported read-only facade so
// callers (such as incident-engine) cannot type-assert to RepoPROpener.
func WrapReadOnly(r RepoReader) RepoReader {
	if r == nil {
		return nil
	}
	if ro, ok := r.(*readOnlyClient); ok {
		return ro
	}
	return &readOnlyClient{r: r}
}

// BaseURL returns the configured Gitea base URL.
func (c *Client) BaseURL() string {
	return c.baseURL
}

// HTTPClient returns the underlying custom-CA *http.Client.
func (c *Client) HTTPClient() *http.Client {
	return c.httpClient
}

func (c *Client) baseSDKOptions(ctx context.Context, withCachedVersion bool) []gitea.ClientOption {
	if ctx == nil {
		ctx = context.Background()
	}
	opts := []gitea.ClientOption{
		gitea.SetHTTPClient(c.httpClient),
		gitea.SetContext(ctx),
	}
	if withCachedVersion {
		// Passing cached version (or "" when SkipVersionCheck) avoids any extra /api/v1/version RPC
		// and ensures zero shared mutable state across concurrent goroutines.
		opts = append(opts, gitea.SetGiteaVersion(c.serverVersion))
	}
	if c.token != "" {
		opts = append(opts, gitea.SetToken(c.token))
	}
	if c.username != "" || c.password != "" {
		opts = append(opts, gitea.SetBasicAuth(c.username, c.password))
	}
	return opts
}

// sdkForContext builds a lightweight, goroutine-safe Gitea SDK client bound to ctx
// sharing c.httpClient's connection pool and custom CA TLS configuration.
func (c *Client) sdkForContext(ctx context.Context) (*gitea.Client, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sdk, err := gitea.NewClient(c.baseURL, c.baseSDKOptions(ctx, true)...)
	if err != nil {
		return nil, fmt.Errorf("create context-scoped gitea SDK client: %w", err)
	}
	return sdk, nil
}

// --- RepoReader Implementation ---

// DiscoverRepos lists all repositories visible to the authenticated Gitea identity.
func (c *Client) DiscoverRepos(ctx context.Context) ([]RepoSummary, error) {
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	var out []RepoSummary
	for page := 1; ; page++ {
		repos, resp, err := sdk.ListMyRepos(gitea.ListReposOptions{
			ListOptions: gitea.ListOptions{Page: page, PageSize: defaultPageSize},
		})
		if err != nil {
			return nil, wrapGiteaErr("discover repos", resp, err)
		}
		for _, r := range repos {
			out = append(out, toRepoSummary(r))
		}
		if len(repos) < defaultPageSize {
			break
		}
	}
	return out, nil
}

// GetFileContents fetches raw file bytes at ref (branch, tag, or commit SHA).
func (c *Client) GetFileContents(ctx context.Context, owner, repo, ref, filePath string) ([]byte, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if strings.TrimSpace(filePath) == "" {
		return nil, fmt.Errorf("%w: filePath is required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	contents, resp, err := sdk.GetContents(owner, repo, ref, filePath)
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("get file contents %s/%s:%s@%s", owner, repo, filePath, ref), resp, err)
	}
	if contents != nil && contents.Content != nil {
		cleaned := strings.ReplaceAll(*contents.Content, "\n", "")
		decoded, decErr := base64.StdEncoding.DecodeString(cleaned)
		if decErr != nil {
			return nil, fmt.Errorf("decode base64 contents for %s/%s:%s: %w", owner, repo, filePath, decErr)
		}
		return decoded, nil
	}

	raw, rawResp, rawErr := sdk.GetFile(owner, repo, ref, filePath)
	if rawErr != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("get raw file %s/%s:%s@%s", owner, repo, filePath, ref), rawResp, rawErr)
	}
	return raw, nil
}

// ListCommits returns commits on branch (or default branch if empty) up to limit.
func (c *Client) ListCommits(ctx context.Context, owner, repo, branch string, limit int) ([]CommitSummary, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	var out []CommitSummary
	pageSize := min(limit, defaultPageSize)
	for page := 1; len(out) < limit; page++ {
		commits, resp, err := sdk.ListRepoCommits(owner, repo, gitea.ListCommitOptions{
			ListOptions: gitea.ListOptions{Page: page, PageSize: pageSize},
			SHA:         branch,
			Files:       true,
		})
		if err != nil {
			return nil, wrapGiteaErr(fmt.Sprintf("list commits %s/%s@%s", owner, repo, branch), resp, err)
		}
		for _, cm := range commits {
			out = append(out, toCommitSummary(cm))
			if len(out) >= limit {
				break
			}
		}
		if len(commits) < pageSize {
			break
		}
	}
	return out, nil
}

// GetCommitDiff returns the unified diff for a single commit SHA.
func (c *Client) GetCommitDiff(ctx context.Context, owner, repo, sha string) (string, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	if strings.TrimSpace(sha) == "" {
		return "", fmt.Errorf("%w: commit sha is required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	diffBytes, resp, err := sdk.GetCommitDiff(owner, repo, sha)
	if err != nil {
		return "", wrapGiteaErr(fmt.Sprintf("get commit diff %s/%s@%s", owner, repo, sha), resp, err)
	}
	return string(diffBytes), nil
}

// CompareCommits returns the commits and deduplicated changed file paths between baseSHA and headSHA.
func (c *Client) CompareCommits(ctx context.Context, owner, repo, baseSHA, headSHA string) (*CommitDiff, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseSHA) == "" || strings.TrimSpace(headSHA) == "" {
		return nil, fmt.Errorf("%w: baseSHA and headSHA are required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	cmp, resp, err := sdk.CompareCommits(owner, repo, baseSHA, headSHA)
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("compare commits %s/%s %s..%s", owner, repo, baseSHA, headSHA), resp, err)
	}

	fileSet := make(map[string]struct{})
	commits := make([]CommitSummary, 0, len(cmp.Commits))
	for _, cm := range cmp.Commits {
		summary := toCommitSummary(cm)
		commits = append(commits, summary)
		for _, f := range summary.ChangedFiles {
			fileSet[f] = struct{}{}
		}
	}
	changedFiles := make([]string, 0, len(fileSet))
	for f := range fileSet {
		changedFiles = append(changedFiles, f)
	}
	sort.Strings(changedFiles)

	total := cmp.TotalCommits
	if total == 0 {
		total = len(commits)
	}
	return &CommitDiff{
		BaseSHA:      baseSHA,
		HeadSHA:      headSHA,
		TotalCommits: total,
		Commits:      commits,
		ChangedFiles: changedFiles,
	}, nil
}

// ListPullRequests lists pull requests filtered by state ("open", "closed", or "all").
func (c *Client) ListPullRequests(ctx context.Context, owner, repo, state string) ([]PullRequestSummary, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	stateType := normalizePRStateFilter(state)
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	var out []PullRequestSummary
	for page := 1; ; page++ {
		prs, resp, err := sdk.ListRepoPullRequests(owner, repo, gitea.ListPullRequestsOptions{
			ListOptions: gitea.ListOptions{Page: page, PageSize: defaultPageSize},
			State:       stateType,
		})
		if err != nil {
			return nil, wrapGiteaErr(fmt.Sprintf("list pull requests %s/%s", owner, repo), resp, err)
		}
		for _, pr := range prs {
			out = append(out, toPullRequestSummary(pr))
		}
		if len(prs) < defaultPageSize {
			break
		}
	}
	return out, nil
}

// GetPullRequestDiff returns the unified diff for a pull request.
func (c *Client) GetPullRequestDiff(ctx context.Context, owner, repo string, prNumber int64) (string, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	if prNumber <= 0 {
		return "", fmt.Errorf("%w: prNumber must be positive", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	diffBytes, resp, err := sdk.GetPullRequestDiff(owner, repo, prNumber, gitea.PullRequestDiffOptions{})
	if err != nil {
		return "", wrapGiteaErr(fmt.Sprintf("get PR #%d diff in %s/%s", prNumber, owner, repo), resp, err)
	}
	return string(diffBytes), nil
}

// GetCommitChecks lists commit statuses for a commit SHA or ref.
func (c *Client) GetCommitChecks(ctx context.Context, owner, repo, ref string) ([]CommitStatus, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	if strings.TrimSpace(ref) == "" {
		return nil, fmt.Errorf("%w: ref is required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	var out []CommitStatus
	for page := 1; ; page++ {
		statuses, resp, err := sdk.ListStatuses(owner, repo, ref, gitea.ListStatusesOption{
			ListOptions: gitea.ListOptions{Page: page, PageSize: defaultPageSize},
		})
		if err != nil {
			return nil, wrapGiteaErr(fmt.Sprintf("list commit checks %s/%s@%s", owner, repo, ref), resp, err)
		}
		for _, st := range statuses {
			out = append(out, toCommitStatus(st))
		}
		if len(statuses) < defaultPageSize {
			break
		}
	}
	return out, nil
}

// --- RepoPROpener Implementation ---

// CreateBlankRepo creates a new repository in either blank_minimal (with starter
// README.md on main) or blank_empty (bare repository with zero commits) mode.
func (c *Client) CreateBlankRepo(ctx context.Context, opts CreateBlankRepoOptions) (*RepoSummary, error) {
	opts, err := validateBlankRepoOptions(opts)
	if err != nil {
		return nil, err
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	createOpt := gitea.CreateRepoOption{
		Name:          opts.Name,
		Description:   opts.Description,
		Private:       opts.Private,
		DefaultBranch: opts.DefaultBranch,
		AutoInit:      opts.Mode == BlankRepoMinimal && opts.ReadmeContent == "",
	}
	if createOpt.AutoInit {
		createOpt.Readme = "Default"
	}

	var (
		created *gitea.Repository
		resp    *gitea.Response
	)
	if opts.IsOrg && opts.Owner != "" {
		created, resp, err = sdk.CreateOrgRepo(opts.Owner, createOpt)
	} else {
		created, resp, err = sdk.CreateRepo(createOpt)
	}
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("create blank repo %s", opts.Name), resp, err)
	}

	summary := toRepoSummary(created)
	if summary.Owner == "" {
		summary.Owner = opts.Owner
	}
	if summary.DefaultBranch == "" {
		summary.DefaultBranch = opts.DefaultBranch
	}

	// For blank_minimal with custom README content, commit README.md on the default branch.
	if opts.Mode == BlankRepoMinimal && opts.ReadmeContent != "" {
		if _, fileErr := c.CreateOrUpdateFile(
			ctx,
			summary.Owner,
			summary.Name,
			summary.DefaultBranch,
			"README.md",
			"chore: initialize repository README",
			[]byte(opts.ReadmeContent),
		); fileErr != nil {
			return nil, fmt.Errorf("create starter README.md in %s/%s: %w", summary.Owner, summary.Name, fileErr)
		}
		summary.Empty = false
	}

	return &summary, nil
}

// EnsureWebhook idempotently creates or updates a Gitea webhook for targetURL.
func (c *Client) EnsureWebhook(ctx context.Context, owner, repo, targetURL, secret string, events []string) (int64, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return 0, err
	}
	targetURL = strings.TrimSpace(targetURL)
	if targetURL == "" {
		return 0, fmt.Errorf("%w: targetURL is required", ErrInvalidArgument)
	}
	if len(events) == 0 {
		events = []string{"push", "pull_request", "pull_request_sync", "create", "delete"}
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return 0, err
	}

	hooks, resp, err := sdk.ListRepoHooks(owner, repo, gitea.ListHooksOptions{
		ListOptions: gitea.ListOptions{Page: 1, PageSize: defaultPageSize},
	})
	if err != nil {
		return 0, wrapGiteaErr(fmt.Sprintf("list webhooks %s/%s", owner, repo), resp, err)
	}

	cfg := map[string]string{
		"url":          targetURL,
		"content_type": "json",
		"secret":       secret,
	}
	active := true
	for _, h := range hooks {
		if h != nil && h.Config["url"] == targetURL {
			editResp, editErr := sdk.EditRepoHook(owner, repo, h.ID, gitea.EditHookOption{
				Config: cfg,
				Events: events,
				Active: &active,
			})
			if editErr != nil {
				return 0, wrapGiteaErr(fmt.Sprintf("update webhook %d on %s/%s", h.ID, owner, repo), editResp, editErr)
			}
			return h.ID, nil
		}
	}

	created, createResp, createErr := sdk.CreateRepoHook(owner, repo, gitea.CreateHookOption{
		Type:   gitea.HookTypeGitea,
		Config: cfg,
		Events: events,
		Active: true,
	})
	if createErr != nil {
		return 0, wrapGiteaErr(fmt.Sprintf("create webhook on %s/%s", owner, repo), createResp, createErr)
	}
	return created.ID, nil
}

// DeleteWebhook deletes a webhook by ID from owner/repo.
func (c *Client) DeleteWebhook(ctx context.Context, owner, repo string, hookID int64) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if hookID <= 0 {
		return fmt.Errorf("%w: hookID must be positive", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}
	resp, err := sdk.DeleteRepoHook(owner, repo, hookID)
	if err != nil {
		return wrapGiteaErr(fmt.Sprintf("delete webhook %d on %s/%s", hookID, owner, repo), resp, err)
	}
	return nil
}

// OpenFixPR creates headBranch from baseBranch, commits one or more file changes
// purely via the Gitea REST API, and opens a pull request with optional labels.
func (c *Client) OpenFixPR(ctx context.Context, opts OpenFixPROptions) (*PullRequestSummary, error) {
	if err := requireOwnerRepo(opts.Owner, opts.Repo); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.HeadBranch) == "" {
		return nil, fmt.Errorf("%w: HeadBranch is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(opts.Title) == "" {
		return nil, fmt.Errorf("%w: Title is required", ErrInvalidArgument)
	}
	if len(opts.Files) == 0 {
		return nil, fmt.Errorf("%w: at least one FileChange is required", ErrInvalidArgument)
	}
	if opts.BaseBranch == "" {
		opts.BaseBranch = "main"
	}
	commitMsg := opts.CommitMessage
	if strings.TrimSpace(commitMsg) == "" {
		commitMsg = opts.Title
	}

	if err := c.EnsureBranch(ctx, opts.Owner, opts.Repo, opts.HeadBranch, opts.BaseBranch); err != nil {
		return nil, err
	}

	if err := c.applyFileChanges(ctx, opts.Owner, opts.Repo, opts.HeadBranch, commitMsg, opts.Files); err != nil {
		return nil, err
	}

	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	labelIDs, err := c.resolveLabelIDs(sdk, opts.Owner, opts.Repo, opts.Labels)
	if err != nil {
		return nil, err
	}

	pr, resp, err := sdk.CreatePullRequest(opts.Owner, opts.Repo, gitea.CreatePullRequestOption{
		Head:   opts.HeadBranch,
		Base:   opts.BaseBranch,
		Title:  opts.Title,
		Body:   opts.Body,
		Labels: labelIDs,
	})
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("create pull request %s -> %s in %s/%s", opts.HeadBranch, opts.BaseBranch, opts.Owner, opts.Repo), resp, err)
	}
	summary := toPullRequestSummary(pr)
	return &summary, nil
}

// MergePullRequest merges a PR using the requested style (merge, squash, rebase)
// and returns the resulting merge commit SHA.
func (c *Client) MergePullRequest(ctx context.Context, owner, repo string, prNumber int64, style MergeStyle, title, message string) (string, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	if prNumber <= 0 {
		return "", fmt.Errorf("%w: prNumber must be positive", ErrInvalidArgument)
	}
	validStyle, err := validateMergeStyle(style)
	if err != nil {
		return "", err
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	merged, resp, err := sdk.MergePullRequest(owner, repo, prNumber, gitea.MergePullRequestOption{
		Style:   gitea.MergeStyle(validStyle),
		Title:   title,
		Message: message,
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return "", fmt.Errorf("%w: PR #%d in %s/%s: %v", ErrMergeConflict, prNumber, owner, repo, err)
		}
		return "", wrapGiteaErr(fmt.Sprintf("merge PR #%d in %s/%s", prNumber, owner, repo), resp, err)
	}
	if !merged {
		return "", fmt.Errorf("%w: PR #%d in %s/%s was not merged", ErrMergeConflict, prNumber, owner, repo)
	}

	pr, prResp, prErr := sdk.GetPullRequest(owner, repo, prNumber)
	if prErr != nil {
		return "", wrapGiteaErr(fmt.Sprintf("fetch merged PR #%d in %s/%s", prNumber, owner, repo), prResp, prErr)
	}
	if pr != nil && pr.MergedCommitID != nil {
		return *pr.MergedCommitID, nil
	}
	return "", nil
}

// ClosePullRequest optionally posts a closing comment and closes the PR.
func (c *Client) ClosePullRequest(ctx context.Context, owner, repo string, prNumber int64, comment string) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if prNumber <= 0 {
		return fmt.Errorf("%w: prNumber must be positive", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}

	if strings.TrimSpace(comment) != "" {
		if _, resp, err := sdk.CreateIssueComment(owner, repo, prNumber, gitea.CreateIssueCommentOption{Body: comment}); err != nil {
			return wrapGiteaErr(fmt.Sprintf("comment on PR #%d in %s/%s", prNumber, owner, repo), resp, err)
		}
	}

	closed := gitea.StateClosed
	if _, resp, err := sdk.EditPullRequest(owner, repo, prNumber, gitea.EditPullRequestOption{State: &closed}); err != nil {
		return wrapGiteaErr(fmt.Sprintf("close PR #%d in %s/%s", prNumber, owner, repo), resp, err)
	}
	return nil
}

// ReviewPullRequest submits a review (APPROVED, REQUEST_CHANGES, COMMENT) on a PR.
func (c *Client) ReviewPullRequest(ctx context.Context, owner, repo string, prNumber int64, state ReviewState, body string) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if prNumber <= 0 {
		return fmt.Errorf("%w: prNumber must be positive", ErrInvalidArgument)
	}
	if err := validateReviewState(state); err != nil {
		return err
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}

	if _, resp, err := sdk.CreatePullReview(owner, repo, prNumber, gitea.CreatePullReviewOptions{
		State: gitea.ReviewStateType(state),
		Body:  body,
	}); err != nil {
		return wrapGiteaErr(fmt.Sprintf("review PR #%d in %s/%s", prNumber, owner, repo), resp, err)
	}
	return nil
}

// OpenRevertPR reverts targetSHA onto a new branch off baseBranch purely via the
// Gitea REST API (zero os/exec calls) and opens a pull request.
func (c *Client) OpenRevertPR(ctx context.Context, owner, repo, targetSHA, baseBranch, reason string) (*PullRequestSummary, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	targetSHA = strings.TrimSpace(targetSHA)
	if targetSHA == "" {
		return nil, fmt.Errorf("%w: targetSHA is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(baseBranch) == "" {
		baseBranch = "main"
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	commit, resp, err := sdk.GetSingleCommit(owner, repo, targetSHA)
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("get commit %s in %s/%s", targetSHA, owner, repo), resp, err)
	}

	affectedFiles := collectAffectedFiles(commit)
	if len(affectedFiles) == 0 {
		if rawDiff, diffErr := c.GetCommitDiff(ctx, owner, repo, targetSHA); diffErr == nil {
			affectedFiles = parseUnifiedDiffFiles(rawDiff)
		}
	}
	if len(affectedFiles) == 0 {
		return nil, fmt.Errorf("cannot revert commit %s in %s/%s: no affected files found", targetSHA, owner, repo)
	}

	var parentSHA string
	if commit != nil && len(commit.Parents) > 0 && commit.Parents[0] != nil {
		parentSHA = commit.Parents[0].SHA
	}

	changes := make([]FileChange, 0, len(affectedFiles))
	for _, fp := range affectedFiles {
		if parentSHA == "" {
			// Reverting a root commit deletes files introduced by it.
			changes = append(changes, FileChange{Path: fp, Delete: true})
			continue
		}
		prevBytes, prevErr := c.GetFileContents(ctx, owner, repo, parentSHA, fp)
		if prevErr != nil {
			if errors.Is(prevErr, ErrNotFound) {
				// File was created by targetSHA, so reverting deletes it.
				changes = append(changes, FileChange{Path: fp, Delete: true})
				continue
			}
			return nil, fmt.Errorf("read parent %s content for %s: %w", parentSHA, fp, prevErr)
		}
		changes = append(changes, FileChange{Path: fp, Content: prevBytes})
	}

	shortSHA := shortCommitSHA(targetSHA)
	revertBranch := fmt.Sprintf("aiops/revert-%s", shortSHA)
	origSubject := firstLine(commitMessage(commit))
	if origSubject == "" {
		origSubject = shortSHA
	}
	title := fmt.Sprintf("Revert %q (%s)", origSubject, shortSHA)
	body := fmt.Sprintf(
		"Automated API-only revert of commit `%s`.\n\n**Reason**: %s\n**Base Branch**: `%s`\n**Reverted Files**: %s\n",
		targetSHA,
		strings.TrimSpace(reason),
		baseBranch,
		strings.Join(affectedFiles, ", "),
	)

	return c.OpenFixPR(ctx, OpenFixPROptions{
		Owner:         owner,
		Repo:          repo,
		BaseBranch:    baseBranch,
		HeadBranch:    revertBranch,
		Title:         title,
		Body:          body,
		CommitMessage: title,
		Files:         changes,
	})
}

// CherryPickToBranch replays commitSHA onto targetBranch strictly via Gitea REST
// APIs (trying /diffpatch first, then falling back to file-level content replay)
// with zero os/exec calls, returning the resulting commit SHA.
func (c *Client) CherryPickToBranch(ctx context.Context, owner, repo, commitSHA, targetBranch string) (string, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	commitSHA = strings.TrimSpace(commitSHA)
	targetBranch = strings.TrimSpace(targetBranch)
	if commitSHA == "" || targetBranch == "" {
		return "", fmt.Errorf("%w: commitSHA and targetBranch are required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	commit, resp, err := sdk.GetSingleCommit(owner, repo, commitSHA)
	if err != nil {
		return "", wrapGiteaErr(fmt.Sprintf("get commit %s in %s/%s", commitSHA, owner, repo), resp, err)
	}

	subject := firstLine(commitMessage(commit))
	if subject == "" {
		subject = shortCommitSHA(commitSHA)
	}
	cpMessage := fmt.Sprintf("cherry-pick: %s (from %s)", subject, shortCommitSHA(commitSHA))

	// Primary path: Gitea native POST /repos/{owner}/{repo}/diffpatch API.
	if diffStr, diffErr := c.GetCommitDiff(ctx, owner, repo, commitSHA); diffErr == nil && strings.TrimSpace(diffStr) != "" {
		patchResp, httpResp, patchErr := sdk.ApplyRepoDiffPatch(owner, repo, gitea.ApplyDiffPatchFileOptions{
			FileOptions: gitea.FileOptions{
				BranchName: targetBranch,
				Message:    cpMessage,
			},
			Content: diffStr,
		})
		if patchErr == nil {
			if patchResp != nil && patchResp.Commit != nil {
				return patchResp.Commit.SHA, nil
			}
			return "", nil
		}
		// Only fall back to file-level replay if /diffpatch is unsupported on the server.
		if httpResp == nil || (httpResp.StatusCode != http.StatusNotFound && httpResp.StatusCode != http.StatusMethodNotAllowed && httpResp.StatusCode != http.StatusNotImplemented) {
			return "", wrapGiteaErr(fmt.Sprintf("apply diffpatch for cherry-pick %s onto %s", commitSHA, targetBranch), httpResp, patchErr)
		}
	}

	// Fallback path: replay each affected file from commitSHA onto targetBranch via contents API.
	affectedFiles := collectAffectedFiles(commit)
	if len(affectedFiles) == 0 {
		return "", fmt.Errorf("cannot cherry-pick commit %s in %s/%s: no affected files found", commitSHA, owner, repo)
	}

	var lastSHA string
	for _, fp := range affectedFiles {
		data, fileErr := c.GetFileContents(ctx, owner, repo, commitSHA, fp)
		if fileErr != nil {
			if errors.Is(fileErr, ErrNotFound) {
				if delErr := c.deleteFileIfExists(ctx, owner, repo, targetBranch, fp, cpMessage); delErr != nil {
					return "", delErr
				}
				continue
			}
			return "", fmt.Errorf("read file %s at %s: %w", fp, commitSHA, fileErr)
		}
		sha, writeErr := c.CreateOrUpdateFile(ctx, owner, repo, targetBranch, fp, cpMessage, data)
		if writeErr != nil {
			return "", writeErr
		}
		lastSHA = sha
	}
	return lastSHA, nil
}

// CreateTag creates an annotated or lightweight tag pointing at targetSHA.
func (c *Client) CreateTag(ctx context.Context, owner, repo, tagName, targetSHA, message string) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if strings.TrimSpace(tagName) == "" || strings.TrimSpace(targetSHA) == "" {
		return fmt.Errorf("%w: tagName and targetSHA are required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}
	if _, resp, err := sdk.CreateTag(owner, repo, gitea.CreateTagOption{
		TagName: tagName,
		Target:  targetSHA,
		Message: message,
	}); err != nil {
		return wrapGiteaErr(fmt.Sprintf("create tag %s on %s/%s@%s", tagName, owner, repo, targetSHA), resp, err)
	}
	return nil
}

// SetCommitStatus posts a commit status (e.g. "aiops/sync-train", "aiops/timeout-budget") on sha.
func (c *Client) SetCommitStatus(ctx context.Context, owner, repo, sha string, status CommitStatusInput) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if strings.TrimSpace(sha) == "" || strings.TrimSpace(status.Context) == "" {
		return fmt.Errorf("%w: sha and status.Context are required", ErrInvalidArgument)
	}
	if err := validateStatusState(status.State); err != nil {
		return err
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}
	if _, resp, err := sdk.CreateStatus(owner, repo, sha, gitea.CreateStatusOption{
		State:       gitea.StatusState(strings.ToLower(strings.TrimSpace(status.State))),
		Context:     status.Context,
		Description: status.Description,
		TargetURL:   status.TargetURL,
	}); err != nil {
		return wrapGiteaErr(fmt.Sprintf("set commit status %s on %s/%s@%s", status.Context, owner, repo, sha), resp, err)
	}
	return nil
}

// CreateOrUpdateFile creates or updates filePath on branch via the Gitea contents API
// and returns the new commit SHA.
func (c *Client) CreateOrUpdateFile(ctx context.Context, owner, repo, branch, filePath, message string, content []byte) (string, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(filePath) == "" {
		return "", fmt.Errorf("%w: branch and filePath are required", ErrInvalidArgument)
	}
	if strings.TrimSpace(message) == "" {
		message = fmt.Sprintf("chore: update %s", filePath)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	encoded := base64.StdEncoding.EncodeToString(content)
	existing, getResp, getErr := sdk.GetContents(owner, repo, branch, filePath)
	if getErr == nil && existing != nil && existing.SHA != "" {
		fileResp, updResp, updErr := sdk.UpdateFile(owner, repo, filePath, gitea.UpdateFileOptions{
			FileOptions: gitea.FileOptions{
				Message:    message,
				BranchName: branch,
			},
			SHA:     existing.SHA,
			Content: encoded,
		})
		if updErr != nil {
			return "", wrapGiteaErr(fmt.Sprintf("update file %s on %s/%s@%s", filePath, owner, repo, branch), updResp, updErr)
		}
		if fileResp != nil && fileResp.Commit != nil {
			return fileResp.Commit.SHA, nil
		}
		return "", nil
	}
	if getErr != nil && (getResp == nil || getResp.StatusCode != http.StatusNotFound) {
		return "", wrapGiteaErr(fmt.Sprintf("probe file %s on %s/%s@%s", filePath, owner, repo, branch), getResp, getErr)
	}

	fileResp, crResp, crErr := sdk.CreateFile(owner, repo, filePath, gitea.CreateFileOptions{
		FileOptions: gitea.FileOptions{
			Message:    message,
			BranchName: branch,
		},
		Content: encoded,
	})
	if crErr != nil {
		return "", wrapGiteaErr(fmt.Sprintf("create file %s on %s/%s@%s", filePath, owner, repo, branch), crResp, crErr)
	}
	if fileResp != nil && fileResp.Commit != nil {
		return fileResp.Commit.SHA, nil
	}
	return "", nil
}

// EnsureBranch idempotently ensures newBranch exists, creating it from fromRef if absent.
func (c *Client) EnsureBranch(ctx context.Context, owner, repo, newBranch, fromRef string) error {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return err
	}
	if strings.TrimSpace(newBranch) == "" {
		return fmt.Errorf("%w: newBranch is required", ErrInvalidArgument)
	}
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}

	if _, resp, err := sdk.GetRepoBranch(owner, repo, newBranch); err == nil {
		return nil
	} else if resp != nil && resp.StatusCode != http.StatusNotFound {
		return wrapGiteaErr(fmt.Sprintf("check branch %s in %s/%s", newBranch, owner, repo), resp, err)
	}

	_, resp, err := sdk.CreateBranch(owner, repo, gitea.CreateBranchOption{
		BranchName:    newBranch,
		OldBranchName: fromRef,
	})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusConflict {
			return nil
		}
		return wrapGiteaErr(fmt.Sprintf("create branch %s from %s in %s/%s", newBranch, fromRef, owner, repo), resp, err)
	}
	return nil
}

// --- Internal helpers ---

func (c *Client) applyFileChanges(ctx context.Context, owner, repo, branch, message string, files []FileChange) error {
	for _, f := range files {
		if strings.TrimSpace(f.Path) == "" {
			return fmt.Errorf("%w: file change path is required", ErrInvalidArgument)
		}
		if f.Delete {
			if err := c.deleteFileIfExists(ctx, owner, repo, branch, f.Path, message); err != nil {
				return err
			}
			continue
		}
		if _, err := c.CreateOrUpdateFile(ctx, owner, repo, branch, f.Path, message, f.Content); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) deleteFileIfExists(ctx context.Context, owner, repo, branch, filePath, message string) error {
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return err
	}
	existing, getResp, getErr := sdk.GetContents(owner, repo, branch, filePath)
	if getErr != nil {
		if getResp != nil && getResp.StatusCode == http.StatusNotFound {
			return nil
		}
		return wrapGiteaErr(fmt.Sprintf("probe file for delete %s on %s/%s@%s", filePath, owner, repo, branch), getResp, getErr)
	}
	if existing == nil || existing.SHA == "" {
		return nil
	}
	delResp, delErr := sdk.DeleteFile(owner, repo, filePath, gitea.DeleteFileOptions{
		FileOptions: gitea.FileOptions{
			Message:    message,
			BranchName: branch,
		},
		SHA: existing.SHA,
	})
	if delErr != nil {
		return wrapGiteaErr(fmt.Sprintf("delete file %s on %s/%s@%s", filePath, owner, repo, branch), delResp, delErr)
	}
	return nil
}

func (c *Client) resolveLabelIDs(sdk *gitea.Client, owner, repo string, names []string) ([]int64, error) {
	if len(names) == 0 {
		return nil, nil
	}
	existing, resp, err := sdk.ListRepoLabels(owner, repo, gitea.ListLabelsOptions{
		ListOptions: gitea.ListOptions{Page: 1, PageSize: defaultPageSize},
	})
	if err != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("list repo labels %s/%s", owner, repo), resp, err)
	}

	byName := make(map[string]int64, len(existing))
	for _, lbl := range existing {
		if lbl != nil {
			byName[strings.ToLower(lbl.Name)] = lbl.ID
		}
	}

	ids := make([]int64, 0, len(names))
	for _, raw := range names {
		name := strings.TrimSpace(raw)
		if name == "" {
			continue
		}
		if id, ok := byName[strings.ToLower(name)]; ok {
			ids = append(ids, id)
			continue
		}
		created, crResp, crErr := sdk.CreateLabel(owner, repo, gitea.CreateLabelOption{
			Name:  name,
			Color: "#1d76db",
		})
		if crErr != nil {
			return nil, wrapGiteaErr(fmt.Sprintf("create label %q on %s/%s", name, owner, repo), crResp, crErr)
		}
		ids = append(ids, created.ID)
		byName[strings.ToLower(name)] = created.ID
	}
	return ids, nil
}

// readOnlyClient enforces compile-time and runtime read-only isolation for RepoReader.
type readOnlyClient struct {
	r RepoReader
}

func (ro *readOnlyClient) DiscoverRepos(ctx context.Context) ([]RepoSummary, error) {
	return ro.r.DiscoverRepos(ctx)
}

func (ro *readOnlyClient) GetFileContents(ctx context.Context, owner, repo, ref, filePath string) ([]byte, error) {
	return ro.r.GetFileContents(ctx, owner, repo, ref, filePath)
}

func (ro *readOnlyClient) ListCommits(ctx context.Context, owner, repo, branch string, limit int) ([]CommitSummary, error) {
	return ro.r.ListCommits(ctx, owner, repo, branch, limit)
}

func (ro *readOnlyClient) GetCommitDiff(ctx context.Context, owner, repo, sha string) (string, error) {
	return ro.r.GetCommitDiff(ctx, owner, repo, sha)
}

func (ro *readOnlyClient) CompareCommits(ctx context.Context, owner, repo, baseSHA, headSHA string) (*CommitDiff, error) {
	return ro.r.CompareCommits(ctx, owner, repo, baseSHA, headSHA)
}

func (ro *readOnlyClient) ListPullRequests(ctx context.Context, owner, repo, state string) ([]PullRequestSummary, error) {
	return ro.r.ListPullRequests(ctx, owner, repo, state)
}

func (ro *readOnlyClient) GetPullRequestDiff(ctx context.Context, owner, repo string, prNumber int64) (string, error) {
	return ro.r.GetPullRequestDiff(ctx, owner, repo, prNumber)
}

func (ro *readOnlyClient) GetCommitChecks(ctx context.Context, owner, repo, ref string) ([]CommitStatus, error) {
	return ro.r.GetCommitChecks(ctx, owner, repo, ref)
}

// --- Mapping and utility helpers ---

func requireOwnerRepo(owner, repo string) error {
	if strings.TrimSpace(owner) == "" || strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%w: owner and repo are required", ErrInvalidArgument)
	}
	return nil
}

func wrapGiteaErr(op string, resp *gitea.Response, err error) error {
	if err == nil {
		return nil
	}
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return fmt.Errorf("%s: %w: %v", op, ErrNotFound, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}

func normalizePRStateFilter(state string) gitea.StateType {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "closed":
		return gitea.StateClosed
	case "all":
		return gitea.StateAll
	default:
		return gitea.StateOpen
	}
}

func toRepoSummary(r *gitea.Repository) RepoSummary {
	if r == nil {
		return RepoSummary{}
	}
	owner := ""
	if r.Owner != nil {
		owner = r.Owner.UserName
	}
	return RepoSummary{
		ID:            r.ID,
		Owner:         owner,
		Name:          r.Name,
		FullName:      r.FullName,
		Description:   r.Description,
		DefaultBranch: r.DefaultBranch,
		Private:       r.Private,
		Empty:         r.Empty,
		Archived:      r.Archived,
		CloneURL:      r.CloneURL,
		HTMLURL:       r.HTMLURL,
		CreatedAt:     r.Created,
		UpdatedAt:     r.Updated,
	}
}

func toCommitSummary(cm *gitea.Commit) CommitSummary {
	if cm == nil {
		return CommitSummary{}
	}
	var out CommitSummary
	if cm.CommitMeta != nil {
		out.SHA = cm.CommitMeta.SHA
		out.Timestamp = cm.CommitMeta.Created
	}
	out.HTMLURL = cm.HTMLURL
	if cm.RepoCommit != nil {
		out.Message = cm.RepoCommit.Message
		if cm.RepoCommit.Author != nil {
			out.AuthorName = cm.RepoCommit.Author.Name
			out.AuthorEmail = cm.RepoCommit.Author.Email
		}
	}
	if out.AuthorName == "" && cm.Author != nil {
		out.AuthorName = cm.Author.UserName
		out.AuthorEmail = cm.Author.Email
	}
	for _, p := range cm.Parents {
		if p != nil && p.SHA != "" {
			out.Parents = append(out.Parents, p.SHA)
		}
	}
	out.ChangedFiles = collectAffectedFiles(cm)
	return out
}

func collectAffectedFiles(cm *gitea.Commit) []string {
	if cm == nil || len(cm.Files) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(cm.Files))
	files := make([]string, 0, len(cm.Files))
	for _, f := range cm.Files {
		if f != nil && f.Filename != "" {
			if _, ok := seen[f.Filename]; !ok {
				seen[f.Filename] = struct{}{}
				files = append(files, f.Filename)
			}
		}
	}
	return files
}

func parseUnifiedDiffFiles(diff string) []string {
	seen := make(map[string]struct{})
	var files []string
	for _, line := range strings.Split(diff, "\n") {
		var candidate string
		switch {
		case strings.HasPrefix(line, "+++ b/"):
			candidate = strings.TrimSpace(strings.TrimPrefix(line, "+++ b/"))
		case strings.HasPrefix(line, "--- a/"):
			candidate = strings.TrimSpace(strings.TrimPrefix(line, "--- a/"))
		}
		if candidate != "" && candidate != "/dev/null" {
			if _, ok := seen[candidate]; !ok {
				seen[candidate] = struct{}{}
				files = append(files, candidate)
			}
		}
	}
	return files
}

func toPullRequestSummary(pr *gitea.PullRequest) PullRequestSummary {
	if pr == nil {
		return PullRequestSummary{}
	}
	state := string(pr.State)
	if pr.HasMerged {
		state = "merged"
	}
	out := PullRequestSummary{
		ID:        pr.ID,
		Number:    pr.Index,
		Title:     pr.Title,
		Body:      pr.Body,
		State:     state,
		Draft:     pr.Draft,
		Mergeable: pr.Mergeable,
		Merged:    pr.HasMerged,
		HTMLURL:   pr.HTMLURL,
		MergedAt:  pr.Merged,
	}
	if pr.MergedCommitID != nil {
		out.MergeCommitSHA = *pr.MergedCommitID
	}
	if pr.Head != nil {
		out.HeadBranch = pr.Head.Ref
		out.HeadSHA = pr.Head.Sha
	}
	if pr.Base != nil {
		out.BaseBranch = pr.Base.Ref
		out.BaseSHA = pr.Base.Sha
	}
	if pr.Poster != nil {
		out.Author = pr.Poster.UserName
	}
	for _, lbl := range pr.Labels {
		if lbl != nil && lbl.Name != "" {
			out.Labels = append(out.Labels, lbl.Name)
		}
	}
	if pr.Created != nil {
		out.CreatedAt = *pr.Created
	}
	if pr.Updated != nil {
		out.UpdatedAt = *pr.Updated
	}
	return out
}

func toCommitStatus(st *gitea.Status) CommitStatus {
	if st == nil {
		return CommitStatus{}
	}
	creator := ""
	if st.Creator != nil {
		creator = st.Creator.UserName
	}
	return CommitStatus{
		ID:          st.ID,
		Context:     st.Context,
		State:       string(st.State),
		Description: st.Description,
		TargetURL:   st.TargetURL,
		Creator:     creator,
		CreatedAt:   st.Created,
		UpdatedAt:   st.Updated,
	}
}

func commitMessage(cm *gitea.Commit) string {
	if cm != nil && cm.RepoCommit != nil {
		return cm.RepoCommit.Message
	}
	return ""
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func shortCommitSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

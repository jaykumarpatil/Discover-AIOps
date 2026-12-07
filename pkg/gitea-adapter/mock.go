package giteaadapter

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Compile-time interface assertions for MemoryMock.
var (
	_ RepoReader   = (*MemoryMock)(nil)
	_ RepoPROpener = (*MemoryMock)(nil)
)

type mockCommit struct {
	summary  CommitSummary
	diff     string
	snapshot map[string][]byte // full file tree at this commit for API-only revert/cherry-pick
}

type mockPR struct {
	summary  PullRequestSummary
	diff     string
	comments []string
	reviews  []mockReview
}

type mockReview struct {
	State ReviewState
	Body  string
}

type mockWebhook struct {
	ID     int64
	URL    string
	Secret string
	Events []string
}

type mockTag struct {
	Name      string
	TargetSHA string
	Message   string
}

type mockRepo struct {
	summary   RepoSummary
	branches  map[string]map[string][]byte // branch -> filePath -> bytes
	branchTip map[string]string            // branch -> latest commit SHA
	commits   []*mockCommit                // oldest -> newest
	bySHA     map[string]*mockCommit
	prs       map[int64]*mockPR
	nextPR    int64
	webhooks  map[int64]*mockWebhook
	nextHook  int64
	tags      map[string]mockTag
	statuses  map[string][]CommitStatus // ref/sha -> statuses
	nextID    int64
}

// MemoryMock is a thread-safe in-memory fake implementing both RepoReader and
// RepoPROpener so downstream services can run fast, deterministic unit tests
// without a live Gitea instance.
type MemoryMock struct {
	mu       sync.RWMutex
	baseURL  string
	repos    map[string]*mockRepo // key: "owner/repo"
	nextRepo int64
	seq      int64
}

// NewMemoryMock creates an empty in-memory Gitea adapter mock.
func NewMemoryMock() *MemoryMock {
	return &MemoryMock{
		baseURL:  "https://gitea.mock.local",
		repos:    make(map[string]*mockRepo),
		nextRepo: 1,
	}
}

func repoKey(owner, repo string) string {
	return owner + "/" + repo
}

func (m *MemoryMock) nextSHA(seed string) string {
	m.seq++
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d:%s", m.seq, seed)))
	return hex.EncodeToString(sum[:20])
}

func cloneFileTree(src map[string][]byte) map[string][]byte {
	dst := make(map[string][]byte, len(src))
	for k, v := range src {
		cp := make([]byte, len(v))
		copy(cp, v)
		dst[k] = cp
	}
	return dst
}

// SeedRepo adds a repository with optional initial files on its default branch for test setup.
func (m *MemoryMock) SeedRepo(owner, name, defaultBranch string, files map[string][]byte) *RepoSummary {
	m.mu.Lock()
	defer m.mu.Unlock()

	if owner == "" {
		owner = "admin"
	}
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	now := time.Now().UTC()
	id := m.nextRepo
	m.nextRepo++

	mr := &mockRepo{
		summary: RepoSummary{
			ID:            id,
			Owner:         owner,
			Name:          name,
			FullName:      repoKey(owner, name),
			DefaultBranch: defaultBranch,
			Empty:         len(files) == 0,
			CloneURL:      fmt.Sprintf("%s/%s/%s.git", m.baseURL, owner, name),
			HTMLURL:       fmt.Sprintf("%s/%s/%s", m.baseURL, owner, name),
			CreatedAt:     now,
			UpdatedAt:     now,
		},
		branches:  make(map[string]map[string][]byte),
		branchTip: make(map[string]string),
		bySHA:     make(map[string]*mockCommit),
		prs:       make(map[int64]*mockPR),
		nextPR:    1,
		webhooks:  make(map[int64]*mockWebhook),
		nextHook:  1,
		tags:      make(map[string]mockTag),
		statuses:  make(map[string][]CommitStatus),
		nextID:    1,
	}

	if len(files) > 0 {
		tree := cloneFileTree(files)
		mr.branches[defaultBranch] = tree
		changed := make([]string, 0, len(tree))
		for p := range tree {
			changed = append(changed, p)
		}
		sort.Strings(changed)
		sha := m.nextSHA(owner + "/" + name + ":init")
		cm := &mockCommit{
			summary: CommitSummary{
				SHA:          sha,
				Message:      "chore: initial commit",
				AuthorName:   owner,
				AuthorEmail:  owner + "@aiops.local",
				Timestamp:    now,
				ChangedFiles: changed,
			},
			diff:     buildSimpleDiff(changed, nil, tree),
			snapshot: cloneFileTree(tree),
		}
		mr.commits = append(mr.commits, cm)
		mr.bySHA[sha] = cm
		mr.branchTip[defaultBranch] = sha
	}

	m.repos[repoKey(owner, name)] = mr
	cp := mr.summary
	return &cp
}

func (m *MemoryMock) getRepoLocked(owner, repo string) (*mockRepo, error) {
	if err := requireOwnerRepo(owner, repo); err != nil {
		return nil, err
	}
	mr, ok := m.repos[repoKey(owner, repo)]
	if !ok {
		return nil, fmt.Errorf("%w: repository %s/%s", ErrNotFound, owner, repo)
	}
	return mr, nil
}

// --- RepoReader Implementation ---

func (m *MemoryMock) DiscoverRepos(ctx context.Context) ([]RepoSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	keys := make([]string, 0, len(m.repos))
	for k := range m.repos {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := make([]RepoSummary, 0, len(keys))
	for _, k := range keys {
		out = append(out, m.repos[k].summary)
	}
	return out, nil
}

func (m *MemoryMock) GetFileContents(ctx context.Context, owner, repo, ref, filePath string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		ref = mr.summary.DefaultBranch
	}

	var tree map[string][]byte
	if cm, ok := mr.bySHA[ref]; ok {
		tree = cm.snapshot
	} else if t, ok := mr.branches[ref]; ok {
		tree = t
	} else if tag, ok := mr.tags[ref]; ok {
		if cm, ok := mr.bySHA[tag.TargetSHA]; ok {
			tree = cm.snapshot
		}
	}
	if tree == nil {
		return nil, fmt.Errorf("%w: ref %q in %s/%s", ErrNotFound, ref, owner, repo)
	}
	data, ok := tree[filePath]
	if !ok {
		return nil, fmt.Errorf("%w: file %q at %q in %s/%s", ErrNotFound, filePath, ref, owner, repo)
	}
	out := make([]byte, len(data))
	copy(out, data)
	return out, nil
}

func (m *MemoryMock) ListCommits(ctx context.Context, owner, repo, branch string, limit int) ([]CommitSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = 20
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return nil, err
	}
	if branch != "" {
		if _, ok := mr.branches[branch]; !ok {
			if _, ok := mr.bySHA[branch]; !ok {
				return nil, fmt.Errorf("%w: branch %q in %s/%s", ErrNotFound, branch, owner, repo)
			}
		}
	}

	out := make([]CommitSummary, 0, min(limit, len(mr.commits)))
	for i := len(mr.commits) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, mr.commits[i].summary)
	}
	return out, nil
}

func (m *MemoryMock) GetCommitDiff(ctx context.Context, owner, repo, sha string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return "", err
	}
	cm, ok := mr.bySHA[sha]
	if !ok {
		return "", fmt.Errorf("%w: commit %q in %s/%s", ErrNotFound, sha, owner, repo)
	}
	return cm.diff, nil
}

func (m *MemoryMock) CompareCommits(ctx context.Context, owner, repo, baseSHA, headSHA string) (*CommitDiff, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return nil, err
	}
	baseIdx, headIdx := -1, -1
	for i, cm := range mr.commits {
		if cm.summary.SHA == baseSHA {
			baseIdx = i
		}
		if cm.summary.SHA == headSHA {
			headIdx = i
		}
	}
	if baseIdx < 0 || headIdx < 0 {
		return nil, fmt.Errorf("%w: commits %s..%s in %s/%s", ErrNotFound, baseSHA, headSHA, owner, repo)
	}
	if headIdx < baseIdx {
		return &CommitDiff{BaseSHA: baseSHA, HeadSHA: headSHA}, nil
	}

	fileSet := make(map[string]struct{})
	var commits []CommitSummary
	var rawDiffs []string
	for i := baseIdx + 1; i <= headIdx; i++ {
		commits = append(commits, mr.commits[i].summary)
		rawDiffs = append(rawDiffs, mr.commits[i].diff)
		for _, f := range mr.commits[i].summary.ChangedFiles {
			fileSet[f] = struct{}{}
		}
	}
	changedFiles := make([]string, 0, len(fileSet))
	for f := range fileSet {
		changedFiles = append(changedFiles, f)
	}
	sort.Strings(changedFiles)

	return &CommitDiff{
		BaseSHA:      baseSHA,
		HeadSHA:      headSHA,
		TotalCommits: len(commits),
		Commits:      commits,
		ChangedFiles: changedFiles,
		RawDiff:      strings.Join(rawDiffs, "\n"),
	}, nil
}

func (m *MemoryMock) ListPullRequests(ctx context.Context, owner, repo, state string) ([]PullRequestSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return nil, err
	}
	filter := strings.ToLower(strings.TrimSpace(state))
	if filter == "" {
		filter = "open"
	}

	nums := make([]int64, 0, len(mr.prs))
	for n := range mr.prs {
		nums = append(nums, n)
	}
	slices.Sort(nums)

	var out []PullRequestSummary
	for _, n := range nums {
		pr := mr.prs[n].summary
		switch filter {
		case "all":
			out = append(out, pr)
		case "open":
			if pr.State == "open" {
				out = append(out, pr)
			}
		case "closed":
			if pr.State == "closed" || pr.State == "merged" {
				out = append(out, pr)
			}
		default:
			if pr.State == filter {
				out = append(out, pr)
			}
		}
	}
	return out, nil
}

func (m *MemoryMock) GetPullRequestDiff(ctx context.Context, owner, repo string, prNumber int64) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return "", err
	}
	pr, ok := mr.prs[prNumber]
	if !ok {
		return "", fmt.Errorf("%w: PR #%d in %s/%s", ErrNotFound, prNumber, owner, repo)
	}
	return pr.diff, nil
}

func (m *MemoryMock) GetCommitChecks(ctx context.Context, owner, repo, ref string) ([]CommitStatus, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return nil, err
	}
	resolved := ref
	if tip, ok := mr.branchTip[ref]; ok {
		resolved = tip
	}
	list := append([]CommitStatus(nil), mr.statuses[ref]...)
	if resolved != ref {
		list = append(list, mr.statuses[resolved]...)
	}
	return list, nil
}

// --- RepoPROpener Implementation ---

func (m *MemoryMock) CreateBlankRepo(ctx context.Context, opts CreateBlankRepoOptions) (*RepoSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	opts, err := validateBlankRepoOptions(opts)
	if err != nil {
		return nil, err
	}
	owner := opts.Owner
	if owner == "" {
		owner = "admin"
	}

	var initialFiles map[string][]byte
	if opts.Mode == BlankRepoMinimal {
		readme := opts.ReadmeContent
		if readme == "" {
			readme = fmt.Sprintf("# %s\n\n%s\n", opts.Name, opts.Description)
		}
		initialFiles = map[string][]byte{
			"README.md": []byte(readme),
		}
	}

	_ = m.SeedRepo(owner, opts.Name, opts.DefaultBranch, initialFiles)
	m.mu.Lock()
	mr := m.repos[repoKey(owner, opts.Name)]
	mr.summary.Description = opts.Description
	mr.summary.Private = opts.Private
	cp := mr.summary
	m.mu.Unlock()
	return &cp, nil
}

func (m *MemoryMock) EnsureWebhook(ctx context.Context, owner, repo, targetURL, secret string, events []string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if strings.TrimSpace(targetURL) == "" {
		return 0, fmt.Errorf("%w: targetURL is required", ErrInvalidArgument)
	}
	if len(events) == 0 {
		events = []string{"push", "pull_request", "pull_request_sync", "create", "delete"}
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return 0, err
	}
	for _, h := range mr.webhooks {
		if h.URL == targetURL {
			h.Secret = secret
			h.Events = append([]string(nil), events...)
			return h.ID, nil
		}
	}
	id := mr.nextHook
	mr.nextHook++
	mr.webhooks[id] = &mockWebhook{
		ID:     id,
		URL:    targetURL,
		Secret: secret,
		Events: append([]string(nil), events...),
	}
	return id, nil
}

func (m *MemoryMock) DeleteWebhook(ctx context.Context, owner, repo string, hookID int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	if _, ok := mr.webhooks[hookID]; !ok {
		return fmt.Errorf("%w: webhook %d in %s/%s", ErrNotFound, hookID, owner, repo)
	}
	delete(mr.webhooks, hookID)
	return nil
}

func (m *MemoryMock) OpenFixPR(ctx context.Context, opts OpenFixPROptions) (*PullRequestSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := requireOwnerRepo(opts.Owner, opts.Repo); err != nil {
		return nil, err
	}
	if strings.TrimSpace(opts.HeadBranch) == "" || strings.TrimSpace(opts.Title) == "" || len(opts.Files) == 0 {
		return nil, fmt.Errorf("%w: HeadBranch, Title, and Files are required", ErrInvalidArgument)
	}
	if opts.BaseBranch == "" {
		opts.BaseBranch = "main"
	}
	commitMsg := opts.CommitMessage
	if commitMsg == "" {
		commitMsg = opts.Title
	}

	if err := m.EnsureBranch(ctx, opts.Owner, opts.Repo, opts.HeadBranch, opts.BaseBranch); err != nil {
		return nil, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(opts.Owner, opts.Repo)
	if err != nil {
		return nil, err
	}

	beforeTree := cloneFileTree(mr.branches[opts.HeadBranch])
	afterTree := cloneFileTree(beforeTree)
	changed := make([]string, 0, len(opts.Files))
	for _, f := range opts.Files {
		changed = append(changed, f.Path)
		if f.Delete {
			delete(afterTree, f.Path)
		} else {
			cp := make([]byte, len(f.Content))
			copy(cp, f.Content)
			afterTree[f.Path] = cp
		}
	}
	sort.Strings(changed)
	mr.branches[opts.HeadBranch] = afterTree

	parentSHA := mr.branchTip[opts.HeadBranch]
	var parents []string
	if parentSHA != "" {
		parents = []string{parentSHA}
	}
	sha := m.nextSHA(opts.Owner + "/" + opts.Repo + ":" + opts.HeadBranch + ":" + commitMsg)
	diff := buildSimpleDiff(changed, beforeTree, afterTree)
	now := time.Now().UTC()
	cm := &mockCommit{
		summary: CommitSummary{
			SHA:          sha,
			Message:      commitMsg,
			AuthorName:   opts.Owner,
			Timestamp:    now,
			Parents:      parents,
			ChangedFiles: changed,
		},
		diff:     diff,
		snapshot: cloneFileTree(afterTree),
	}
	mr.commits = append(mr.commits, cm)
	mr.bySHA[sha] = cm
	mr.branchTip[opts.HeadBranch] = sha

	prNum := mr.nextPR
	mr.nextPR++
	pr := &mockPR{
		summary: PullRequestSummary{
			ID:         prNum,
			Number:     prNum,
			Title:      opts.Title,
			Body:       opts.Body,
			State:      "open",
			Mergeable:  true,
			HeadBranch: opts.HeadBranch,
			HeadSHA:    sha,
			BaseBranch: opts.BaseBranch,
			BaseSHA:    mr.branchTip[opts.BaseBranch],
			Author:     opts.Owner,
			Labels:     append([]string(nil), opts.Labels...),
			HTMLURL:    fmt.Sprintf("%s/%s/%s/pulls/%d", m.baseURL, opts.Owner, opts.Repo, prNum),
			CreatedAt:  now,
			UpdatedAt:  now,
		},
		diff: diff,
	}
	mr.prs[prNum] = pr
	cp := pr.summary
	return &cp, nil
}

func (m *MemoryMock) MergePullRequest(ctx context.Context, owner, repo string, prNumber int64, style MergeStyle, title, message string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	validStyle, err := validateMergeStyle(style)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return "", err
	}
	pr, ok := mr.prs[prNumber]
	if !ok {
		return "", fmt.Errorf("%w: PR #%d in %s/%s", ErrNotFound, prNumber, owner, repo)
	}
	if pr.summary.State != "open" || !pr.summary.Mergeable {
		return "", fmt.Errorf("%w: PR #%d in %s/%s cannot be merged (state=%s)", ErrMergeConflict, prNumber, owner, repo, pr.summary.State)
	}

	baseTree := cloneFileTree(mr.branches[pr.summary.BaseBranch])
	headTree := cloneFileTree(mr.branches[pr.summary.HeadBranch])
	mr.branches[pr.summary.BaseBranch] = headTree

	changed := diffChangedPaths(baseTree, headTree)
	now := time.Now().UTC()
	mergeMsg := title
	if mergeMsg == "" {
		mergeMsg = fmt.Sprintf("Merge pull request #%d (%s): %s", prNumber, validStyle, pr.summary.Title)
	}
	if message != "" {
		mergeMsg += "\n\n" + message
	}
	var parents []string
	if baseTip := mr.branchTip[pr.summary.BaseBranch]; baseTip != "" {
		parents = append(parents, baseTip)
	}
	if validStyle == MergeStyleMerge && pr.summary.HeadSHA != "" {
		parents = append(parents, pr.summary.HeadSHA)
	}

	mergeSHA := m.nextSHA(fmt.Sprintf("merge:%s/%s#%d:%s", owner, repo, prNumber, validStyle))
	cm := &mockCommit{
		summary: CommitSummary{
			SHA:          mergeSHA,
			Message:      mergeMsg,
			AuthorName:   owner,
			Timestamp:    now,
			Parents:      parents,
			ChangedFiles: changed,
		},
		diff:     buildSimpleDiff(changed, baseTree, headTree),
		snapshot: cloneFileTree(headTree),
	}
	mr.commits = append(mr.commits, cm)
	mr.bySHA[mergeSHA] = cm
	mr.branchTip[pr.summary.BaseBranch] = mergeSHA

	pr.summary.State = "merged"
	pr.summary.Merged = true
	pr.summary.MergeCommitSHA = mergeSHA
	pr.summary.MergedAt = &now
	pr.summary.UpdatedAt = now
	return mergeSHA, nil
}

func (m *MemoryMock) ClosePullRequest(ctx context.Context, owner, repo string, prNumber int64, comment string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	pr, ok := mr.prs[prNumber]
	if !ok {
		return fmt.Errorf("%w: PR #%d in %s/%s", ErrNotFound, prNumber, owner, repo)
	}
	if strings.TrimSpace(comment) != "" {
		pr.comments = append(pr.comments, comment)
	}
	pr.summary.State = "closed"
	pr.summary.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryMock) ReviewPullRequest(ctx context.Context, owner, repo string, prNumber int64, state ReviewState, body string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateReviewState(state); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	pr, ok := mr.prs[prNumber]
	if !ok {
		return fmt.Errorf("%w: PR #%d in %s/%s", ErrNotFound, prNumber, owner, repo)
	}
	pr.reviews = append(pr.reviews, mockReview{State: state, Body: body})
	pr.summary.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *MemoryMock) OpenRevertPR(ctx context.Context, owner, repo, targetSHA, baseBranch, reason string) (*PullRequestSummary, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if baseBranch == "" {
		baseBranch = "main"
	}
	m.mu.RLock()
	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	cm, ok := mr.bySHA[targetSHA]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("%w: commit %q in %s/%s", ErrNotFound, targetSHA, owner, repo)
	}
	var parentTree map[string][]byte
	if len(cm.summary.Parents) > 0 {
		if parent, ok := mr.bySHA[cm.summary.Parents[0]]; ok {
			parentTree = cloneFileTree(parent.snapshot)
		}
	}
	changed := append([]string(nil), cm.summary.ChangedFiles...)
	subject := firstLine(cm.summary.Message)
	m.mu.RUnlock()

	changes := make([]FileChange, 0, len(changed))
	for _, fp := range changed {
		if prev, ok := parentTree[fp]; ok {
			changes = append(changes, FileChange{Path: fp, Content: prev})
		} else {
			changes = append(changes, FileChange{Path: fp, Delete: true})
		}
	}
	short := shortCommitSHA(targetSHA)
	title := fmt.Sprintf("Revert %q (%s)", subject, short)
	return m.OpenFixPR(ctx, OpenFixPROptions{
		Owner:         owner,
		Repo:          repo,
		BaseBranch:    baseBranch,
		HeadBranch:    "aiops/revert-" + short,
		Title:         title,
		Body:          fmt.Sprintf("Automated revert of `%s`.\n\nReason: %s", targetSHA, reason),
		CommitMessage: title,
		Files:         changes,
	})
}

func (m *MemoryMock) CherryPickToBranch(ctx context.Context, owner, repo, commitSHA, targetBranch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return "", err
	}
	cm, ok := mr.bySHA[commitSHA]
	if !ok {
		return "", fmt.Errorf("%w: commit %q in %s/%s", ErrNotFound, commitSHA, owner, repo)
	}
	targetTree, ok := mr.branches[targetBranch]
	if !ok {
		return "", fmt.Errorf("%w: target branch %q in %s/%s", ErrNotFound, targetBranch, owner, repo)
	}

	beforeTree := cloneFileTree(targetTree)
	afterTree := cloneFileTree(targetTree)
	for _, fp := range cm.summary.ChangedFiles {
		if data, exists := cm.snapshot[fp]; exists {
			cp := make([]byte, len(data))
			copy(cp, data)
			afterTree[fp] = cp
		} else {
			delete(afterTree, fp)
		}
	}
	mr.branches[targetBranch] = afterTree

	now := time.Now().UTC()
	msg := fmt.Sprintf("cherry-pick: %s (from %s)", firstLine(cm.summary.Message), shortCommitSHA(commitSHA))
	var parents []string
	if tip := mr.branchTip[targetBranch]; tip != "" {
		parents = []string{tip}
	}
	sha := m.nextSHA(fmt.Sprintf("cherry-pick:%s/%s:%s->%s", owner, repo, commitSHA, targetBranch))
	newCommit := &mockCommit{
		summary: CommitSummary{
			SHA:          sha,
			Message:      msg,
			AuthorName:   owner,
			Timestamp:    now,
			Parents:      parents,
			ChangedFiles: append([]string(nil), cm.summary.ChangedFiles...),
		},
		diff:     buildSimpleDiff(cm.summary.ChangedFiles, beforeTree, afterTree),
		snapshot: cloneFileTree(afterTree),
	}
	mr.commits = append(mr.commits, newCommit)
	mr.bySHA[sha] = newCommit
	mr.branchTip[targetBranch] = sha
	return sha, nil
}

func (m *MemoryMock) CreateTag(ctx context.Context, owner, repo, tagName, targetSHA, message string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(tagName) == "" || strings.TrimSpace(targetSHA) == "" {
		return fmt.Errorf("%w: tagName and targetSHA are required", ErrInvalidArgument)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	mr.tags[tagName] = mockTag{Name: tagName, TargetSHA: targetSHA, Message: message}
	return nil
}

func (m *MemoryMock) SetCommitStatus(ctx context.Context, owner, repo, sha string, status CommitStatusInput) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(sha) == "" || strings.TrimSpace(status.Context) == "" {
		return fmt.Errorf("%w: sha and status.Context are required", ErrInvalidArgument)
	}
	if err := validateStatusState(status.State); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	id := mr.nextID
	mr.nextID++
	mr.statuses[sha] = append(mr.statuses[sha], CommitStatus{
		ID:          id,
		Context:     status.Context,
		State:       strings.ToLower(strings.TrimSpace(status.State)),
		Description: status.Description,
		TargetURL:   status.TargetURL,
		Creator:     owner,
		CreatedAt:   now,
		UpdatedAt:   now,
	})
	return nil
}

func (m *MemoryMock) CreateOrUpdateFile(ctx context.Context, owner, repo, branch, filePath, message string, content []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(branch) == "" || strings.TrimSpace(filePath) == "" {
		return "", fmt.Errorf("%w: branch and filePath are required", ErrInvalidArgument)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return "", err
	}
	if _, ok := mr.branches[branch]; !ok {
		mr.branches[branch] = make(map[string][]byte)
	}
	beforeTree := cloneFileTree(mr.branches[branch])
	afterTree := cloneFileTree(beforeTree)
	cp := make([]byte, len(content))
	copy(cp, content)
	afterTree[filePath] = cp
	mr.branches[branch] = afterTree
	mr.summary.Empty = false

	now := time.Now().UTC()
	var parents []string
	if tip := mr.branchTip[branch]; tip != "" {
		parents = []string{tip}
	}
	sha := m.nextSHA(fmt.Sprintf("file:%s/%s@%s:%s", owner, repo, branch, filePath))
	cm := &mockCommit{
		summary: CommitSummary{
			SHA:          sha,
			Message:      message,
			AuthorName:   owner,
			Timestamp:    now,
			Parents:      parents,
			ChangedFiles: []string{filePath},
		},
		diff:     buildSimpleDiff([]string{filePath}, beforeTree, afterTree),
		snapshot: cloneFileTree(afterTree),
	}
	mr.commits = append(mr.commits, cm)
	mr.bySHA[sha] = cm
	mr.branchTip[branch] = sha
	return sha, nil
}

func (m *MemoryMock) EnsureBranch(ctx context.Context, owner, repo, newBranch, fromRef string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(newBranch) == "" {
		return fmt.Errorf("%w: newBranch is required", ErrInvalidArgument)
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	mr, err := m.getRepoLocked(owner, repo)
	if err != nil {
		return err
	}
	if _, exists := mr.branches[newBranch]; exists {
		return nil
	}
	if fromRef == "" {
		fromRef = mr.summary.DefaultBranch
	}
	if src, ok := mr.branches[fromRef]; ok {
		mr.branches[newBranch] = cloneFileTree(src)
		mr.branchTip[newBranch] = mr.branchTip[fromRef]
		return nil
	}
	if cm, ok := mr.bySHA[fromRef]; ok {
		mr.branches[newBranch] = cloneFileTree(cm.snapshot)
		mr.branchTip[newBranch] = cm.summary.SHA
		return nil
	}
	return fmt.Errorf("%w: source ref %q in %s/%s", ErrNotFound, fromRef, owner, repo)
}

func diffChangedPaths(before, after map[string][]byte) []string {
	seen := make(map[string]struct{})
	for k := range before {
		if !slices.Equal(before[k], after[k]) {
			seen[k] = struct{}{}
		}
	}
	for k := range after {
		if !slices.Equal(before[k], after[k]) {
			seen[k] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func buildSimpleDiff(paths []string, before, after map[string][]byte) string {
	var b strings.Builder
	for _, p := range paths {
		fmt.Fprintf(&b, "diff --git a/%s b/%s\n", p, p)
		oldVal, hasOld := before[p]
		newVal, hasNew := after[p]
		if !hasOld {
			fmt.Fprintf(&b, "--- /dev/null\n+++ b/%s\n", p)
		} else {
			fmt.Fprintf(&b, "--- a/%s\n", p)
			if !hasNew {
				b.WriteString("+++ /dev/null\n")
			} else {
				fmt.Fprintf(&b, "+++ b/%s\n", p)
			}
		}
		if hasOld {
			for _, line := range strings.Split(strings.TrimSuffix(string(oldVal), "\n"), "\n") {
				fmt.Fprintf(&b, "-%s\n", line)
			}
		}
		if hasNew {
			for _, line := range strings.Split(strings.TrimSuffix(string(newVal), "\n"), "\n") {
				fmt.Fprintf(&b, "+%s\n", line)
			}
		}
	}
	return b.String()
}

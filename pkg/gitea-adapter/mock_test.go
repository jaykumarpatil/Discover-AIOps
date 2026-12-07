package giteaadapter_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
)

func TestMemoryMock_FullWorkflowAndReadOnlyIsolation(t *testing.T) {
	ctx := context.Background()
	mock := giteaadapter.NewMemoryMock()

	// Create blank_minimal and blank_empty repos.
	minRepo, err := mock.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{
		Owner:       "admin",
		Name:        "svc-alpha",
		Description: "Alpha service",
		Mode:        giteaadapter.BlankRepoMinimal,
	})
	if err != nil || minRepo.Empty {
		t.Fatalf("CreateBlankRepo(blank_minimal): repo=%+v err=%v", minRepo, err)
	}
	readme, err := mock.GetFileContents(ctx, "admin", "svc-alpha", "main", "README.md")
	if err != nil || !strings.Contains(string(readme), "# svc-alpha") {
		t.Fatalf("expected starter README.md on main: got %q err=%v", string(readme), err)
	}

	emptyRepo, err := mock.CreateBlankRepo(ctx, giteaadapter.CreateBlankRepoOptions{
		Owner: "admin",
		Name:  "svc-empty",
		Mode:  giteaadapter.BlankRepoEmpty,
	})
	if err != nil || !emptyRepo.Empty {
		t.Fatalf("CreateBlankRepo(blank_empty): repo=%+v err=%v", emptyRepo, err)
	}

	repos, err := mock.DiscoverRepos(ctx)
	if err != nil || len(repos) != 2 {
		t.Fatalf("DiscoverRepos: len=%d err=%v", len(repos), err)
	}

	// Read-only wrapper MUST block type assertion to RepoPROpener.
	ro := giteaadapter.WrapReadOnly(mock)
	if _, ok := ro.(giteaadapter.RepoPROpener); ok {
		t.Fatalf("WrapReadOnly(mock) must NOT be assertable to RepoPROpener")
	}

	// Create file on main, ensure stage branch, open fix PR, review, set status, merge.
	sha1, err := mock.CreateOrUpdateFile(ctx, "admin", "svc-alpha", "main", "app.yaml", "chore: add app.yaml", []byte("replicas: 2\n"))
	if err != nil || sha1 == "" {
		t.Fatalf("CreateOrUpdateFile: sha=%q err=%v", sha1, err)
	}
	if err := mock.EnsureBranch(ctx, "admin", "svc-alpha", "stage", "main"); err != nil {
		t.Fatalf("EnsureBranch(stage): %v", err)
	}

	pr, err := mock.OpenFixPR(ctx, giteaadapter.OpenFixPROptions{
		Owner:      "admin",
		Repo:       "svc-alpha",
		BaseBranch: "main",
		HeadBranch: "aiops/fix-replicas",
		Title:      "fix: bump replicas to 4",
		Body:       "Right-sizing",
		Labels:     []string{"finops"},
		Files: []giteaadapter.FileChange{
			{Path: "app.yaml", Content: []byte("replicas: 4\n")},
			{Path: "migrations/001.sql", Content: []byte("CREATE TABLE t(id int);\n")},
		},
	})
	if err != nil || pr.Number != 1 {
		t.Fatalf("OpenFixPR: pr=%+v err=%v", pr, err)
	}
	if err := mock.SetCommitStatus(ctx, "admin", "svc-alpha", pr.HeadSHA, giteaadapter.CommitStatusInput{
		Context:     "aiops/sync-train",
		State:       "success",
		Description: "All consumers synced",
	}); err != nil {
		t.Fatalf("SetCommitStatus: %v", err)
	}
	checks, err := ro.GetCommitChecks(ctx, "admin", "svc-alpha", pr.HeadSHA)
	if err != nil || len(checks) != 1 || checks[0].Context != "aiops/sync-train" {
		t.Fatalf("GetCommitChecks: %+v err=%v", checks, err)
	}
	if err := mock.ReviewPullRequest(ctx, "admin", "svc-alpha", pr.Number, giteaadapter.ReviewStateApprove, "approved"); err != nil {
		t.Fatalf("ReviewPullRequest: %v", err)
	}

	mergeSHA, err := mock.MergePullRequest(ctx, "admin", "svc-alpha", pr.Number, giteaadapter.MergeStyleSquash, "Squash PR #1", "")
	if err != nil || mergeSHA == "" {
		t.Fatalf("MergePullRequest: sha=%q err=%v", mergeSHA, err)
	}
	// Merging an already-merged PR returns ErrMergeConflict.
	if _, err := mock.MergePullRequest(ctx, "admin", "svc-alpha", pr.Number, giteaadapter.MergeStyleSquash, "", ""); !errors.Is(err, giteaadapter.ErrMergeConflict) {
		t.Fatalf("expected ErrMergeConflict on double merge, got %v", err)
	}

	// CompareCommits detects migrations/001.sql between sha1 and mergeSHA.
	cmp, err := ro.CompareCommits(ctx, "admin", "svc-alpha", sha1, mergeSHA)
	if err != nil || len(cmp.ChangedFiles) < 2 {
		t.Fatalf("CompareCommits: cmp=%+v err=%v", cmp, err)
	}

	// Cherry-pick mergeSHA onto stage branch.
	cpSHA, err := mock.CherryPickToBranch(ctx, "admin", "svc-alpha", mergeSHA, "stage")
	if err != nil || cpSHA == "" {
		t.Fatalf("CherryPickToBranch: sha=%q err=%v", cpSHA, err)
	}
	stageData, err := ro.GetFileContents(ctx, "admin", "svc-alpha", "stage", "app.yaml")
	if err != nil || string(stageData) != "replicas: 4\n" {
		t.Fatalf("expected cherry-picked app.yaml on stage, got %q err=%v", string(stageData), err)
	}

	// OpenRevertPR restores app.yaml to replicas: 2 and deletes migrations/001.sql.
	revPR, err := mock.OpenRevertPR(ctx, "admin", "svc-alpha", mergeSHA, "main", "regression")
	if err != nil || !strings.Contains(revPR.Title, "Revert") {
		t.Fatalf("OpenRevertPR: pr=%+v err=%v", revPR, err)
	}
	revertedApp, err := ro.GetFileContents(ctx, "admin", "svc-alpha", revPR.HeadBranch, "app.yaml")
	if err != nil || string(revertedApp) != "replicas: 2\n" {
		t.Fatalf("expected reverted app.yaml='replicas: 2\\n', got %q err=%v", string(revertedApp), err)
	}
	if _, err := ro.GetFileContents(ctx, "admin", "svc-alpha", revPR.HeadBranch, "migrations/001.sql"); !errors.Is(err, giteaadapter.ErrNotFound) {
		t.Fatalf("expected migrations/001.sql to be deleted in revert branch, got %v", err)
	}

	// ClosePullRequest, CreateTag, EnsureWebhook, DeleteWebhook.
	if err := mock.ClosePullRequest(ctx, "admin", "svc-alpha", revPR.Number, "closing"); err != nil {
		t.Fatalf("ClosePullRequest: %v", err)
	}
	if err := mock.CreateTag(ctx, "admin", "svc-alpha", "v1.0.0", mergeSHA, "tag"); err != nil {
		t.Fatalf("CreateTag: %v", err)
	}
	hookID, err := mock.EnsureWebhook(ctx, "admin", "svc-alpha", "https://ui.demo.test/webhooks/gitea", "sec", nil)
	if err != nil || hookID <= 0 {
		t.Fatalf("EnsureWebhook: id=%d err=%v", hookID, err)
	}
	if err := mock.DeleteWebhook(ctx, "admin", "svc-alpha", hookID); err != nil {
		t.Fatalf("DeleteWebhook: %v", err)
	}

	// Concurrent safety check under -race.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = ro.DiscoverRepos(ctx)
			_, _ = ro.ListCommits(ctx, "admin", "svc-alpha", "main", 5)
			_, _ = ro.ListPullRequests(ctx, "admin", "svc-alpha", "all")
		}()
	}
	wg.Wait()
}

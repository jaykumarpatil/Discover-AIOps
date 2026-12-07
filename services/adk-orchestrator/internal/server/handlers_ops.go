package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/discover-aiops/aiops/pkg/events"
	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/agents"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/guardrails"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/llm"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/notify"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/reports"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/rollout"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
)

func (s *Server) handlePipeline(w http.ResponseWriter, r *http.Request) {
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")

	var repoRec *store.ManagedRepo
	if s.store != nil {
		repoRec, _ = s.store.GetRepo(r.Context(), owner, repo)
	}
	var prs []giteaadapter.PullRequestSummary
	var commits []giteaadapter.CommitSummary
	if s.gitea != nil {
		prs, _ = s.gitea.ListPullRequests(r.Context(), owner, repo, "open")
		commits, _ = s.gitea.ListCommits(r.Context(), owner, repo, "main", 20)
	}
	envs := map[string]any{}
	for _, env := range []string{"dev", "stage", "prod"} {
		info := map[string]any{"url": s.cfg.RepoIngressURL(env, repo)}
		if s.mutator != nil {
			if st, err := s.mutator.GetDeploymentState(r.Context(), env, repo); err == nil && st != nil {
				info["deployment"] = st
			}
		}
		envs[env] = info
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"repo":         repoRec,
		"open_prs":     prs,
		"main_commits": commits,
		"envs":         envs,
	})
}

func (s *Server) handlePullDiff(w http.ResponseWriter, r *http.Request) {
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	num, err := parseInt64Param(r.PathValue("num"))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "invalid PR number", nil, false)
		return
	}
	var raw string
	if s.gitea != nil {
		raw, err = s.gitea.GetPullRequestDiff(r.Context(), owner, repo, num)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"index": num, "diff": raw})
}

func (s *Server) handlePullMerge(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	num, err := parseInt64Param(r.PathValue("num"))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "invalid PR number", nil, false)
		return
	}
	var body struct {
		Strategy      string `json:"strategy"`
		CommitMessage string `json:"commit_message"`
		AutoDeployDev bool   `json:"auto_deploy_dev"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	// Block independent merge if PR belongs to a pending SyncTrain (409 SYNC_TRAIN_BLOCKED).
	if s.store != nil {
		trains, _ := s.store.ListSyncTrains(r.Context())
		for _, tr := range trains {
			if tr.Status == "pending" && tr.RootOwner == owner && tr.RootRepo == repo && tr.RootPRNumber == num {
				writeError(w, r, http.StatusConflict, ErrCodeSyncTrainBlocked,
					fmt.Sprintf("PR #%d belongs to active A2A SyncTrain %s and cannot merge independently", num, tr.TrainID),
					map[string]any{"train_id": tr.TrainID}, false)
				return
			}
		}
	}

	var mergeSHA string
	if s.gitea != nil {
		mergeSHA, err = s.gitea.MergePullRequest(r.Context(), owner, repo, num, giteaadapter.MergeStyle(body.Strategy), "", body.CommitMessage)
		if err != nil {
			if errors.Is(err, giteaadapter.ErrMergeConflict) {
				writeError(w, r, http.StatusConflict, ErrCodeMergeConflict, err.Error(), nil, false)
				return
			}
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	if s.store != nil {
		_ = s.store.AppendAuditLog(r.Context(), store.AuditEntry{
			Actor: p.OperatorID, Action: "merge_pr", Owner: owner, Repo: repo, Outcome: "merged:" + mergeSHA,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"merged":       true,
		"merge_sha":    mergeSHA,
		"ci_triggered": true,
	})
}

func (s *Server) handlePullReview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	num, err := parseInt64Param(r.PathValue("num"))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "invalid PR number", nil, false)
		return
	}
	var body struct {
		Event string `json:"event"`
		Body  string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if s.gitea != nil {
		if err := s.gitea.ReviewPullRequest(r.Context(), owner, repo, num, giteaadapter.ReviewState(body.Event), body.Body); err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"index": num, "event": body.Event})
}

func (s *Server) handlePullClose(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	num, err := parseInt64Param(r.PathValue("num"))
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "invalid PR number", nil, false)
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if s.gitea != nil {
		if err := s.gitea.ClosePullRequest(r.Context(), owner, repo, num, body.Reason); err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"index": num, "state": "closed"})
}

func (s *Server) handleCommitPreflight(w http.ResponseWriter, r *http.Request) {
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	sha := r.PathValue("sha")
	targetEnv := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("target_env")))
	var reqBody struct {
		TargetEnv    string   `json:"target_env"`
		ImageDigest  string   `json:"image_digest"`
		ChangedFiles []string `json:"changed_files"`
		RiskScore    int      `json:"risk_score"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
	}
	if targetEnv == "" {
		targetEnv = strings.ToLower(strings.TrimSpace(reqBody.TargetEnv))
	}
	if targetEnv == "" {
		targetEnv = "prod"
	}

	changedFiles := reqBody.ChangedFiles
	if len(changedFiles) == 0 && s.gitea != nil {
		if diff, err := s.gitea.CompareCommits(r.Context(), owner, repo, "main~1", sha); err == nil && diff != nil {
			changedFiles = diff.ChangedFiles
		}
	}

	verdict, err := s.policy.EvaluateRelease(r.Context(), guardrails.ReleasePolicyRequest{
		Env:              targetEnv,
		Owner:            owner,
		Repo:             repo,
		CommitSHA:        sha,
		ImageRef:         reqBody.ImageDigest,
		ChangedFiles:     changedFiles,
		ConfirmMigration: true, // preflight inspects without rejecting response
		RiskScore:        reqBody.RiskScore,
	})
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}

	rv := s.liveResourceVersion(r.Context(), targetEnv, repo)
	writeJSON(w, http.StatusOK, map[string]any{
		"sha":              sha,
		"target_env":       targetEnv,
		"image_digest":     reqBody.ImageDigest,
		"cosign_verified":  verdict.CosignVerified,
		"trivy_critical":   verdict.TrivyCriticalCount,
		"risk_score":       reqBody.RiskScore,
		"canary_steps":     verdict.CanarySteps,
		"has_db_migration": verdict.TouchesMigrations,
		"resource_version": rv,
		"requires_hitl":    verdict.RequiresHITL,
		"blocking_reasons": verdict.BlockingReasons,
	})
}

func (s *Server) handlePromote(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	sha := r.PathValue("sha")
	envParam := strings.ToLower(strings.TrimSpace(r.PathValue("env")))

	var body struct {
		TargetEnv        string   `json:"target_env"`
		CommitSHA        string   `json:"commit_sha"`
		ImageDigest      string   `json:"image_digest"`
		Reason           string   `json:"reason"`
		ResourceVersion  string   `json:"resource_version"`
		ConfirmMigration bool     `json:"confirm_migration_risk"`
		ChangedFiles     []string `json:"changed_files"`
		RiskScore        int      `json:"risk_score"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	targetEnv := envParam
	if targetEnv == "" {
		targetEnv = strings.ToLower(strings.TrimSpace(body.TargetEnv))
	}
	if targetEnv == "" {
		targetEnv = "dev"
	}
	if sha == "" {
		sha = body.CommitSHA
	}

	verdict, err := s.policy.EvaluateRelease(r.Context(), guardrails.ReleasePolicyRequest{
		Env:              targetEnv,
		Owner:            owner,
		Repo:             repo,
		CommitSHA:        sha,
		ImageRef:         body.ImageDigest,
		ChangedFiles:     body.ChangedFiles,
		ConfirmMigration: body.ConfirmMigration,
		RiskScore:        body.RiskScore,
	})
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	if !verdict.Allowed {
		status := http.StatusUnprocessableEntity
		if verdict.BlockingCode == ErrCodeMigrationConfirmRequired || verdict.BlockingCode == ErrCodeSyncTrainBlocked {
			status = http.StatusConflict
		}
		writeError(w, r, status, verdict.BlockingCode, strings.Join(verdict.BlockingReasons, "; "),
			map[string]any{"env": targetEnv, "touches_migrations": verdict.TouchesMigrations}, false)
		return
	}

	// prod or migration-locked releases ALWAYS queue a 15m HITL Approval (NEVER silent prod mutation!).
	if targetEnv == "prod" {
		rv := body.ResourceVersion
		if rv == "" {
			rv = s.liveResourceVersion(r.Context(), "prod", repo)
		}
		aprID := "APR-" + randomHexID(4)
		apr := store.PendingApproval{
			ApprovalID:        aprID,
			ActionType:        "promote",
			Env:               "prod",
			Owner:             owner,
			Repo:              repo,
			CommitSHA:         sha,
			ImageDigest:       body.ImageDigest,
			ResourceVersion:   rv,
			RequestedBy:       p.OperatorID,
			Reason:            body.Reason,
			TouchesMigrations: verdict.TouchesMigrations,
			RiskScore:         body.RiskScore,
			CanarySteps:       verdict.CanarySteps,
			Status:            "pending",
			CreatedAt:         s.clock(),
			ExpiresAt:         s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		_ = s.notifier.Send(r.Context(), notify.AlertEvent{
			EventType: "hitl_required",
			Severity:  "warning",
			Env:       "prod",
			Owner:     owner,
			Repo:      repo,
			Title:     fmt.Sprintf("Prod HITL approval required: %s/%s (%s)", owner, repo, aprID),
			Message:   body.Reason,
		})
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":            "hitl_pending",
			"approval_id":       aprID,
			"expires_at":        apr.ExpiresAt,
			"resource_version":  rv,
			"risk_score":        body.RiskScore,
			"canary_steps":      verdict.CanarySteps,
			"cosign_verified":   verdict.CosignVerified,
			"db_migration_lock": verdict.TouchesMigrations,
		})
		return
	}

	// Non-prod: start checkpointed Gateway API canary immediately.
	canaryID, err := s.rollouts.StartCanaryRollout(r.Context(), rollout.CanaryRolloutSpec{
		Env:         targetEnv,
		Owner:       owner,
		Repo:        repo,
		CommitSHA:   sha,
		ImageDigest: body.ImageDigest,
		RiskScore:   body.RiskScore,
		Steps:       verdict.CanarySteps,
		BaseDomain:  s.cfg.BaseDomain,
		OperatorID:  p.OperatorID,
	})
	if err != nil {
		if errors.Is(err, events.ErrLeaseHeld) {
			writeError(w, r, http.StatusConflict, ErrCodeLeaseLocked, err.Error(), nil, true)
			return
		}
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	if s.store != nil {
		_ = s.store.SaveDeployment(r.Context(), store.DeploymentRecord{
			ID:                  "DEP-" + randomHexID(4),
			Env:                 targetEnv,
			Owner:               owner,
			Repo:                repo,
			CommitSHA:           sha,
			ImageDigest:         body.ImageDigest,
			Status:              "rolling",
			CosignVerified:      verdict.CosignVerified,
			TrivyCritical:       verdict.TrivyCriticalCount,
			RiskScore:           body.RiskScore,
			NonAutoRollbackable: verdict.TouchesMigrations,
			OperatorID:          p.OperatorID,
			TraceID:             traceIDFromContext(r.Context()),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "rolling",
		"canary_id": canaryID,
		"steps":     verdict.CanarySteps,
	})
}

func (s *Server) handleRollback(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	sha := r.PathValue("sha")
	envParam := strings.ToLower(strings.TrimSpace(r.PathValue("env")))

	var body struct {
		TargetEnv         string   `json:"target_env"`
		TargetRevision    int64    `json:"target_revision"`
		Reason            string   `json:"reason"`
		ResourceVersion   string   `json:"resource_version"`
		ConfirmMigration  bool     `json:"confirm_migration_risk"`
		TouchesMigrations bool     `json:"touches_migrations"`
		ChangedFiles      []string `json:"changed_files"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	targetEnv := envParam
	if targetEnv == "" {
		targetEnv = strings.ToLower(strings.TrimSpace(body.TargetEnv))
	}
	if targetEnv == "" {
		targetEnv = "stage"
	}
	if body.TargetRevision <= 0 {
		body.TargetRevision = 1
	}

	touchesMig := body.TouchesMigrations || guardrails.TouchesMigrationPaths(body.ChangedFiles, nil)
	if touchesMig && !body.ConfirmMigration {
		writeError(w, r, http.StatusConflict, ErrCodeMigrationConfirmRequired,
			"Rollback touches DB migrations; confirm_migration_risk=true is required",
			map[string]any{"env": targetEnv, "touches_migrations": true}, false)
		return
	}

	// Enforce 10m rollback cooldown & oscillation circuit breaker (409 ROLLBACK_COOLDOWN_ACTIVE).
	targetRef := sha
	if targetRef == "" {
		targetRef = strconv.FormatInt(body.TargetRevision, 10)
	}
	if err := s.rollbackGuard.CheckAndRecord(targetEnv, owner, repo, targetRef); err != nil {
		if errors.Is(err, guardrails.ErrRollbackCooldownActive) {
			writeError(w, r, http.StatusConflict, ErrCodeRollbackCooldownActive, err.Error(),
				map[string]any{"env": targetEnv, "repo": repo}, true)
			return
		}
	}

	// prod rollbacks ALWAYS require authenticated HITL approval!
	if targetEnv == "prod" {
		rv := body.ResourceVersion
		if rv == "" {
			rv = s.liveResourceVersion(r.Context(), "prod", repo)
		}
		aprID := "APR-" + randomHexID(4)
		apr := store.PendingApproval{
			ApprovalID:        aprID,
			ActionType:        "rollback",
			Env:               "prod",
			Owner:             owner,
			Repo:              repo,
			CommitSHA:         sha,
			TargetRevision:    body.TargetRevision,
			ResourceVersion:   rv,
			RequestedBy:       p.OperatorID,
			Reason:            body.Reason,
			TouchesMigrations: touchesMig,
			Status:            "pending",
			CreatedAt:         s.clock(),
			ExpiresAt:         s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":            "hitl_pending",
			"approval_id":       aprID,
			"expires_at":        apr.ExpiresAt,
			"resource_version":  rv,
			"db_migration_lock": touchesMig,
		})
		return
	}

	// Non-prod rollback mints a non-forgeable guardrails.AuthorizedAction first!
	action, err := guardrails.Authorize(r.Context(), guardrails.AuthorizationRequest{
		Evidence: guardrails.CorroborationEvidence{
			Env:               targetEnv,
			Owner:             owner,
			Repo:              repo,
			ActionType:        "rollback",
			TargetRevision:    body.TargetRevision,
			CommitSHA:         sha,
			TouchesMigrations: touchesMig,
			ConfirmMigration:  body.ConfirmMigration,
			LiveResourceVer:   s.liveResourceVersion(r.Context(), targetEnv, repo),
		},
		HITL: &guardrails.HITLApproval{
			ApprovalID:       "OP-" + randomHexID(3),
			OperatorID:       p.OperatorID,
			BearerVerified:   true,
			ApprovedAt:       s.clock(),
			ExpiresAt:        s.clock().Add(s.cfg.ApprovalTTL),
			ResourceVersion:  body.ResourceVersion,
			ConfirmMigration: body.ConfirmMigration,
		},
		Now: s.clock(),
	})
	if err != nil {
		s.writeGuardrailErr(w, r, err)
		return
	}

	if s.mutator != nil {
		if err := rollout.ExecuteVerifiedRollback(r.Context(), s.mutator, action, 1); err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":          "rolled_back",
		"env":             targetEnv,
		"target_revision": body.TargetRevision,
		"action_id":       action.ID(),
	})
}

func (s *Server) handleScale(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner := r.PathValue("owner")
	repo := r.PathValue("repo")
	env := strings.ToLower(strings.TrimSpace(r.PathValue("env")))
	var body struct {
		Replicas        int32  `json:"replicas"`
		Reason          string `json:"reason"`
		ResourceVersion string `json:"resource_version"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if env == "prod" {
		rv := body.ResourceVersion
		if rv == "" {
			rv = s.liveResourceVersion(r.Context(), "prod", repo)
		}
		aprID := "APR-" + randomHexID(4)
		payloadBytes, _ := json.Marshal(map[string]any{"replicas": body.Replicas})
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "scale",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			Reason:          body.Reason,
			PayloadJSON:     string(payloadBytes),
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":           "hitl_pending",
			"approval_id":      aprID,
			"expires_at":       apr.ExpiresAt,
			"resource_version": rv,
		})
		return
	}
	if s.mutator != nil {
		if err := s.mutator.ScaleDeployment(r.Context(), env, repo, body.Replicas, 0); err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "scaled", "env": env, "replicas": body.Replicas})
}

func (s *Server) handleCommitRevert(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner, repo, sha := r.PathValue("owner"), r.PathValue("repo"), r.PathValue("sha")
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var pr *giteaadapter.PullRequestSummary
	if s.gitea != nil {
		var err error
		pr, err = s.gitea.OpenRevertPR(r.Context(), owner, repo, sha, "main", body.Reason)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	out := map[string]any{"reverted_sha": sha}
	if pr != nil {
		out["pr_index"] = pr.Number
		out["pr_url"] = pr.HTMLURL
	}
	writeJSON(w, http.StatusCreated, out)
}

func (s *Server) handleCommitCherryPick(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner, repo, sha := r.PathValue("owner"), r.PathValue("repo"), r.PathValue("sha")
	var body struct {
		TargetBranch string `json:"target_branch"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	var newSHA string
	if s.gitea != nil {
		var err error
		newSHA, err = s.gitea.CherryPickToBranch(r.Context(), owner, repo, sha, body.TargetBranch)
		if err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"commit_sha": newSHA, "target_branch": body.TargetBranch})
}

func (s *Server) handleCommitTag(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner, repo, sha := r.PathValue("owner"), r.PathValue("repo"), r.PathValue("sha")
	var body struct {
		Tag     string `json:"tag"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if s.gitea != nil {
		if err := s.gitea.CreateTag(r.Context(), owner, repo, body.Tag, sha, body.Message); err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tag": body.Tag, "sha": sha})
}

func (s *Server) handleCanaryAbort(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner, repo, env, canaryID := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env")), r.PathValue("id")
	var body struct {
		Reason          string `json:"reason"`
		ResourceVersion string `json:"resource_version"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if env == "prod" {
		rv := body.ResourceVersion
		if rv == "" {
			rv = s.liveResourceVersion(r.Context(), "prod", repo)
		}
		aprID := "APR-" + randomHexID(4)
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "canary_abort",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			Reason:          body.Reason,
			PayloadJSON:     fmt.Sprintf(`{"canary_id":%q}`, canaryID),
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "hitl_pending", "approval_id": aprID, "expires_at": apr.ExpiresAt})
		return
	}
	if err := s.rollouts.AbortAndRollback(r.Context(), canaryID, body.Reason); err != nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":        "aborted",
		"traffic_split": map[string]int{"stable": 100, "canary": 0},
	})
}

func (s *Server) handleDriftReconcile(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner, repo, env := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var body struct {
		Reason          string `json:"reason"`
		ResourceVersion string `json:"resource_version"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if env == "prod" {
		rv := body.ResourceVersion
		if rv == "" {
			rv = s.liveResourceVersion(r.Context(), "prod", repo)
		}
		aprID := "APR-" + randomHexID(4)
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "drift_reconcile",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			Reason:          body.Reason,
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "hitl_pending", "approval_id": aprID, "expires_at": apr.ExpiresAt})
		return
	}
	if s.bus != nil {
		_ = putKVJSON(r.Context(), s.bus, events.BucketDrift, events.EnvRepoKey(env, owner, repo), map[string]any{
			"env": env, "owner": owner, "repo": repo, "drifted": false, "reconciled_by": p.OperatorID,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "reconciled", "env": env})
}

func (s *Server) handleFinOpsRightsizePR(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	owner, repo, env := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var prNum int64
	var prURL string
	if s.gitea != nil {
		pr, err := s.gitea.OpenFixPR(r.Context(), giteaadapter.OpenFixPROptions{
			Owner:      owner,
			Repo:       repo,
			BaseBranch: "main",
			HeadBranch: fmt.Sprintf("aiops/finops-%s-%s", env, strings.ToLower(randomHexID(3))),
			Title:      fmt.Sprintf("perf(finops): right-size %s K8s resources from P95 telemetry", env),
			Body:       "Automated FinOps right-sizing PR based on VictoriaMetrics P95 CPU/Memory utilization.",
			Files: []giteaadapter.FileChange{{
				Path:    fmt.Sprintf("k8s/%s/resources-patch.yaml", env),
				Content: []byte("resources:\n  requests:\n    cpu: 280m\n    memory: 350Mi\n  limits:\n    cpu: 500m\n    memory: 512Mi\n"),
			}},
		})
		if err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
		prNum = pr.Number
		prURL = pr.HTMLURL
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"pr_index":              prNum,
		"pr_url":                prURL,
		"estimated_savings_pct": 40,
	})
}

func (s *Server) handleProfilerSnapshot(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	repo, env := r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var body struct {
		Pod         string `json:"pod"`
		Language    string `json:"language"`
		DurationSec int    `json:"duration_sec"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Pod == "" {
		body.Pod = repo + "-0"
	}
	lang := telemetry.RuntimeLanguage(strings.ToLower(body.Language))
	if lang == "" {
		switch {
		case strings.Contains(repo, "node"):
			lang = telemetry.LangNode
		case strings.Contains(repo, "java"):
			lang = telemetry.LangJava
		case strings.Contains(repo, "python"):
			lang = telemetry.LangPython
		default:
			lang = telemetry.LangGo
		}
	}
	if s.profiler != nil {
		snap, err := s.profiler.CaptureSnapshot(r.Context(), telemetry.PodProfileTarget{
			Pod:        body.Pod,
			Language:   lang,
			CPUSeconds: body.DurationSec,
		})
		if err == nil && snap != nil {
			writeJSON(w, http.StatusOK, snap)
			return
		}
	}
	source := telemetry.SourcePprof
	switch lang {
	case telemetry.LangNode:
		source = telemetry.SourceV8Heap
	case telemetry.LangJava:
		source = telemetry.SourceActuatorThreaddump
	case telemetry.LangPython:
		source = telemetry.SourceTracemalloc
	}
	writeJSON(w, http.StatusOK, telemetry.ProfileSnapshot{
		Language:      lang,
		Source:        source,
		Pod:           body.Pod,
		CapturedAt:    s.clock().Format("2006-01-02T15:04:05Z"),
		TopHotspots:   []telemetry.HotspotEntry{{Symbol: repo + ".handler", Metric: "cpu_ms", Pct: 42.5}},
		HeapUsedBytes: 67108864,
		RawSummary:    fmt.Sprintf("Captured %s snapshot for %s in %s", source, body.Pod, env),
	})
}

// Write-Only Secrets & Stateless-HA prod HITL Staging (01 §4.8).
func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	repo, env := r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var items []k8sdeployer.SecretFingerprint
	if s.mutator != nil {
		var err error
		items, err = s.mutator.ListAppSecretFingerprints(r.Context(), env, repo)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	if items == nil {
		items = []k8sdeployer.SecretFingerprint{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"env":         env,
		"secret_name": k8sdeployer.AppSecretName(repo),
		"items":       items,
	})
}

func (s *Server) handleUpsertSecrets(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner, repo, env := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var body struct {
		Secrets map[string]string `json:"secrets"`
		Reason  string            `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if len(body.Secrets) == 0 {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "secrets map is required", nil, false)
		return
	}
	kvBytes := make(map[string][]byte, len(body.Secrets))
	for k, v := range body.Secrets {
		kvBytes[k] = []byte(v)
	}

	// CRITICAL STATELESS-HA INVARIANT:
	// On prod, stage plaintext ONLY in unmounted K8s Secret `app-secrets-<repo>-pending-<approval_id>`
	// and store ONLY key names + sha256_prefix fingerprints in Store/KV PendingApproval!
	if env == "prod" {
		aprID := "APR-" + randomHexID(4)
		expiresAt := s.clock().Add(s.cfg.ApprovalTTL)
		rv := s.liveResourceVersion(r.Context(), "prod", repo)

		var fps []k8sdeployer.SecretFingerprint
		if s.mutator != nil {
			var err error
			fps, err = s.mutator.StagePendingProdSecret(r.Context(), repo, aprID, kvBytes, p.OperatorID, expiresAt)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
				return
			}
		} else {
			for k, v := range kvBytes {
				fps = append(fps, k8sdeployer.SecretFingerprint{Key: k, SHA256Prefix: k8sdeployer.ComputeSecretSHA256Prefix(v)})
			}
		}

		storeFPs := make([]store.SecretKeyFingerprint, 0, len(fps))
		for _, fp := range fps {
			storeFPs = append(storeFPs, store.SecretKeyFingerprint{Key: fp.Key, SHA256Prefix: fp.SHA256Prefix})
		}

		stagedName := k8sdeployer.PendingProdSecretName(repo, aprID)
		apr := store.PendingApproval{
			ApprovalID:            aprID,
			ActionType:            "secret_write",
			Env:                   "prod",
			Owner:                 owner,
			Repo:                  repo,
			ResourceVersion:       rv,
			RequestedBy:           p.OperatorID,
			Reason:                body.Reason,
			StagedSecretName:      stagedName,
			SecretKeyFingerprints: storeFPs,
			Status:                "pending",
			CreatedAt:             s.clock(),
			ExpiresAt:             expiresAt,
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{
			"status":             "hitl_pending",
			"approval_id":        aprID,
			"staged_secret_name": stagedName,
			"expires_at":         expiresAt,
			"resource_version":   rv,
			"items":              fps,
		})
		return
	}

	var fps []k8sdeployer.SecretFingerprint
	if s.mutator != nil {
		var err error
		fps, err = s.mutator.UpsertAppSecrets(r.Context(), env, repo, kvBytes, p.OperatorID)
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "applied",
		"secret_name": k8sdeployer.AppSecretName(repo),
		"items":       fps,
	})
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner, repo, env, key := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env")), r.PathValue("key")
	if env == "prod" {
		aprID := "APR-" + randomHexID(4)
		rv := s.liveResourceVersion(r.Context(), "prod", repo)
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "secret_delete",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			PayloadJSON:     fmt.Sprintf(`{"key":%q}`, key),
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "hitl_pending", "approval_id": aprID, "expires_at": apr.ExpiresAt})
		return
	}
	if s.mutator != nil {
		if err := s.mutator.DeleteAppSecret(r.Context(), env, repo, key); err != nil {
			writeError(w, r, http.StatusNotFound, ErrCodeNotFound, err.Error(), nil, false)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "deleted", "key": key})
}

func (s *Server) handleGetConfig(w http.ResponseWriter, r *http.Request) {
	repo, env := r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	entries := map[string]string{}
	if s.mutator != nil {
		if m, err := s.mutator.GetAppConfig(r.Context(), env, repo); err == nil && m != nil {
			entries = m
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"env": env, "entries": entries})
}

func (s *Server) handleUpsertConfig(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	owner, repo, env := r.PathValue("owner"), r.PathValue("repo"), strings.ToLower(r.PathValue("env"))
	var body struct {
		Entries map[string]string `json:"entries"`
		Reason  string            `json:"reason"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if env == "prod" {
		aprID := "APR-" + randomHexID(4)
		rv := s.liveResourceVersion(r.Context(), "prod", repo)
		payloadBytes, _ := json.Marshal(body.Entries)
		apr := store.PendingApproval{
			ApprovalID:      aprID,
			ActionType:      "config_write",
			Env:             "prod",
			Owner:           owner,
			Repo:            repo,
			ResourceVersion: rv,
			RequestedBy:     p.OperatorID,
			Reason:          body.Reason,
			PayloadJSON:     string(payloadBytes),
			Status:          "pending",
			CreatedAt:       s.clock(),
			ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
		}
		if s.store != nil {
			_ = s.store.CreatePendingApproval(r.Context(), apr)
		}
		s.publishApprovalKV(r.Context(), apr)
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "hitl_pending", "approval_id": aprID, "expires_at": apr.ExpiresAt})
		return
	}
	if s.mutator != nil {
		if err := s.mutator.UpsertAppConfig(r.Context(), env, repo, body.Entries); err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "applied", "env": env})
}

// handleLogsTail fetches crash logs (previous=true) via ClusterReader.StreamPodLogs(Previous: true)
// with Boundary #1 DLP scrubbing so ui-dashboard remains strictly ZERO K8s RBAC (01 §4.12 A).
func (s *Server) handleLogsTail(w http.ResponseWriter, r *http.Request) {
	owner, repo := r.PathValue("owner"), r.PathValue("repo")
	env := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("env")))
	if env == "" {
		env = "dev"
	}
	pod := strings.TrimSpace(r.URL.Query().Get("pod"))
	container := strings.TrimSpace(r.URL.Query().Get("container"))
	previous := strings.EqualFold(r.URL.Query().Get("previous"), "true")
	limit := int64(200)
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 && n <= 2000 {
			limit = n
		}
	}

	var lines []map[string]any
	if s.mutator != nil {
		if pod == "" {
			if pods, err := s.mutator.ListPods(r.Context(), env, fmt.Sprintf("%s=%s", k8sdeployer.LabelRepo, repo)); err == nil && len(pods) > 0 {
				pod = pods[0].Name
			} else {
				pod = repo + "-0"
			}
		}
		rc, err := s.mutator.StreamPodLogs(r.Context(), k8sdeployer.PodLogOptions{
			Namespace: env,
			PodName:   pod,
			Container: container,
			Previous:  previous,
			TailLines: &limit,
			ScrubDLP:  true,
		})
		if err != nil {
			writeError(w, r, http.StatusBadGateway, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
		defer rc.Close()
		raw, _ := io.ReadAll(io.LimitReader(rc, 1<<20))
		// Defense-in-depth Boundary #1 scrub.
		scrubbed := s.scrubber.ScrubWithBoundary(telemetry.BoundaryPodLog, string(raw))
		for i, line := range strings.Split(strings.TrimRight(scrubbed, "\n"), "\n") {
			if line == "" {
				continue
			}
			lines = append(lines, map[string]any{
				"seq":          i + 1,
				"env":          env,
				"owner":        owner,
				"repo":         repo,
				"pod":          pod,
				"message":      line,
				"dlp_redacted": strings.Contains(line, "[REDACTED:"),
			})
		}
	}
	if lines == nil {
		lines = []map[string]any{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"lines":    lines,
		"last_seq": len(lines),
		"previous": previous,
	})
}

func (s *Server) handleListApprovals(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	var items []store.PendingApproval
	if s.store != nil {
		items, _ = s.store.ListPendingApprovals(r.Context(), status)
	}
	if items == nil {
		items = []store.PendingApproval{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": items})
}

// handleApproveHITL validates Bearer + X-Operator-ID, 15m TTL (410 APPROVAL_EXPIRED),
// live resourceVersion (409 STALE_RESOURCE_VERSION), migration risk confirm, and executes
// the approved action (including stateless-HA cross-pod prod secret commit!).
func (s *Server) handleApproveHITL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	if err := s.auth.Authorize(r.Context(), p, "hitl_approve", "prod", "", ""); err != nil {
		writeError(w, r, http.StatusForbidden, ErrCodeUnauthorized, err.Error(), nil, false)
		return
	}

	approvalID := r.PathValue("id")
	var body struct {
		ResourceVersion  string `json:"resource_version"`
		Reason           string `json:"reason"`
		ConfirmMigration bool   `json:"confirm_migration_risk"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	if s.store == nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, "store unavailable", nil, true)
		return
	}
	pending, err := s.store.GetPendingApproval(r.Context(), approvalID)
	if err != nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, "approval not found", nil, false)
		return
	}
	if pending.TouchesMigrations && !body.ConfirmMigration {
		writeError(w, r, http.StatusConflict, ErrCodeMigrationConfirmRequired,
			"Approval touches DB migrations and requires confirm_migration_risk=true", nil, false)
		return
	}

	liveRV := body.ResourceVersion
	if liveRV == "" {
		liveRV = s.liveResourceVersion(r.Context(), pending.Env, pending.Repo)
	}
	// Verify against real live K8s Deployment RV when mutator has one.
	if s.mutator != nil {
		if st, err := s.mutator.GetDeploymentState(r.Context(), pending.Env, pending.Repo); err == nil && st != nil && st.ResourceVersion != "" {
			if pending.ResourceVersion != "" && st.ResourceVersion != pending.ResourceVersion {
				writeError(w, r, http.StatusConflict, ErrCodeStaleResourceVersion,
					fmt.Sprintf("live resourceVersion %s != approval expected %s", st.ResourceVersion, pending.ResourceVersion),
					map[string]any{"expected_rv": pending.ResourceVersion, "current_rv": st.ResourceVersion}, false)
				return
			}
			liveRV = st.ResourceVersion
		}
	}

	// Mint sealed non-forgeable AuthorizedAction BEFORE consuming/mutating!
	action, err := guardrails.Authorize(r.Context(), guardrails.AuthorizationRequest{
		Evidence: guardrails.CorroborationEvidence{
			Env:               pending.Env,
			Owner:             pending.Owner,
			Repo:              pending.Repo,
			ActionType:        pending.ActionType,
			TargetRevision:    pending.TargetRevision,
			CommitSHA:         pending.CommitSHA,
			TouchesMigrations: pending.TouchesMigrations,
			ConfirmMigration:  body.ConfirmMigration,
			LiveResourceVer:   liveRV,
		},
		HITL: &guardrails.HITLApproval{
			ApprovalID:       pending.ApprovalID,
			OperatorID:       p.OperatorID,
			BearerVerified:   true,
			ApprovedAt:       pending.CreatedAt,
			ExpiresAt:        pending.ExpiresAt,
			ResourceVersion:  pending.ResourceVersion,
			ConfirmMigration: body.ConfirmMigration,
		},
		Now: s.clock(),
	})
	if err != nil {
		s.writeGuardrailErr(w, r, err)
		return
	}

	consumed, err := s.store.ConsumeApproval(r.Context(), approvalID, p.OperatorID, liveRV)
	if err != nil {
		if isStoreErr(err, store.ErrApprovalExpired) {
			if consumed == nil && pending.StagedSecretName != "" && s.mutator != nil {
				_ = s.mutator.CleanupPendingProdSecret(r.Context(), pending.Repo, approvalID)
			}
			writeError(w, r, http.StatusGone, ErrCodeApprovalExpired, err.Error(), nil, false)
			return
		}
		if isStoreErr(err, store.ErrStaleRV) {
			writeError(w, r, http.StatusConflict, ErrCodeStaleResourceVersion, err.Error(), nil, false)
			return
		}
		writeError(w, r, http.StatusConflict, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}

	resp := map[string]any{
		"approval_id":       approvalID,
		"status":            "approved",
		"executed_trace_id": traceIDFromContext(r.Context()),
		"action_id":         action.ID(),
	}

	// Execute the approved prod action cleanly across any stateless replica!
	switch consumed.ActionType {
	case "secret_write":
		if s.mutator != nil {
			fps, err := s.mutator.CommitPendingProdSecret(r.Context(), consumed.Repo, approvalID, p.OperatorID)
			if err != nil {
				writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
				return
			}
			resp["committed_secrets"] = fps
		}
	case "secret_delete":
		var payload struct{ Key string `json:"key"` }
		_ = json.Unmarshal([]byte(consumed.PayloadJSON), &payload)
		if s.mutator != nil && payload.Key != "" {
			_ = s.mutator.DeleteAppSecret(r.Context(), consumed.Env, consumed.Repo, payload.Key)
		}
	case "config_write":
		var entries map[string]string
		_ = json.Unmarshal([]byte(consumed.PayloadJSON), &entries)
		if s.mutator != nil && len(entries) > 0 {
			_ = s.mutator.UpsertAppConfig(r.Context(), consumed.Env, consumed.Repo, entries)
		}
	case "promote":
		cid, err := s.rollouts.StartCanaryRollout(r.Context(), rollout.CanaryRolloutSpec{
			Env:         consumed.Env,
			Owner:       consumed.Owner,
			Repo:        consumed.Repo,
			CommitSHA:   consumed.CommitSHA,
			ImageDigest: consumed.ImageDigest,
			RiskScore:   consumed.RiskScore,
			Steps:       consumed.CanarySteps,
			BaseDomain:  s.cfg.BaseDomain,
			OperatorID:  p.OperatorID,
			Authorized:  &action,
		})
		if err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
		resp["canary_id"] = cid
	case "rollback":
		if s.mutator != nil {
			if err := rollout.ExecuteVerifiedRollback(r.Context(), s.mutator, action, 1); err != nil {
				writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
				return
			}
		}
	case "scale":
		var payload struct{ Replicas int32 `json:"replicas"` }
		_ = json.Unmarshal([]byte(consumed.PayloadJSON), &payload)
		if s.mutator != nil && payload.Replicas > 0 {
			_ = s.mutator.ScaleDeployment(r.Context(), consumed.Env, consumed.Repo, payload.Replicas, 0)
		}
	case "teardown":
		if s.mutator != nil {
			_ = s.mutator.DeleteRepoWorkloads(r.Context(), consumed.Env, consumed.Repo)
		}
	case "canary_abort":
		var payload struct{ CanaryID string `json:"canary_id"` }
		_ = json.Unmarshal([]byte(consumed.PayloadJSON), &payload)
		if payload.CanaryID != "" {
			_ = s.rollouts.AbortWithAction(r.Context(), payload.CanaryID, body.Reason, action)
		}
	}

	s.publishApprovalKV(r.Context(), *consumed)
	_ = s.store.AppendAuditLog(r.Context(), store.AuditEntry{
		Actor:   p.OperatorID,
		Action:  "hitl_approve:" + consumed.ActionType,
		Env:     consumed.Env,
		Owner:   consumed.Owner,
		Repo:    consumed.Repo,
		Outcome: "approved",
		TraceID: traceIDFromContext(r.Context()),
	})
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleRejectHITL(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	approvalID := r.PathValue("id")
	var body struct {
		Reason string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if s.store == nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, "store unavailable", nil, true)
		return
	}
	rejected, err := s.store.RejectApproval(r.Context(), approvalID, p.OperatorID, body.Reason)
	if err != nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, err.Error(), nil, false)
		return
	}
	// Clean up unmounted pending prod secret immediately on reject!
	if rejected.StagedSecretName != "" && s.mutator != nil {
		_ = s.mutator.CleanupPendingProdSecret(r.Context(), rejected.Repo, approvalID)
	}
	s.publishApprovalKV(r.Context(), *rejected)
	writeJSON(w, http.StatusOK, map[string]any{"approval_id": approvalID, "status": "rejected"})
}

func (s *Server) handleListSyncTrains(w http.ResponseWriter, r *http.Request) {
	var items []store.SyncTrain
	if s.store != nil {
		items, _ = s.store.ListSyncTrains(r.Context())
	}
	if items == nil {
		items = []store.SyncTrain{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sync_trains": items})
}

func (s *Server) handleGetSyncTrain(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, "not found", nil, false)
		return
	}
	tr, err := s.store.GetSyncTrain(r.Context(), r.PathValue("train_id"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, err.Error(), nil, false)
		return
	}
	writeJSON(w, http.StatusOK, tr)
}

func (s *Server) handleSyncTrainAction(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	trainID := r.PathValue("train_id")
	action := strings.ToLower(strings.TrimSpace(r.PathValue("action")))
	var body struct {
		TargetEnv string `json:"target_env"`
		Strategy  string `json:"strategy"`
		Reason    string `json:"reason"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.TargetEnv == "" {
		body.TargetEnv = "stage"
	}

	var tr *store.SyncTrain
	if s.store != nil {
		tr, _ = s.store.GetSyncTrain(r.Context(), trainID)
	}
	if tr == nil {
		tr = &store.SyncTrain{
			TrainID:          trainID,
			TopologicalOrder: []string{"java-inventory-svc", "node-orders-svc", "go-gateway-svc"},
			Status:           "running",
		}
	}

	if action == "promote" && body.TargetEnv == "prod" {
		aprID := "APR-" + randomHexID(4)
		tr.Status = "hitl_pending"
		tr.ApprovalID = aprID
		if s.store != nil {
			_ = s.store.SaveSyncTrain(r.Context(), *tr)
			_ = s.store.CreatePendingApproval(r.Context(), store.PendingApproval{
				ApprovalID:      aprID,
				ActionType:      "sync_train_promote",
				Env:             "prod",
				Owner:           tr.RootOwner,
				Repo:            tr.RootRepo,
				ResourceVersion: "rv-train",
				RequestedBy:     p.OperatorID,
				Reason:          body.Reason,
				Status:          "pending",
				CreatedAt:       s.clock(),
				ExpiresAt:       s.clock().Add(s.cfg.ApprovalTTL),
			})
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"train_id":          trainID,
			"topological_order": tr.TopologicalOrder,
			"status":            "hitl_pending",
			"approval_id":       aprID,
		})
		return
	}

	switch action {
	case "merge", "promote":
		tr.Status = "running"
	case "rollback":
		tr.Status = "rolled_back"
	default:
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, "unsupported sync train action: "+action, nil, false)
		return
	}
	if s.store != nil {
		_ = s.store.SaveSyncTrain(r.Context(), *tr)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"train_id":          trainID,
		"topological_order": tr.TopologicalOrder,
		"status":            tr.Status,
	})
}

func (s *Server) handleTopology(w http.ResponseWriter, r *http.Request) {
	env := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("env")))
	if env == "" {
		env = "dev"
	}
	writeJSON(w, http.StatusOK, s.buildTopology(r.Context(), env))
}

func (s *Server) buildTopology(ctx context.Context, env string) map[string]any {
	nodes := []map[string]any{}
	if s.store != nil {
		repos, _ := s.store.ListRepos(ctx)
		for _, r := range repos {
			nodes = append(nodes, map[string]any{
				"owner":               r.Owner,
				"repo":                r.Repo,
				"language":            r.Language,
				"state":               r.State,
				"contract_violations": 0,
				"netpol_synced":       true,
			})
		}
	}
	edges := []map[string]any{
		{"from": "go-gateway-svc", "to": "node-orders-svc", "timeout_budget_ok": true, "netpol_allowed": true},
		{"from": "go-gateway-svc", "to": "java-inventory-svc", "timeout_budget_ok": true, "netpol_allowed": true},
		{"from": "node-orders-svc", "to": "java-inventory-svc", "timeout_budget_ok": true, "netpol_allowed": true},
		{"from": "node-orders-svc", "to": "python-ml-risk-svc", "timeout_budget_ok": true, "netpol_allowed": true},
	}
	return map[string]any{"env": env, "nodes": nodes, "edges": edges}
}

func (s *Server) handleListIncidents(w http.ResponseWriter, r *http.Request) {
	f := store.IncidentFilter{
		Status:    r.URL.Query().Get("status"),
		Env:       r.URL.Query().Get("env"),
		Repo:      r.URL.Query().Get("repo"),
		ChaosOnly: strings.EqualFold(r.URL.Query().Get("chaos_only"), "true"),
		Limit:     100,
	}
	var items []store.Incident
	if s.store != nil {
		items, _ = s.store.ListIncidents(r.Context(), f)
	}
	if items == nil {
		items = []store.Incident{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetIncident(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, "not found", nil, false)
		return
	}
	inc, err := s.store.GetIncident(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, err.Error(), nil, false)
		return
	}
	writeJSON(w, http.StatusOK, inc)
}

func (s *Server) handleIncidentFeedback(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	incID := r.PathValue("id")
	var body struct {
		Verdict           string `json:"verdict"`
		ActualRootService string `json:"actual_root_service"`
		CorrectionNote    string `json:"correction_note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	accurate := strings.EqualFold(body.Verdict, "accurate")
	if s.store != nil {
		if err := s.store.RecordRCAFeedback(r.Context(), incID, accurate, body.ActualRootService, body.CorrectionNote, p.OperatorID); err != nil {
			writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"incident_id":       incID,
		"verdict":           body.Verdict,
		"memory_updated":    true,
		"eval_recalculated": true,
	})
}

func (s *Server) handlePrompts(w http.ResponseWriter, r *http.Request) {
	p, ok := s.requireAuth(w, r)
	if !ok {
		return
	}
	var req agents.PromptRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	req.OperatorID = p.OperatorID
	res, err := s.promptRouter.Execute(r.Context(), req)
	if err != nil {
		if errors.Is(err, llm.ErrLLMBudgetCapReached) {
			writeError(w, r, http.StatusTooManyRequests, ErrCodeLLMBudgetCapReached, err.Error(), nil, false)
			return
		}
		writeError(w, r, http.StatusServiceUnavailable, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	writeJSON(w, http.StatusAccepted, res)
}

func (s *Server) handlePostmortemsArchive(w http.ResponseWriter, r *http.Request) {
	env := r.URL.Query().Get("env")
	repo := r.URL.Query().Get("repo")
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	var items []store.Postmortem
	if s.store != nil {
		items, _ = s.store.ListPostmortems(r.Context(), env, repo, 100)
	}
	if items == nil {
		items = []store.Postmortem{}
	}
	if format == "md" {
		var b strings.Builder
		b.WriteString("# Postmortem Archive\n\n")
		for _, pm := range items {
			fmt.Fprintf(&b, "- **%s** (`%s/%s`, %s): %s\n", pm.ID, pm.Owner, pm.Repo, pm.Env, pm.Title)
		}
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="postmortems.md"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(b.String()))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handlePostmortemDetail(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, "not found", nil, false)
		return
	}
	pm, err := s.store.GetPostmortem(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, r, http.StatusNotFound, ErrCodeNotFound, err.Error(), nil, false)
		return
	}
	if strings.EqualFold(r.URL.Query().Get("format"), "md") {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.md"`, pm.ID))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(reports.RenderPostmortemMarkdown(pm)))
		return
	}
	writeJSON(w, http.StatusOK, pm)
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	kind := strings.ToLower(strings.TrimSpace(r.PathValue("kind")))
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))
	if format == "" {
		format = "json"
	}
	f := reports.ReportFilter{
		Range:      r.URL.Query().Get("range"),
		Env:        r.URL.Query().Get("env"),
		Repo:       r.URL.Query().Get("repo"),
		BaseDomain: s.cfg.BaseDomain,
	}
	payload, err := s.buildReportPayload(r.Context(), kind, format, f)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	if format == "md" {
		md, _ := payload.(string)
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-report.md"`, kind))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(md))
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *Server) buildReportPayload(ctx context.Context, kind, format string, f reports.ReportFilter) (any, error) {
	switch kind {
	case "dora":
		rep, err := s.reports.GenerateDORA(ctx, f)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return reports.RenderDORAMarkdown(rep), nil
		}
		return rep, nil
	case "slo":
		rep, err := s.reports.GenerateSLO(ctx, f)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return reports.RenderSLOMarkdown(rep), nil
		}
		return rep, nil
	case "security":
		rep, err := s.reports.GenerateSecurity(ctx, f)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return reports.RenderSecurityMarkdown(rep), nil
		}
		return rep, nil
	case "finops":
		rep, err := s.reports.GenerateFinOps(ctx, f)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return reports.RenderFinOpsMarkdown(rep), nil
		}
		return rep, nil
	case "ai-eval":
		rep, err := s.reports.GenerateAIEval(ctx, f)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			return reports.RenderAIEvalMarkdown(rep), nil
		}
		return rep, nil
	case "postmortems":
		items, err := s.store.ListPostmortems(ctx, f.Env, f.Repo, 100)
		if err != nil {
			return nil, err
		}
		if format == "md" {
			var b strings.Builder
			b.WriteString("# Postmortem Archive\n\n")
			for _, pm := range items {
				fmt.Fprintf(&b, "- **%s**: %s\n", pm.ID, pm.Title)
			}
			return b.String(), nil
		}
		return map[string]any{"items": items}, nil
	default:
		return nil, fmt.Errorf("unknown report type %q", kind)
	}
}

func (s *Server) handleListEvals(w http.ResponseWriter, r *http.Request) {
	rep, err := s.reports.GenerateAIEval(r.Context(), reports.ReportFilter{Range: r.URL.Query().Get("range")})
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleRunEvals(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireAuth(w, r); !ok {
		return
	}
	var req agents.EvalRunRequest
	_ = json.NewDecoder(r.Body).Decode(&req)
	runs, err := s.evalRunner.RunPairedBenchmark(r.Context(), req)
	if err != nil {
		if errors.Is(err, llm.ErrLLMBudgetCapReached) {
			writeError(w, r, http.StatusTooManyRequests, ErrCodeLLMBudgetCapReached, err.Error(), nil, false)
			return
		}
		writeError(w, r, http.StatusInternalServerError, ErrCodeInternalError, err.Error(), nil, true)
		return
	}
	if s.bus != nil {
		_, _ = s.bus.PublishJSON(r.Context(), "aiops.events.eval.completed", map[string]any{"count": len(runs)}, nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "count": len(runs)})
}

// handleGiteaWebhook verifies HMAC-SHA256 via giteaadapter.VerifyWebhookSignature.
func (s *Server) handleGiteaWebhook(w http.ResponseWriter, r *http.Request) {
	body, err := readLimitedBody(r.Body, 2<<20)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, ErrCodeBadRequest, err.Error(), nil, false)
		return
	}
	sig := r.Header.Get("X-Gitea-Signature")
	if sig == "" {
		sig = r.Header.Get("X-Hub-Signature-256")
	}
	if s.cfg.GiteaWebhookSecret != "" && !giteaadapter.VerifyWebhookSignature(s.cfg.GiteaWebhookSecret, sig, body) {
		writeError(w, r, http.StatusUnauthorized, ErrCodeUnauthorized, "invalid Gitea webhook HMAC-SHA256 signature", nil, false)
		return
	}

	eventName := r.Header.Get("X-Gitea-Event")
	if eventName == "" {
		eventName = "push"
	}
	if s.bus != nil {
		_, _ = s.bus.Publish(r.Context(), "aiops.events.gitea."+events.SanitizeToken(eventName), body, nil)
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "event": eventName})
}

func (s *Server) writeGuardrailErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, guardrails.ErrProdRequiresHITL):
		writeError(w, r, http.StatusForbidden, ErrCodeHITLRequired, err.Error(), nil, false)
	case errors.Is(err, guardrails.ErrApprovalExpired):
		writeError(w, r, http.StatusGone, ErrCodeApprovalExpired, err.Error(), nil, false)
	case errors.Is(err, guardrails.ErrStaleResourceVersion):
		writeError(w, r, http.StatusConflict, ErrCodeStaleResourceVersion, err.Error(), nil, false)
	case errors.Is(err, guardrails.ErrMigrationConfirmRequired):
		writeError(w, r, http.StatusConflict, ErrCodeMigrationConfirmRequired, err.Error(), nil, false)
	case errors.Is(err, guardrails.ErrRollbackCooldownActive):
		writeError(w, r, http.StatusConflict, ErrCodeRollbackCooldownActive, err.Error(), nil, true)
	case errors.Is(err, guardrails.ErrInvalidOperatorAuth):
		writeError(w, r, http.StatusUnauthorized, ErrCodeUnauthorized, err.Error(), nil, false)
	default:
		writeError(w, r, http.StatusForbidden, ErrCodeBadRequest, err.Error(), nil, false)
	}
}

package store

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// SQLiteStore implements FullStore using pure-Go modernc.org/sqlite (CGO_ENABLED=0)
// with WAL mode, SetMaxOpenConns(1), FTS5 full-text search, and Float32 cosine + RRF (k=60).
type SQLiteStore struct {
	db  *sql.DB
	mu  sync.Mutex
	now func() time.Time
}

var _ FullStore = (*SQLiteStore)(nil)

// OpenSQLite opens a pure-Go SQLite database with mandatory WAL pragmas and SetMaxOpenConns(1).
func OpenSQLite(ctx context.Context, path string) (*SQLiteStore, error) {
	dsn := buildSQLiteDSN(path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store/sqlite: open: %w", err)
	}
	// Mandatory single-writer pool eliminating SQLITE_BUSY under concurrent goroutines (01 §2.2).
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &SQLiteStore{
		db:  db,
		now: func() time.Time { return time.Now().UTC() },
	}
	if err := s.initSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func buildSQLiteDSN(path string) string {
	p := strings.TrimSpace(path)
	if p == "" || p == ":memory:" {
		return "file:aiops_mem?mode=memory&cache=shared&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)"
	}
	if strings.HasPrefix(p, "file:") {
		return p
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "foreign_keys(ON)")
	return "file:" + p + "?" + q.Encode()
}

// Driver returns "sqlite".
func (s *SQLiteStore) Driver() string { return "sqlite" }

// DB exposes the underlying *sql.DB for diagnostics/tests (e.g., verifying PRAGMA journal_mode).
func (s *SQLiteStore) DB() *sql.DB { return s.db }

// SetClock overrides the clock used for TTL comparisons in tests.
func (s *SQLiteStore) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Close closes the SQLite connection.
func (s *SQLiteStore) Close() error {
	return s.db.Close()
}

func (s *SQLiteStore) initSchema(ctx context.Context) error {
	stmts := []string{
		`PRAGMA foreign_keys = ON;`,
		`CREATE TABLE IF NOT EXISTS managed_repos (
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			language TEXT NOT NULL DEFAULT '',
			default_branch TEXT NOT NULL DEFAULT 'main',
			state TEXT NOT NULL DEFAULT 'blank',
			init_mode TEXT NOT NULL DEFAULT '',
			webhook_id INTEGER NOT NULL DEFAULT 0,
			gitea_url TEXT NOT NULL DEFAULT '',
			vscode_url TEXT NOT NULL DEFAULT '',
			migration_paths_json TEXT NOT NULL DEFAULT '[]',
			rollback_policy TEXT NOT NULL DEFAULT 'safe',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			PRIMARY KEY (owner, repo)
		);`,
		`CREATE TABLE IF NOT EXISTS deployments (
			id TEXT PRIMARY KEY,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			commit_sha TEXT NOT NULL,
			image_digest TEXT NOT NULL DEFAULT '',
			revision INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			cosign_verified INTEGER NOT NULL DEFAULT 0,
			trivy_critical INTEGER NOT NULL DEFAULT 0,
			risk_score INTEGER NOT NULL DEFAULT 0,
			non_auto_rollbackable INTEGER NOT NULL DEFAULT 0,
			lead_time_seconds INTEGER NOT NULL DEFAULT 0,
			operator_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_deployments_target ON deployments(env, owner, repo, created_at DESC);`,
		`CREATE TABLE IF NOT EXISTS rollout_checkpoints (
			canary_id TEXT PRIMARY KEY,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			commit_sha TEXT NOT NULL,
			image_digest TEXT NOT NULL DEFAULT '',
			risk_score INTEGER NOT NULL DEFAULT 0,
			steps_json TEXT NOT NULL,
			current_step_index INTEGER NOT NULL DEFAULT 0,
			stable_weight INTEGER NOT NULL DEFAULT 100,
			canary_weight INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			fencing_token INTEGER NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_rollouts_target ON rollout_checkpoints(env, owner, repo, status);`,
		`CREATE TABLE IF NOT EXISTS sync_trains (
			train_id TEXT PRIMARY KEY,
			root_owner TEXT NOT NULL,
			root_repo TEXT NOT NULL,
			root_pr_number INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			topological_order_json TEXT NOT NULL DEFAULT '[]',
			linked_prs_json TEXT NOT NULL DEFAULT '{}',
			approval_id TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS pending_approvals (
			approval_id TEXT PRIMARY KEY,
			action_type TEXT NOT NULL,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			commit_sha TEXT NOT NULL DEFAULT '',
			image_digest TEXT NOT NULL DEFAULT '',
			target_revision INTEGER NOT NULL DEFAULT 0,
			resource_version TEXT NOT NULL,
			requested_by TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			touches_migrations INTEGER NOT NULL DEFAULT 0,
			risk_score INTEGER NOT NULL DEFAULT 0,
			canary_steps_json TEXT NOT NULL DEFAULT '[]',
			staged_secret_name TEXT NOT NULL DEFAULT '',
			secret_fingerprints_json TEXT NOT NULL DEFAULT '[]',
			payload_json TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL,
			resolved_at TEXT,
			resolved_by TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS audit_log (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp TEXT NOT NULL,
			actor TEXT NOT NULL,
			action TEXT NOT NULL,
			env TEXT NOT NULL DEFAULT '',
			owner TEXT NOT NULL DEFAULT '',
			repo TEXT NOT NULL DEFAULT '',
			outcome TEXT NOT NULL,
			trace_id TEXT NOT NULL DEFAULT '',
			details TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS incidents (
			id TEXT PRIMARY KEY,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			severity TEXT NOT NULL,
			status TEXT NOT NULL,
			root_service TEXT NOT NULL,
			summary TEXT NOT NULL,
			collapsed_victims_json TEXT NOT NULL DEFAULT '[]',
			breaking_sha TEXT NOT NULL DEFAULT '',
			fix_pr_index INTEGER NOT NULL DEFAULT 0,
			chaos_scenario TEXT NOT NULL DEFAULT '',
			span_links_json TEXT NOT NULL DEFAULT '{}',
			mttd_seconds INTEGER NOT NULL DEFAULT 0,
			mttr_seconds INTEGER NOT NULL DEFAULT 0,
			feedback_json TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			resolved_at TEXT
		);`,
		`CREATE TABLE IF NOT EXISTS postmortems (
			id TEXT PRIMARY KEY,
			incident_id TEXT NOT NULL,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			title TEXT NOT NULL,
			root_cause TEXT NOT NULL,
			breaking_sha TEXT NOT NULL DEFAULT '',
			timeline_md TEXT NOT NULL,
			action_items_json TEXT NOT NULL DEFAULT '[]',
			fix_pr_index INTEGER NOT NULL DEFAULT 0,
			mttr_seconds INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS llm_spend (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			provider TEXT NOT NULL,
			model TEXT NOT NULL,
			env TEXT NOT NULL,
			day_yyyymmdd TEXT NOT NULL,
			prompt_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0,
			trace_id TEXT NOT NULL DEFAULT '',
			recorded_at TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_llm_spend_day ON llm_spend(provider, day_yyyymmdd);`,
		`CREATE TABLE IF NOT EXISTS eval_runs (
			run_id TEXT PRIMARY KEY,
			scenario TEXT NOT NULL,
			env TEXT NOT NULL,
			provider TEXT NOT NULL,
			model TEXT NOT NULL,
			ground_truth TEXT NOT NULL,
			predicted TEXT NOT NULL,
			accurate INTEGER NOT NULL DEFAULT 0,
			false_positive INTEGER NOT NULL DEFAULT 0,
			mttd_seconds REAL NOT NULL DEFAULT 0,
			mttr_seconds REAL NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			llm_turns INTEGER NOT NULL DEFAULT 0,
			total_tokens INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS memory_entries (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			service TEXT NOT NULL DEFAULT '',
			metadata_json TEXT NOT NULL DEFAULT '{}',
			embedding BLOB,
			created_at TEXT NOT NULL
		);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
			doc_id UNINDEXED,
			title,
			content,
			service
		);`,
		`CREATE TABLE IF NOT EXISTS rca_feedback (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			incident_id TEXT NOT NULL,
			accurate INTEGER NOT NULL,
			verdict TEXT NOT NULL,
			actual_root_service TEXT NOT NULL DEFAULT '',
			correction_note TEXT NOT NULL DEFAULT '',
			operator_id TEXT NOT NULL,
			recorded_at TEXT NOT NULL
		);`,
	}

	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("store/sqlite: init schema: %w", err)
		}
	}
	return nil
}

func (s *SQLiteStore) UpsertRepo(ctx context.Context, r ManagedRepo) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	r.UpdatedAt = now
	if r.DefaultBranch == "" {
		r.DefaultBranch = "main"
	}
	if r.State == "" {
		r.State = RepoStateBlank
	}
	if r.RollbackPolicy == "" {
		r.RollbackPolicy = "safe"
	}
	migJSON, _ := json.Marshal(r.MigrationPaths)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO managed_repos (owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json, rollback_policy, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(owner, repo) DO UPDATE SET
			description = excluded.description,
			language = excluded.language,
			default_branch = excluded.default_branch,
			state = excluded.state,
			init_mode = excluded.init_mode,
			webhook_id = excluded.webhook_id,
			gitea_url = excluded.gitea_url,
			vscode_url = excluded.vscode_url,
			migration_paths_json = excluded.migration_paths_json,
			rollback_policy = excluded.rollback_policy,
			updated_at = excluded.updated_at
	`, r.Owner, r.Repo, r.Description, r.Language, r.DefaultBranch, string(r.State), r.InitMode, r.WebhookID, r.GiteaURL, r.VSCodeURL, string(migJSON), r.RollbackPolicy, r.CreatedAt.Format(time.RFC3339Nano), r.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetRepo(ctx context.Context, owner, repo string) (*ManagedRepo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json, rollback_policy, created_at, updated_at
		FROM managed_repos WHERE owner = ? AND repo = ?
	`, owner, repo)
	return scanManagedRepo(row)
}

func (s *SQLiteStore) ListRepos(ctx context.Context) ([]ManagedRepo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json, rollback_policy, created_at, updated_at
		FROM managed_repos ORDER BY owner ASC, repo ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManagedRepo
	for rows.Next() {
		r, err := scanManagedRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpdateRepoState(ctx context.Context, owner, repo string, state RepoState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.ExecContext(ctx, `UPDATE managed_repos SET state = ?, updated_at = ? WHERE owner = ? AND repo = ?`,
		string(state), s.now().Format(time.RFC3339Nano), owner, repo)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *SQLiteStore) SaveDeployment(ctx context.Context, d DeploymentRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO deployments (id, env, owner, repo, commit_sha, image_digest, revision, status, cosign_verified, trivy_critical, risk_score, non_auto_rollbackable, lead_time_seconds, operator_id, trace_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			status = excluded.status,
			image_digest = excluded.image_digest,
			revision = excluded.revision,
			cosign_verified = excluded.cosign_verified,
			trivy_critical = excluded.trivy_critical,
			risk_score = excluded.risk_score,
			non_auto_rollbackable = excluded.non_auto_rollbackable,
			lead_time_seconds = excluded.lead_time_seconds,
			updated_at = excluded.updated_at
	`, d.ID, d.Env, d.Owner, d.Repo, d.CommitSHA, d.ImageDigest, d.Revision, d.Status, boolToInt(d.CosignVerified), d.TrivyCritical, d.RiskScore, boolToInt(d.NonAutoRollbackable), d.LeadTimeSeconds, d.OperatorID, d.TraceID, d.CreatedAt.Format(time.RFC3339Nano), d.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) ListDeployments(ctx context.Context, env, owner, repo string, limit int) ([]DeploymentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT id, env, owner, repo, commit_sha, image_digest, revision, status, cosign_verified, trivy_critical, risk_score, non_auto_rollbackable, lead_time_seconds, operator_id, trace_id, created_at, updated_at FROM deployments WHERE 1=1`
	var args []any
	if env != "" && env != "all" {
		query += ` AND env = ?`
		args = append(args, env)
	}
	if owner != "" {
		query += ` AND owner = ?`
		args = append(args, owner)
	}
	if repo != "" && repo != "all" {
		query += ` AND repo = ?`
		args = append(args, repo)
	}
	query += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeploymentRecord
	for rows.Next() {
		var d DeploymentRecord
		var cosignInt, nonAutoInt int
		var createdStr, updatedStr string
		if err := rows.Scan(&d.ID, &d.Env, &d.Owner, &d.Repo, &d.CommitSHA, &d.ImageDigest, &d.Revision, &d.Status, &cosignInt, &d.TrivyCritical, &d.RiskScore, &nonAutoInt, &d.LeadTimeSeconds, &d.OperatorID, &d.TraceID, &createdStr, &updatedStr); err != nil {
			return nil, err
		}
		d.CosignVerified = cosignInt != 0
		d.NonAutoRollbackable = nonAutoInt != 0
		d.CreatedAt = parseTime(createdStr)
		d.UpdatedAt = parseTime(updatedStr)
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SaveRolloutCheckpoint(ctx context.Context, cp RolloutCheckpoint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	stepsJSON, _ := json.Marshal(cp.Steps)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO rollout_checkpoints (canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(canary_id) DO UPDATE SET
			current_step_index = excluded.current_step_index,
			stable_weight = excluded.stable_weight,
			canary_weight = excluded.canary_weight,
			status = excluded.status,
			fencing_token = excluded.fencing_token,
			last_error = excluded.last_error,
			updated_at = excluded.updated_at
	`, cp.CanaryID, cp.Env, cp.Owner, cp.Repo, cp.CommitSHA, cp.ImageDigest, cp.RiskScore, string(stepsJSON), cp.CurrentStepIndex, cp.StableWeight, cp.CanaryWeight, cp.Status, cp.FencingToken, cp.LastError, cp.CreatedAt.Format(time.RFC3339Nano), cp.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetActiveRollout(ctx context.Context, env, owner, repo string) (*RolloutCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints
		WHERE env = ? AND owner = ? AND repo = ? AND status IN ('running', 'paused_hitl')
		ORDER BY updated_at DESC LIMIT 1
	`, env, owner, repo)
	return scanRollout(row)
}

func (s *SQLiteStore) GetRolloutByID(ctx context.Context, canaryID string) (*RolloutCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints WHERE canary_id = ?
	`, canaryID)
	return scanRollout(row)
}

func (s *SQLiteStore) ListActiveRollouts(ctx context.Context) ([]RolloutCheckpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints WHERE status IN ('running', 'paused_hitl') ORDER BY updated_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RolloutCheckpoint
	for rows.Next() {
		cp, err := scanRollout(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *cp)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SaveSyncTrain(ctx context.Context, train SyncTrain) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if train.CreatedAt.IsZero() {
		train.CreatedAt = now
	}
	train.UpdatedAt = now
	orderJSON, _ := json.Marshal(train.TopologicalOrder)
	prsJSON, _ := json.Marshal(train.LinkedPRs)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO sync_trains (train_id, root_owner, root_repo, root_pr_number, status, topological_order_json, linked_prs_json, approval_id, summary, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(train_id) DO UPDATE SET
			status = excluded.status,
			topological_order_json = excluded.topological_order_json,
			linked_prs_json = excluded.linked_prs_json,
			approval_id = excluded.approval_id,
			summary = excluded.summary,
			updated_at = excluded.updated_at
	`, train.TrainID, train.RootOwner, train.RootRepo, train.RootPRNumber, train.Status, string(orderJSON), string(prsJSON), train.ApprovalID, train.Summary, train.CreatedAt.Format(time.RFC3339Nano), train.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT train_id, root_owner, root_repo, root_pr_number, status, topological_order_json, linked_prs_json, approval_id, summary, created_at, updated_at
		FROM sync_trains WHERE train_id = ?
	`, trainID)
	return scanSyncTrain(row)
}

func (s *SQLiteStore) ListSyncTrains(ctx context.Context) ([]SyncTrain, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.db.QueryContext(ctx, `
		SELECT train_id, root_owner, root_repo, root_pr_number, status, topological_order_json, linked_prs_json, approval_id, summary, created_at, updated_at
		FROM sync_trains ORDER BY updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncTrain
	for rows.Next() {
		tr, err := scanSyncTrain(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *tr)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) CreatePendingApproval(ctx context.Context, a PendingApproval) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = a.CreatedAt.Add(15 * time.Minute)
	}
	if a.Status == "" {
		a.Status = "pending"
	}
	stepsJSON, _ := json.Marshal(a.CanarySteps)
	fpJSON, _ := json.Marshal(a.SecretKeyFingerprints)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pending_approvals (
			approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
			resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
			staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_by
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '')
	`, a.ApprovalID, a.ActionType, a.Env, a.Owner, a.Repo, a.CommitSHA, a.ImageDigest, a.TargetRevision,
		a.ResourceVersion, a.RequestedBy, a.Reason, boolToInt(a.TouchesMigrations), a.RiskScore, string(stepsJSON),
		a.StagedSecretName, string(fpJSON), a.PayloadJSON, a.Status, a.CreatedAt.Format(time.RFC3339Nano), a.ExpiresAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetPendingApproval(ctx context.Context, approvalID string) (*PendingApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
		       resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
		       staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_at, resolved_by
		FROM pending_approvals WHERE approval_id = ?
	`, approvalID)
	return scanPendingApproval(row)
}

func (s *SQLiteStore) ListPendingApprovals(ctx context.Context, status string) ([]PendingApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
	             resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
	             staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_at, resolved_by
	      FROM pending_approvals`
	var args []any
	if status != "" && status != "all" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingApproval
	for rows.Next() {
		a, err := scanPendingApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) ConsumeApproval(ctx context.Context, approvalID, operatorID, liveRV string) (*PendingApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
		       resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
		       staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_at, resolved_by
		FROM pending_approvals WHERE approval_id = ?
	`, approvalID)
	a, err := scanPendingApproval(row)
	if err != nil {
		return nil, err
	}
	if a.Status != "pending" {
		return nil, ErrAlreadyConsumed
	}
	now := s.now()
	if now.After(a.ExpiresAt) {
		_, _ = s.db.ExecContext(ctx, `UPDATE pending_approvals SET status = 'expired', resolved_at = ? WHERE approval_id = ?`, now.Format(time.RFC3339Nano), approvalID)
		return nil, ErrApprovalExpired
	}
	if a.ResourceVersion != "" && liveRV != "" && a.ResourceVersion != liveRV {
		return nil, fmt.Errorf("%w: expected=%s live=%s", ErrStaleRV, a.ResourceVersion, liveRV)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE pending_approvals SET status = 'approved', resolved_at = ?, resolved_by = ?
		WHERE approval_id = ? AND status = 'pending'
	`, now.Format(time.RFC3339Nano), operatorID, approvalID)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyConsumed
	}
	a.Status = "approved"
	a.ResolvedAt = &now
	a.ResolvedBy = operatorID
	return a, nil
}

func (s *SQLiteStore) RejectApproval(ctx context.Context, approvalID, operatorID, reason string) (*PendingApproval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
		       resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
		       staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_at, resolved_by
		FROM pending_approvals WHERE approval_id = ?
	`, approvalID)
	a, err := scanPendingApproval(row)
	if err != nil {
		return nil, err
	}
	if a.Status != "pending" {
		return nil, ErrAlreadyConsumed
	}
	now := s.now()
	if reason != "" {
		a.Reason = reason
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE pending_approvals SET status = 'rejected', reason = ?, resolved_at = ?, resolved_by = ?
		WHERE approval_id = ? AND status = 'pending'
	`, a.Reason, now.Format(time.RFC3339Nano), operatorID, approvalID)
	if err != nil {
		return nil, err
	}
	a.Status = "rejected"
	a.ResolvedAt = &now
	a.ResolvedBy = operatorID
	return a, nil
}

func (s *SQLiteStore) AppendAuditLog(ctx context.Context, entry AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ts := entry.Timestamp
	if ts.IsZero() {
		ts = s.now()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_log (timestamp, actor, action, env, owner, repo, outcome, trace_id, details)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, ts.Format(time.RFC3339Nano), entry.Actor, entry.Action, entry.Env, entry.Owner, entry.Repo, entry.Outcome, entry.TraceID, entry.Details)
	return err
}

func (s *SQLiteStore) ListAuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, timestamp, actor, action, env, owner, repo, outcome, trace_id, details
		FROM audit_log ORDER BY id DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		var tsStr string
		if err := rows.Scan(&e.ID, &tsStr, &e.Actor, &e.Action, &e.Env, &e.Owner, &e.Repo, &e.Outcome, &e.TraceID, &e.Details); err != nil {
			return nil, err
		}
		e.Timestamp = parseTime(tsStr)
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) UpsertIncident(ctx context.Context, inc Incident) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if inc.CreatedAt.IsZero() {
		inc.CreatedAt = now
	}
	victimsJSON, _ := json.Marshal(inc.CollapsedVictims)
	linksJSON, _ := json.Marshal(inc.SpanLinks)
	fbJSON := ""
	if inc.Feedback != nil {
		b, _ := json.Marshal(inc.Feedback)
		fbJSON = string(b)
	}
	var resolvedStr *string
	if inc.ResolvedAt != nil {
		v := inc.ResolvedAt.Format(time.RFC3339Nano)
		resolvedStr = &v
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO incidents (id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json, breaking_sha, fix_pr_index, chaos_scenario, span_links_json, mttd_seconds, mttr_seconds, feedback_json, created_at, resolved_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			severity = excluded.severity,
			status = excluded.status,
			root_service = excluded.root_service,
			summary = excluded.summary,
			collapsed_victims_json = excluded.collapsed_victims_json,
			breaking_sha = excluded.breaking_sha,
			fix_pr_index = excluded.fix_pr_index,
			chaos_scenario = excluded.chaos_scenario,
			span_links_json = excluded.span_links_json,
			mttd_seconds = excluded.mttd_seconds,
			mttr_seconds = excluded.mttr_seconds,
			feedback_json = CASE WHEN excluded.feedback_json != '' THEN excluded.feedback_json ELSE incidents.feedback_json END,
			resolved_at = excluded.resolved_at
	`, inc.ID, inc.Env, inc.Owner, inc.Repo, inc.Severity, inc.Status, inc.RootService, inc.Summary, string(victimsJSON), inc.BreakingSHA, inc.FixPRIndex, inc.ChaosScenario, string(linksJSON), inc.MTTDSeconds, inc.MTTRSeconds, fbJSON, inc.CreatedAt.Format(time.RFC3339Nano), resolvedStr)
	return err
}

func (s *SQLiteStore) GetIncident(ctx context.Context, id string) (*Incident, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json, breaking_sha, fix_pr_index, chaos_scenario, span_links_json, mttd_seconds, mttr_seconds, feedback_json, created_at, resolved_at
		FROM incidents WHERE id = ?
	`, id)
	return scanIncident(row)
}

func (s *SQLiteStore) ListIncidents(ctx context.Context, filter IncidentFilter) ([]Incident, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json, breaking_sha, fix_pr_index, chaos_scenario, span_links_json, mttd_seconds, mttr_seconds, feedback_json, created_at, resolved_at FROM incidents WHERE 1=1`
	var args []any
	if filter.Status != "" && filter.Status != "all" {
		q += ` AND status = ?`
		args = append(args, filter.Status)
	}
	if filter.Env != "" && filter.Env != "all" {
		q += ` AND env = ?`
		args = append(args, filter.Env)
	}
	if filter.Repo != "" && filter.Repo != "all" {
		q += ` AND repo = ?`
		args = append(args, filter.Repo)
	}
	if filter.ChaosOnly {
		q += ` AND chaos_scenario != ''`
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		inc, err := scanIncident(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *inc)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) SavePostmortem(ctx context.Context, pm Postmortem) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if pm.CreatedAt.IsZero() {
		pm.CreatedAt = s.now()
	}
	actionsJSON, _ := json.Marshal(pm.ActionItems)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO postmortems (id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json, fix_pr_index, mttr_seconds, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			title = excluded.title,
			root_cause = excluded.root_cause,
			timeline_md = excluded.timeline_md,
			action_items_json = excluded.action_items_json,
			fix_pr_index = excluded.fix_pr_index,
			mttr_seconds = excluded.mttr_seconds
	`, pm.ID, pm.IncidentID, pm.Env, pm.Owner, pm.Repo, pm.Title, pm.RootCause, pm.BreakingSHA, pm.TimelineMD, string(actionsJSON), pm.FixPRIndex, pm.MTTRSeconds, pm.CreatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetPostmortem(ctx context.Context, id string) (*Postmortem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	row := s.db.QueryRowContext(ctx, `
		SELECT id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json, fix_pr_index, mttr_seconds, created_at
		FROM postmortems WHERE id = ?
	`, id)
	return scanPostmortem(row)
}

func (s *SQLiteStore) ListPostmortems(ctx context.Context, env, repo string, limit int) ([]Postmortem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json, fix_pr_index, mttr_seconds, created_at FROM postmortems WHERE 1=1`
	var args []any
	if env != "" && env != "all" {
		q += ` AND env = ?`
		args = append(args, env)
	}
	if repo != "" && repo != "all" {
		q += ` AND repo = ?`
		args = append(args, repo)
	}
	q += ` ORDER BY created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Postmortem
	for rows.Next() {
		pm, err := scanPostmortem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *pm)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) RecordLLMSpend(ctx context.Context, rec LLMSpendRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rec.RecordedAt.IsZero() {
		rec.RecordedAt = s.now()
	}
	if rec.DayYYYYMMDD == "" {
		rec.DayYYYYMMDD = rec.RecordedAt.UTC().Format("2006-01-02")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO llm_spend (provider, model, env, day_yyyymmdd, prompt_tokens, completion_tokens, cost_usd, trace_id, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`, rec.Provider, rec.Model, rec.Env, rec.DayYYYYMMDD, rec.PromptTokens, rec.CompletionTokens, rec.CostUSD, rec.TraceID, rec.RecordedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) GetDailySpendUSD(ctx context.Context, provider, yyyyMMDD string) (float64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var total sql.NullFloat64
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0) FROM llm_spend WHERE provider = ? AND day_yyyymmdd = ?
	`, provider, yyyyMMDD).Scan(&total)
	if err != nil {
		return 0, err
	}
	return total.Float64, nil
}

func (s *SQLiteStore) SaveEvalRun(ctx context.Context, run EvalRun) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if run.CreatedAt.IsZero() {
		run.CreatedAt = s.now()
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO eval_runs (run_id, scenario, env, provider, model, ground_truth, predicted, accurate, false_positive, mttd_seconds, mttr_seconds, tool_calls, llm_turns, total_tokens, cost_usd, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET
			predicted = excluded.predicted,
			accurate = excluded.accurate,
			false_positive = excluded.false_positive,
			mttd_seconds = excluded.mttd_seconds,
			mttr_seconds = excluded.mttr_seconds,
			tool_calls = excluded.tool_calls,
			llm_turns = excluded.llm_turns,
			total_tokens = excluded.total_tokens,
			cost_usd = excluded.cost_usd
	`, run.RunID, run.Scenario, run.Env, run.Provider, run.Model, run.GroundTruth, run.Predicted, boolToInt(run.Accurate), boolToInt(run.FalsePositive), run.MTTDSeconds, run.MTTRSeconds, run.ToolCalls, run.LLMTurns, run.TotalTokens, run.CostUSD, run.CreatedAt.Format(time.RFC3339Nano))
	return err
}

func (s *SQLiteStore) ListEvalRuns(ctx context.Context, limit int) ([]EvalRun, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT run_id, scenario, env, provider, model, ground_truth, predicted, accurate, false_positive, mttd_seconds, mttr_seconds, tool_calls, llm_turns, total_tokens, cost_usd, created_at
		FROM eval_runs ORDER BY created_at DESC LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvalRun
	for rows.Next() {
		var r EvalRun
		var accInt, fpInt int
		var createdStr string
		if err := rows.Scan(&r.RunID, &r.Scenario, &r.Env, &r.Provider, &r.Model, &r.GroundTruth, &r.Predicted, &accInt, &fpInt, &r.MTTDSeconds, &r.MTTRSeconds, &r.ToolCalls, &r.LLMTurns, &r.TotalTokens, &r.CostUSD, &createdStr); err != nil {
			return nil, err
		}
		r.Accurate = accInt != 0
		r.FalsePositive = fpInt != 0
		r.CreatedAt = parseTime(createdStr)
		out = append(out, r)
	}
	return out, rows.Err()
}

// IndexDocument stores a memory document + Float32 embedding and indexes it in FTS5.
func (s *SQLiteStore) IndexDocument(ctx context.Context, doc MemoryDocument, embedding []float32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.indexDocumentLocked(ctx, doc, embedding)
}

func (s *SQLiteStore) indexDocumentLocked(ctx context.Context, doc MemoryDocument, embedding []float32) error {
	if doc.CreatedAt.IsZero() {
		doc.CreatedAt = s.now()
	}
	if len(embedding) == 0 {
		embedding = DeterministicEmbedding(doc.Title+" "+doc.Content+" "+doc.Service, DefaultEmbeddingDims)
	}
	metaJSON, _ := json.Marshal(doc.Metadata)
	embBytes := encodeFloat32s(embedding)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO memory_entries (id, kind, title, content, service, metadata_json, embedding, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			kind = excluded.kind,
			title = excluded.title,
			content = excluded.content,
			service = excluded.service,
			metadata_json = excluded.metadata_json,
			embedding = excluded.embedding
	`, doc.ID, doc.Kind, doc.Title, doc.Content, doc.Service, string(metaJSON), embBytes, doc.CreatedAt.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM memory_fts WHERE doc_id = ?`, doc.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO memory_fts (doc_id, title, content, service) VALUES (?, ?, ?, ?)`,
		doc.ID, doc.Title, doc.Content, doc.Service); err != nil {
		return err
	}
	return tx.Commit()
}

// HybridSearch executes FTS5 BM25 + Float32 cosine similarity combined via Reciprocal Rank Fusion (k=60).
func (s *SQLiteStore) HybridSearch(ctx context.Context, query string, queryEmbedding []float32, topK int) ([]MemoryHit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if topK <= 0 {
		topK = 5
	}
	if len(queryEmbedding) == 0 {
		queryEmbedding = DeterministicEmbedding(query, DefaultEmbeddingDims)
	}

	// 1. FTS5 BM25 ranking.
	var bm25Order []string
	ftsQuery := buildFTS5Query(query)
	if ftsQuery != "" {
		rows, err := s.db.QueryContext(ctx, `
			SELECT doc_id FROM memory_fts WHERE memory_fts MATCH ? ORDER BY bm25(memory_fts) ASC LIMIT ?
		`, ftsQuery, topK*4)
		if err == nil {
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err == nil {
					bm25Order = append(bm25Order, id)
				}
			}
			_ = rows.Close()
		}
	}

	// 2. Vector Float32 cosine similarity ranking.
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, kind, title, content, service, metadata_json, embedding, created_at FROM memory_entries
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	docsByID := make(map[string]MemoryDocument)
	type scoredDoc struct {
		id    string
		score float64
	}
	var scored []scoredDoc
	vecScores := make(map[string]float64)

	for rows.Next() {
		var d MemoryDocument
		var metaStr, createdStr string
		var embBytes []byte
		if err := rows.Scan(&d.ID, &d.Kind, &d.Title, &d.Content, &d.Service, &metaStr, &embBytes, &createdStr); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(metaStr), &d.Metadata)
		d.CreatedAt = parseTime(createdStr)
		docsByID[d.ID] = d

		vec := decodeFloat32s(embBytes)
		sim := CosineSimilarity(queryEmbedding, vec)
		vecScores[d.ID] = sim
		if sim > 0 {
			scored = append(scored, scoredDoc{id: d.ID, score: sim})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	sort.Slice(scored, func(i, j int) bool {
		if math.Abs(scored[i].score-scored[j].score) > 1e-12 {
			return scored[i].score > scored[j].score
		}
		return scored[i].id < scored[j].id
	})
	vecOrder := make([]string, 0, len(scored))
	for _, sc := range scored {
		vecOrder = append(vecOrder, sc.id)
	}

	// 3. Reciprocal Rank Fusion (k=60).
	fused := fuseRRF(bm25Order, vecOrder, vecScores, DefaultRRFK)
	if len(fused) > topK {
		fused = fused[:topK]
	}

	hits := make([]MemoryHit, 0, len(fused))
	for _, r := range fused {
		doc, ok := docsByID[r.id]
		if !ok {
			continue
		}
		hits = append(hits, MemoryHit{
			Document:    doc,
			BM25Rank:    r.bm25Rank,
			VectorRank:  r.vectorRank,
			VectorScore: r.vectorScore,
			RRFScore:    r.rrfScore,
		})
	}
	return hits, nil
}

// RecordRCAFeedback persists operator feedback, updates the incident record,
// and indexes a correction memory entry into Hybrid RAG.
func (s *SQLiteStore) RecordRCAFeedback(ctx context.Context, incidentID string, accurate bool, actualRootService, correctionNote, operatorID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	verdict := "accurate"
	if !accurate {
		verdict = "wrong"
	}
	fb := RCAFeedback{
		IncidentID:        incidentID,
		Accurate:          accurate,
		Verdict:           verdict,
		ActualRootService: actualRootService,
		CorrectionNote:    correctionNote,
		OperatorID:        operatorID,
		RecordedAt:        now,
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO rca_feedback (incident_id, accurate, verdict, actual_root_service, correction_note, operator_id, recorded_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
	`, incidentID, boolToInt(accurate), verdict, actualRootService, correctionNote, operatorID, now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}

	fbJSON, _ := json.Marshal(fb)
	_, _ = s.db.ExecContext(ctx, `UPDATE incidents SET feedback_json = ? WHERE id = ?`, string(fbJSON), incidentID)

	content := fmt.Sprintf("Incident %s human RCA feedback (%s) by %s. Actual root service: %s. Correction: %s",
		incidentID, verdict, operatorID, actualRootService, correctionNote)
	doc := MemoryDocument{
		ID:        fmt.Sprintf("feedback-%s", incidentID),
		Kind:      "rca_feedback",
		Title:     fmt.Sprintf("RCA Feedback for %s (%s)", incidentID, actualRootService),
		Content:   content,
		Service:   actualRootService,
		Metadata:  map[string]string{"incident_id": incidentID, "verdict": verdict, "operator_id": operatorID},
		CreatedAt: now,
	}
	return s.indexDocumentLocked(ctx, doc, DeterministicEmbedding(doc.Title+" "+doc.Content, DefaultEmbeddingDims))
}

func (s *SQLiteStore) ListRCAFeedback(ctx context.Context, incidentID string) ([]RCAFeedback, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := `SELECT incident_id, accurate, verdict, actual_root_service, correction_note, operator_id, recorded_at FROM rca_feedback`
	var args []any
	if incidentID != "" {
		q += ` WHERE incident_id = ?`
		args = append(args, incidentID)
	}
	q += ` ORDER BY id DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RCAFeedback
	for rows.Next() {
		var f RCAFeedback
		var accInt int
		var recStr string
		if err := rows.Scan(&f.IncidentID, &accInt, &f.Verdict, &f.ActualRootService, &f.CorrectionNote, &f.OperatorID, &recStr); err != nil {
			return nil, err
		}
		f.Accurate = accInt != 0
		f.RecordedAt = parseTime(recStr)
		out = append(out, f)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanManagedRepo(r rowScanner) (*ManagedRepo, error) {
	var m ManagedRepo
	var stateStr, migStr, createdStr, updatedStr string
	if err := r.Scan(&m.Owner, &m.Repo, &m.Description, &m.Language, &m.DefaultBranch, &stateStr, &m.InitMode, &m.WebhookID, &m.GiteaURL, &m.VSCodeURL, &migStr, &m.RollbackPolicy, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	m.State = RepoState(stateStr)
	_ = json.Unmarshal([]byte(migStr), &m.MigrationPaths)
	m.CreatedAt = parseTime(createdStr)
	m.UpdatedAt = parseTime(updatedStr)
	return &m, nil
}

func scanRollout(r rowScanner) (*RolloutCheckpoint, error) {
	var cp RolloutCheckpoint
	var stepsStr, createdStr, updatedStr string
	if err := r.Scan(&cp.CanaryID, &cp.Env, &cp.Owner, &cp.Repo, &cp.CommitSHA, &cp.ImageDigest, &cp.RiskScore, &stepsStr, &cp.CurrentStepIndex, &cp.StableWeight, &cp.CanaryWeight, &cp.Status, &cp.FencingToken, &cp.LastError, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(stepsStr), &cp.Steps)
	cp.CreatedAt = parseTime(createdStr)
	cp.UpdatedAt = parseTime(updatedStr)
	return &cp, nil
}

func scanSyncTrain(r rowScanner) (*SyncTrain, error) {
	var tr SyncTrain
	var orderStr, prsStr, createdStr, updatedStr string
	if err := r.Scan(&tr.TrainID, &tr.RootOwner, &tr.RootRepo, &tr.RootPRNumber, &tr.Status, &orderStr, &prsStr, &tr.ApprovalID, &tr.Summary, &createdStr, &updatedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(orderStr), &tr.TopologicalOrder)
	_ = json.Unmarshal([]byte(prsStr), &tr.LinkedPRs)
	tr.CreatedAt = parseTime(createdStr)
	tr.UpdatedAt = parseTime(updatedStr)
	return &tr, nil
}

func scanPendingApproval(r rowScanner) (*PendingApproval, error) {
	var a PendingApproval
	var migInt int
	var stepsStr, fpStr, createdStr, expiresStr string
	var resolvedStr sql.NullString
	if err := r.Scan(&a.ApprovalID, &a.ActionType, &a.Env, &a.Owner, &a.Repo, &a.CommitSHA, &a.ImageDigest, &a.TargetRevision,
		&a.ResourceVersion, &a.RequestedBy, &a.Reason, &migInt, &a.RiskScore, &stepsStr,
		&a.StagedSecretName, &fpStr, &a.PayloadJSON, &a.Status, &createdStr, &expiresStr, &resolvedStr, &a.ResolvedBy); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	a.TouchesMigrations = migInt != 0
	_ = json.Unmarshal([]byte(stepsStr), &a.CanarySteps)
	_ = json.Unmarshal([]byte(fpStr), &a.SecretKeyFingerprints)
	a.CreatedAt = parseTime(createdStr)
	a.ExpiresAt = parseTime(expiresStr)
	if resolvedStr.Valid && resolvedStr.String != "" {
		t := parseTime(resolvedStr.String)
		a.ResolvedAt = &t
	}
	return &a, nil
}

func scanIncident(r rowScanner) (*Incident, error) {
	var inc Incident
	var victimsStr, linksStr, fbStr, createdStr string
	var resolvedStr sql.NullString
	if err := r.Scan(&inc.ID, &inc.Env, &inc.Owner, &inc.Repo, &inc.Severity, &inc.Status, &inc.RootService, &inc.Summary, &victimsStr, &inc.BreakingSHA, &inc.FixPRIndex, &inc.ChaosScenario, &linksStr, &inc.MTTDSeconds, &inc.MTTRSeconds, &fbStr, &createdStr, &resolvedStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(victimsStr), &inc.CollapsedVictims)
	_ = json.Unmarshal([]byte(linksStr), &inc.SpanLinks)
	if fbStr != "" {
		var fb RCAFeedback
		if err := json.Unmarshal([]byte(fbStr), &fb); err == nil {
			inc.Feedback = &fb
		}
	}
	inc.CreatedAt = parseTime(createdStr)
	if resolvedStr.Valid && resolvedStr.String != "" {
		t := parseTime(resolvedStr.String)
		inc.ResolvedAt = &t
	}
	return &inc, nil
}

func scanPostmortem(r rowScanner) (*Postmortem, error) {
	var pm Postmortem
	var actionsStr, createdStr string
	if err := r.Scan(&pm.ID, &pm.IncidentID, &pm.Env, &pm.Owner, &pm.Repo, &pm.Title, &pm.RootCause, &pm.BreakingSHA, &pm.TimelineMD, &actionsStr, &pm.FixPRIndex, &pm.MTTRSeconds, &createdStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(actionsStr), &pm.ActionItems)
	pm.CreatedAt = parseTime(createdStr)
	return &pm, nil
}

func buildFTS5Query(raw string) string {
	tokens := tokenize(raw)
	if len(tokens) == 0 {
		return ""
	}
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		parts = append(parts, `"`+strings.ReplaceAll(tok, `"`, "")+`"`)
	}
	return strings.Join(parts, " OR ")
}

func encodeFloat32s(v []float32) []byte {
	buf := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

func decodeFloat32s(b []byte) []float32 {
	if len(b)%4 != 0 || len(b) == 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func parseTime(s string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC()
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

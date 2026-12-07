package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgvector "github.com/pgvector/pgvector-go"
	pgxvector "github.com/pgvector/pgvector-go/pgx"
)

// PostgresStore implements FullStore over PostgreSQL 17 + pgvector using pgxpool
// with pgxvector.RegisterTypes wired in AfterConnect, tsvector + HNSW <=> RRF (k=60),
// and pg_try_advisory_lock helpers (01 §2.2, §4.6).
type PostgresStore struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

var _ FullStore = (*PostgresStore)(nil)

// BuildPostgresPoolConfig builds a pgxpool.Config with pgxvector.RegisterTypes
// registered on every pooled connection via AfterConnect (01 §2.2).
func BuildPostgresPoolConfig(dsn string) (*pgxpool.Config, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("store/postgres: DSN is required")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store/postgres: parse config: %w", err)
	}
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		return pgxvector.RegisterTypes(ctx, conn)
	}
	return cfg, nil
}

// PostgresSchemaStatements returns the ordered idempotent DDL statements for PostgreSQL 17 + pgvector,
// starting with `CREATE EXTENSION IF NOT EXISTS vector;` and an HNSW cosine index.
func PostgresSchemaStatements(dims int) []string {
	if dims <= 0 {
		dims = DefaultEmbeddingDims
	}
	return []string{
		`CREATE EXTENSION IF NOT EXISTS vector;`,
		`CREATE TABLE IF NOT EXISTS managed_repos (
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			language TEXT NOT NULL DEFAULT '',
			default_branch TEXT NOT NULL DEFAULT 'main',
			state TEXT NOT NULL DEFAULT 'blank',
			init_mode TEXT NOT NULL DEFAULT '',
			webhook_id BIGINT NOT NULL DEFAULT 0,
			gitea_url TEXT NOT NULL DEFAULT '',
			vscode_url TEXT NOT NULL DEFAULT '',
			migration_paths_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			rollback_policy TEXT NOT NULL DEFAULT 'safe',
			created_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL,
			PRIMARY KEY (owner, repo)
		);`,
		`CREATE TABLE IF NOT EXISTS deployments (
			id TEXT PRIMARY KEY,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			commit_sha TEXT NOT NULL,
			image_digest TEXT NOT NULL DEFAULT '',
			revision BIGINT NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			cosign_verified BOOLEAN NOT NULL DEFAULT FALSE,
			trivy_critical INTEGER NOT NULL DEFAULT 0,
			risk_score INTEGER NOT NULL DEFAULT 0,
			non_auto_rollbackable BOOLEAN NOT NULL DEFAULT FALSE,
			lead_time_seconds BIGINT NOT NULL DEFAULT 0,
			operator_id TEXT NOT NULL DEFAULT '',
			trace_id TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL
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
			steps_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			current_step_index INTEGER NOT NULL DEFAULT 0,
			stable_weight INTEGER NOT NULL DEFAULT 100,
			canary_weight INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			fencing_token BIGINT NOT NULL DEFAULT 0,
			last_error TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_rollouts_target ON rollout_checkpoints(env, owner, repo, status);`,
		`CREATE TABLE IF NOT EXISTS sync_trains (
			train_id TEXT PRIMARY KEY,
			root_owner TEXT NOT NULL,
			root_repo TEXT NOT NULL,
			root_pr_number BIGINT NOT NULL DEFAULT 0,
			status TEXT NOT NULL,
			topological_order_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			linked_prs_json JSONB NOT NULL DEFAULT '{}'::jsonb,
			approval_id TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			created_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS pending_approvals (
			approval_id TEXT PRIMARY KEY,
			action_type TEXT NOT NULL,
			env TEXT NOT NULL,
			owner TEXT NOT NULL,
			repo TEXT NOT NULL,
			commit_sha TEXT NOT NULL DEFAULT '',
			image_digest TEXT NOT NULL DEFAULT '',
			target_revision BIGINT NOT NULL DEFAULT 0,
			resource_version TEXT NOT NULL,
			requested_by TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			touches_migrations BOOLEAN NOT NULL DEFAULT FALSE,
			risk_score INTEGER NOT NULL DEFAULT 0,
			canary_steps_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			staged_secret_name TEXT NOT NULL DEFAULT '',
			secret_fingerprints_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			payload_json TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'pending',
			created_at TIMESTAMPTZ NOT NULL,
			expires_at TIMESTAMPTZ NOT NULL,
			resolved_at TIMESTAMPTZ,
			resolved_by TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE TABLE IF NOT EXISTS audit_log (
			id BIGSERIAL PRIMARY KEY,
			timestamp TIMESTAMPTZ NOT NULL,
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
			collapsed_victims_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			breaking_sha TEXT NOT NULL DEFAULT '',
			fix_pr_index BIGINT NOT NULL DEFAULT 0,
			chaos_scenario TEXT NOT NULL DEFAULT '',
			span_links_json JSONB NOT NULL DEFAULT '{}'::jsonb,
			mttd_seconds BIGINT NOT NULL DEFAULT 0,
			mttr_seconds BIGINT NOT NULL DEFAULT 0,
			feedback_json JSONB,
			created_at TIMESTAMPTZ NOT NULL,
			resolved_at TIMESTAMPTZ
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
			action_items_json JSONB NOT NULL DEFAULT '[]'::jsonb,
			fix_pr_index BIGINT NOT NULL DEFAULT 0,
			mttr_seconds BIGINT NOT NULL DEFAULT 0,
			created_at TIMESTAMPTZ NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS llm_spend (
			id BIGSERIAL PRIMARY KEY,
			provider TEXT NOT NULL,
			model TEXT NOT NULL,
			env TEXT NOT NULL,
			day_yyyymmdd TEXT NOT NULL,
			prompt_tokens BIGINT NOT NULL DEFAULT 0,
			completion_tokens BIGINT NOT NULL DEFAULT 0,
			cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			trace_id TEXT NOT NULL DEFAULT '',
			recorded_at TIMESTAMPTZ NOT NULL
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
			accurate BOOLEAN NOT NULL DEFAULT FALSE,
			false_positive BOOLEAN NOT NULL DEFAULT FALSE,
			mttd_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
			mttr_seconds DOUBLE PRECISION NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			llm_turns INTEGER NOT NULL DEFAULT 0,
			total_tokens BIGINT NOT NULL DEFAULT 0,
			cost_usd DOUBLE PRECISION NOT NULL DEFAULT 0,
			created_at TIMESTAMPTZ NOT NULL
		);`,
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS memory_entries (
			id TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			title TEXT NOT NULL,
			content TEXT NOT NULL,
			service TEXT NOT NULL DEFAULT '',
			metadata_json JSONB NOT NULL DEFAULT '{}'::jsonb,
			tsv tsvector GENERATED ALWAYS AS (to_tsvector('english', coalesce(title, '') || ' ' || coalesce(content, '') || ' ' || coalesce(service, ''))) STORED,
			embedding vector(%d),
			created_at TIMESTAMPTZ NOT NULL
		);`, dims),
		`CREATE INDEX IF NOT EXISTS idx_memory_entries_tsv ON memory_entries USING GIN (tsv);`,
		`CREATE INDEX IF NOT EXISTS idx_memory_entries_hnsw ON memory_entries USING hnsw (embedding vector_cosine_ops);`,
		`CREATE TABLE IF NOT EXISTS rca_feedback (
			id BIGSERIAL PRIMARY KEY,
			incident_id TEXT NOT NULL,
			accurate BOOLEAN NOT NULL,
			verdict TEXT NOT NULL,
			actual_root_service TEXT NOT NULL DEFAULT '',
			correction_note TEXT NOT NULL DEFAULT '',
			operator_id TEXT NOT NULL,
			recorded_at TIMESTAMPTZ NOT NULL
		);`,
	}
}

// BuildPostgresHybridRRFQuery builds the canonical PostgreSQL Hybrid Search SQL
// combining tsvector/ts_rank_cd BM25 with pgvector HNSW cosine distance (<=>)
// via Reciprocal Rank Fusion (k=60).
func BuildPostgresHybridRRFQuery(k int) string {
	if k <= 0 {
		k = DefaultRRFK
	}
	return fmt.Sprintf(`
WITH bm25 AS (
	SELECT id,
	       ROW_NUMBER() OVER (ORDER BY ts_rank_cd(tsv, plainto_tsquery('english', $1)) DESC, id ASC) AS rank
	FROM memory_entries
	WHERE plainto_tsquery('english', $1) @@ tsv
	LIMIT $3
),
vec AS (
	SELECT id,
	       1.0 - (embedding <=> $2) AS cosine_sim,
	       ROW_NUMBER() OVER (ORDER BY embedding <=> $2 ASC, id ASC) AS rank
	FROM memory_entries
	WHERE embedding IS NOT NULL
	ORDER BY embedding <=> $2 ASC
	LIMIT $3
),
fused AS (
	SELECT COALESCE(bm25.id, vec.id) AS id,
	       COALESCE(bm25.rank, 0) AS bm25_rank,
	       COALESCE(vec.rank, 0) AS vec_rank,
	       COALESCE(vec.cosine_sim, 0.0) AS vec_score,
	       COALESCE(1.0 / (%d + bm25.rank), 0.0) + COALESCE(1.0 / (%d + vec.rank), 0.0) AS rrf_score
	FROM bm25
	FULL OUTER JOIN vec ON bm25.id = vec.id
)
SELECT m.id, m.kind, m.title, m.content, m.service, m.metadata_json::text, m.created_at,
       f.bm25_rank, f.vec_rank, f.vec_score, f.rrf_score
FROM fused f
JOIN memory_entries m ON m.id = f.id
ORDER BY f.rrf_score DESC, m.id ASC
LIMIT $4;`, k, k)
}

// AdvisoryLockSQL returns the PostgreSQL advisory lock acquisition query.
func AdvisoryLockSQL() string {
	return `SELECT pg_try_advisory_lock(hashtext($1));`
}

// AdvisoryUnlockSQL returns the PostgreSQL advisory lock release query.
func AdvisoryUnlockSQL() string {
	return `SELECT pg_advisory_unlock(hashtext($1));`
}

// OpenPostgres connects to PostgreSQL 17 + pgvector, registers vector types in AfterConnect,
// and ensures the schema + vector extension + HNSW index exist.
func OpenPostgres(ctx context.Context, dsn string) (*PostgresStore, error) {
	// Ensure vector extension exists BEFORE pgxvector.RegisterTypes runs on pool connections
	// by bootstrapping extension on an initial connection if needed.
	rawCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("store/postgres: parse dsn: %w", err)
	}
	if initConn, connErr := pgx.ConnectConfig(ctx, rawCfg); connErr == nil {
		_, _ = initConn.Exec(ctx, `CREATE EXTENSION IF NOT EXISTS vector;`)
		_ = initConn.Close(ctx)
	}

	poolCfg, err := BuildPostgresPoolConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("store/postgres: connect pool: %w", err)
	}
	s := &PostgresStore{
		pool: pool,
		now:  func() time.Time { return time.Now().UTC() },
	}
	for _, stmt := range PostgresSchemaStatements(DefaultEmbeddingDims) {
		if _, err := pool.Exec(ctx, stmt); err != nil {
			pool.Close()
			return nil, fmt.Errorf("store/postgres: init schema: %w", err)
		}
	}
	return s, nil
}

// Driver returns "postgres".
func (s *PostgresStore) Driver() string { return "postgres" }

// SetClock overrides the clock used for TTL comparisons in tests.
func (s *PostgresStore) SetClock(fn func() time.Time) {
	if fn != nil {
		s.now = fn
	}
}

// Close closes the underlying pgxpool.
func (s *PostgresStore) Close() error {
	if s.pool != nil {
		s.pool.Close()
	}
	return nil
}

// TryAdvisoryLock attempts a PostgreSQL session advisory lock using pg_try_advisory_lock(hashtext($1)).
func (s *PostgresStore) TryAdvisoryLock(ctx context.Context, leaseKey string) (bool, error) {
	var acquired bool
	err := s.pool.QueryRow(ctx, AdvisoryLockSQL(), leaseKey).Scan(&acquired)
	return acquired, err
}

// ReleaseAdvisoryLock releases a PostgreSQL advisory lock.
func (s *PostgresStore) ReleaseAdvisoryLock(ctx context.Context, leaseKey string) (bool, error) {
	var released bool
	err := s.pool.QueryRow(ctx, AdvisoryUnlockSQL(), leaseKey).Scan(&released)
	return released, err
}

func (s *PostgresStore) UpsertRepo(ctx context.Context, r ManagedRepo) error {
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
	_, err := s.pool.Exec(ctx, `
		INSERT INTO managed_repos (owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json, rollback_policy, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11::jsonb, $12, $13, $14)
		ON CONFLICT(owner, repo) DO UPDATE SET
			description = EXCLUDED.description,
			language = EXCLUDED.language,
			default_branch = EXCLUDED.default_branch,
			state = EXCLUDED.state,
			init_mode = EXCLUDED.init_mode,
			webhook_id = EXCLUDED.webhook_id,
			gitea_url = EXCLUDED.gitea_url,
			vscode_url = EXCLUDED.vscode_url,
			migration_paths_json = EXCLUDED.migration_paths_json,
			rollback_policy = EXCLUDED.rollback_policy,
			updated_at = EXCLUDED.updated_at
	`, r.Owner, r.Repo, r.Description, r.Language, r.DefaultBranch, string(r.State), r.InitMode, r.WebhookID, r.GiteaURL, r.VSCodeURL, string(migJSON), r.RollbackPolicy, r.CreatedAt, r.UpdatedAt)
	return err
}

func (s *PostgresStore) GetRepo(ctx context.Context, owner, repo string) (*ManagedRepo, error) {
	var m ManagedRepo
	var stateStr, migStr string
	err := s.pool.QueryRow(ctx, `
		SELECT owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json::text, rollback_policy, created_at, updated_at
		FROM managed_repos WHERE owner = $1 AND repo = $2
	`, owner, repo).Scan(&m.Owner, &m.Repo, &m.Description, &m.Language, &m.DefaultBranch, &stateStr, &m.InitMode, &m.WebhookID, &m.GiteaURL, &m.VSCodeURL, &migStr, &m.RollbackPolicy, &m.CreatedAt, &m.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	m.State = RepoState(stateStr)
	_ = json.Unmarshal([]byte(migStr), &m.MigrationPaths)
	return &m, nil
}

func (s *PostgresStore) ListRepos(ctx context.Context) ([]ManagedRepo, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT owner, repo, description, language, default_branch, state, init_mode, webhook_id, gitea_url, vscode_url, migration_paths_json::text, rollback_policy, created_at, updated_at
		FROM managed_repos ORDER BY owner ASC, repo ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ManagedRepo
	for rows.Next() {
		var m ManagedRepo
		var stateStr, migStr string
		if err := rows.Scan(&m.Owner, &m.Repo, &m.Description, &m.Language, &m.DefaultBranch, &stateStr, &m.InitMode, &m.WebhookID, &m.GiteaURL, &m.VSCodeURL, &migStr, &m.RollbackPolicy, &m.CreatedAt, &m.UpdatedAt); err != nil {
			return nil, err
		}
		m.State = RepoState(stateStr)
		_ = json.Unmarshal([]byte(migStr), &m.MigrationPaths)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpdateRepoState(ctx context.Context, owner, repo string, state RepoState) error {
	tag, err := s.pool.Exec(ctx, `UPDATE managed_repos SET state = $1, updated_at = $2 WHERE owner = $3 AND repo = $4`,
		string(state), s.now(), owner, repo)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) SaveDeployment(ctx context.Context, d DeploymentRecord) error {
	now := s.now()
	if d.CreatedAt.IsZero() {
		d.CreatedAt = now
	}
	d.UpdatedAt = now
	_, err := s.pool.Exec(ctx, `
		INSERT INTO deployments (id, env, owner, repo, commit_sha, image_digest, revision, status, cosign_verified, trivy_critical, risk_score, non_auto_rollbackable, lead_time_seconds, operator_id, trace_id, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)
		ON CONFLICT(id) DO UPDATE SET
			status = EXCLUDED.status,
			image_digest = EXCLUDED.image_digest,
			revision = EXCLUDED.revision,
			cosign_verified = EXCLUDED.cosign_verified,
			trivy_critical = EXCLUDED.trivy_critical,
			risk_score = EXCLUDED.risk_score,
			non_auto_rollbackable = EXCLUDED.non_auto_rollbackable,
			lead_time_seconds = EXCLUDED.lead_time_seconds,
			updated_at = EXCLUDED.updated_at
	`, d.ID, d.Env, d.Owner, d.Repo, d.CommitSHA, d.ImageDigest, d.Revision, d.Status, d.CosignVerified, d.TrivyCritical, d.RiskScore, d.NonAutoRollbackable, d.LeadTimeSeconds, d.OperatorID, d.TraceID, d.CreatedAt, d.UpdatedAt)
	return err
}

func (s *PostgresStore) ListDeployments(ctx context.Context, env, owner, repo string, limit int) ([]DeploymentRecord, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, env, owner, repo, commit_sha, image_digest, revision, status, cosign_verified, trivy_critical, risk_score, non_auto_rollbackable, lead_time_seconds, operator_id, trace_id, created_at, updated_at FROM deployments WHERE 1=1`
	var args []any
	idx := 1
	if env != "" && env != "all" {
		q += fmt.Sprintf(" AND env = $%d", idx)
		args = append(args, env)
		idx++
	}
	if owner != "" {
		q += fmt.Sprintf(" AND owner = $%d", idx)
		args = append(args, owner)
		idx++
	}
	if repo != "" && repo != "all" {
		q += fmt.Sprintf(" AND repo = $%d", idx)
		args = append(args, repo)
		idx++
	}
	q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", idx)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DeploymentRecord
	for rows.Next() {
		var d DeploymentRecord
		if err := rows.Scan(&d.ID, &d.Env, &d.Owner, &d.Repo, &d.CommitSHA, &d.ImageDigest, &d.Revision, &d.Status, &d.CosignVerified, &d.TrivyCritical, &d.RiskScore, &d.NonAutoRollbackable, &d.LeadTimeSeconds, &d.OperatorID, &d.TraceID, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SaveRolloutCheckpoint(ctx context.Context, cp RolloutCheckpoint) error {
	now := s.now()
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	stepsJSON, _ := json.Marshal(cp.Steps)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO rollout_checkpoints (canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT(canary_id) DO UPDATE SET
			current_step_index = EXCLUDED.current_step_index,
			stable_weight = EXCLUDED.stable_weight,
			canary_weight = EXCLUDED.canary_weight,
			status = EXCLUDED.status,
			fencing_token = EXCLUDED.fencing_token,
			last_error = EXCLUDED.last_error,
			updated_at = EXCLUDED.updated_at
	`, cp.CanaryID, cp.Env, cp.Owner, cp.Repo, cp.CommitSHA, cp.ImageDigest, cp.RiskScore, string(stepsJSON), cp.CurrentStepIndex, cp.StableWeight, cp.CanaryWeight, cp.Status, int64(cp.FencingToken), cp.LastError, cp.CreatedAt, cp.UpdatedAt)
	return err
}

func (s *PostgresStore) GetActiveRollout(ctx context.Context, env, owner, repo string) (*RolloutCheckpoint, error) {
	return s.scanRolloutRow(s.pool.QueryRow(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json::text, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints WHERE env = $1 AND owner = $2 AND repo = $3 AND status IN ('running', 'paused_hitl')
		ORDER BY updated_at DESC LIMIT 1
	`, env, owner, repo))
}

func (s *PostgresStore) GetRolloutByID(ctx context.Context, canaryID string) (*RolloutCheckpoint, error) {
	return s.scanRolloutRow(s.pool.QueryRow(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json::text, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints WHERE canary_id = $1
	`, canaryID))
}

func (s *PostgresStore) ListActiveRollouts(ctx context.Context) ([]RolloutCheckpoint, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT canary_id, env, owner, repo, commit_sha, image_digest, risk_score, steps_json::text, current_step_index, stable_weight, canary_weight, status, fencing_token, last_error, created_at, updated_at
		FROM rollout_checkpoints WHERE status IN ('running', 'paused_hitl') ORDER BY updated_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RolloutCheckpoint
	for rows.Next() {
		cp, err := s.scanRolloutRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *cp)
	}
	return out, rows.Err()
}

func (s *PostgresStore) scanRolloutRow(r pgx.Row) (*RolloutCheckpoint, error) {
	var cp RolloutCheckpoint
	var stepsStr string
	var token int64
	if err := r.Scan(&cp.CanaryID, &cp.Env, &cp.Owner, &cp.Repo, &cp.CommitSHA, &cp.ImageDigest, &cp.RiskScore, &stepsStr, &cp.CurrentStepIndex, &cp.StableWeight, &cp.CanaryWeight, &cp.Status, &token, &cp.LastError, &cp.CreatedAt, &cp.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	cp.FencingToken = uint64(token)
	_ = json.Unmarshal([]byte(stepsStr), &cp.Steps)
	return &cp, nil
}

func (s *PostgresStore) SaveSyncTrain(ctx context.Context, train SyncTrain) error {
	now := s.now()
	if train.CreatedAt.IsZero() {
		train.CreatedAt = now
	}
	train.UpdatedAt = now
	orderJSON, _ := json.Marshal(train.TopologicalOrder)
	prsJSON, _ := json.Marshal(train.LinkedPRs)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO sync_trains (train_id, root_owner, root_repo, root_pr_number, status, topological_order_json, linked_prs_json, approval_id, summary, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7::jsonb, $8, $9, $10, $11)
		ON CONFLICT(train_id) DO UPDATE SET
			status = EXCLUDED.status,
			topological_order_json = EXCLUDED.topological_order_json,
			linked_prs_json = EXCLUDED.linked_prs_json,
			approval_id = EXCLUDED.approval_id,
			summary = EXCLUDED.summary,
			updated_at = EXCLUDED.updated_at
	`, train.TrainID, train.RootOwner, train.RootRepo, train.RootPRNumber, train.Status, string(orderJSON), string(prsJSON), train.ApprovalID, train.Summary, train.CreatedAt, train.UpdatedAt)
	return err
}

func (s *PostgresStore) GetSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error) {
	var tr SyncTrain
	var orderStr, prsStr string
	err := s.pool.QueryRow(ctx, `
		SELECT train_id, root_owner, root_repo, root_pr_number, status, topological_order_json::text, linked_prs_json::text, approval_id, summary, created_at, updated_at
		FROM sync_trains WHERE train_id = $1
	`, trainID).Scan(&tr.TrainID, &tr.RootOwner, &tr.RootRepo, &tr.RootPRNumber, &tr.Status, &orderStr, &prsStr, &tr.ApprovalID, &tr.Summary, &tr.CreatedAt, &tr.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(orderStr), &tr.TopologicalOrder)
	_ = json.Unmarshal([]byte(prsStr), &tr.LinkedPRs)
	return &tr, nil
}

func (s *PostgresStore) ListSyncTrains(ctx context.Context) ([]SyncTrain, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT train_id, root_owner, root_repo, root_pr_number, status, topological_order_json::text, linked_prs_json::text, approval_id, summary, created_at, updated_at
		FROM sync_trains ORDER BY updated_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SyncTrain
	for rows.Next() {
		var tr SyncTrain
		var orderStr, prsStr string
		if err := rows.Scan(&tr.TrainID, &tr.RootOwner, &tr.RootRepo, &tr.RootPRNumber, &tr.Status, &orderStr, &prsStr, &tr.ApprovalID, &tr.Summary, &tr.CreatedAt, &tr.UpdatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(orderStr), &tr.TopologicalOrder)
		_ = json.Unmarshal([]byte(prsStr), &tr.LinkedPRs)
		out = append(out, tr)
	}
	return out, rows.Err()
}

func (s *PostgresStore) CreatePendingApproval(ctx context.Context, a PendingApproval) error {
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
	_, err := s.pool.Exec(ctx, `
		INSERT INTO pending_approvals (
			approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
			resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json,
			staged_secret_name, secret_fingerprints_json, payload_json, status, created_at, expires_at, resolved_by
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::jsonb, $15, $16::jsonb, $17, $18, $19, $20, '')
	`, a.ApprovalID, a.ActionType, a.Env, a.Owner, a.Repo, a.CommitSHA, a.ImageDigest, a.TargetRevision,
		a.ResourceVersion, a.RequestedBy, a.Reason, a.TouchesMigrations, a.RiskScore, string(stepsJSON),
		a.StagedSecretName, string(fpJSON), a.PayloadJSON, a.Status, a.CreatedAt, a.ExpiresAt)
	return err
}

func (s *PostgresStore) GetPendingApproval(ctx context.Context, approvalID string) (*PendingApproval, error) {
	return s.scanApprovalRow(s.pool.QueryRow(ctx, `
		SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
		       resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json::text,
		       staged_secret_name, secret_fingerprints_json::text, payload_json, status, created_at, expires_at, resolved_at, resolved_by
		FROM pending_approvals WHERE approval_id = $1
	`, approvalID))
}

func (s *PostgresStore) ListPendingApprovals(ctx context.Context, status string) ([]PendingApproval, error) {
	q := `SELECT approval_id, action_type, env, owner, repo, commit_sha, image_digest, target_revision,
	             resource_version, requested_by, reason, touches_migrations, risk_score, canary_steps_json::text,
	             staged_secret_name, secret_fingerprints_json::text, payload_json, status, created_at, expires_at, resolved_at, resolved_by
	      FROM pending_approvals`
	var args []any
	if status != "" && status != "all" {
		q += ` WHERE status = $1`
		args = append(args, status)
	}
	q += ` ORDER BY created_at DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PendingApproval
	for rows.Next() {
		a, err := s.scanApprovalRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

func (s *PostgresStore) ConsumeApproval(ctx context.Context, approvalID, operatorID, liveRV string) (*PendingApproval, error) {
	a, err := s.GetPendingApproval(ctx, approvalID)
	if err != nil {
		return nil, err
	}
	if a.Status != "pending" {
		return nil, ErrAlreadyConsumed
	}
	now := s.now()
	if now.After(a.ExpiresAt) {
		_, _ = s.pool.Exec(ctx, `UPDATE pending_approvals SET status = 'expired', resolved_at = $1 WHERE approval_id = $2`, now, approvalID)
		return nil, ErrApprovalExpired
	}
	if a.ResourceVersion != "" && liveRV != "" && a.ResourceVersion != liveRV {
		return nil, fmt.Errorf("%w: expected=%s live=%s", ErrStaleRV, a.ResourceVersion, liveRV)
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE pending_approvals SET status = 'approved', resolved_at = $1, resolved_by = $2
		WHERE approval_id = $3 AND status = 'pending'
	`, now, operatorID, approvalID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrAlreadyConsumed
	}
	a.Status = "approved"
	a.ResolvedAt = &now
	a.ResolvedBy = operatorID
	return a, nil
}

func (s *PostgresStore) RejectApproval(ctx context.Context, approvalID, operatorID, reason string) (*PendingApproval, error) {
	a, err := s.GetPendingApproval(ctx, approvalID)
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
	_, err = s.pool.Exec(ctx, `
		UPDATE pending_approvals SET status = 'rejected', reason = $1, resolved_at = $2, resolved_by = $3
		WHERE approval_id = $4 AND status = 'pending'
	`, a.Reason, now, operatorID, approvalID)
	if err != nil {
		return nil, err
	}
	a.Status = "rejected"
	a.ResolvedAt = &now
	a.ResolvedBy = operatorID
	return a, nil
}

func (s *PostgresStore) scanApprovalRow(r pgx.Row) (*PendingApproval, error) {
	var a PendingApproval
	var stepsStr, fpStr string
	if err := r.Scan(&a.ApprovalID, &a.ActionType, &a.Env, &a.Owner, &a.Repo, &a.CommitSHA, &a.ImageDigest, &a.TargetRevision,
		&a.ResourceVersion, &a.RequestedBy, &a.Reason, &a.TouchesMigrations, &a.RiskScore, &stepsStr,
		&a.StagedSecretName, &fpStr, &a.PayloadJSON, &a.Status, &a.CreatedAt, &a.ExpiresAt, &a.ResolvedAt, &a.ResolvedBy); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(stepsStr), &a.CanarySteps)
	_ = json.Unmarshal([]byte(fpStr), &a.SecretKeyFingerprints)
	return &a, nil
}

func (s *PostgresStore) AppendAuditLog(ctx context.Context, entry AuditEntry) error {
	ts := entry.Timestamp
	if ts.IsZero() {
		ts = s.now()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_log (timestamp, actor, action, env, owner, repo, outcome, trace_id, details)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, ts, entry.Actor, entry.Action, entry.Env, entry.Owner, entry.Repo, entry.Outcome, entry.TraceID, entry.Details)
	return err
}

func (s *PostgresStore) ListAuditLog(ctx context.Context, limit int) ([]AuditEntry, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, timestamp, actor, action, env, owner, repo, outcome, trace_id, details
		FROM audit_log ORDER BY id DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var e AuditEntry
		if err := rows.Scan(&e.ID, &e.Timestamp, &e.Actor, &e.Action, &e.Env, &e.Owner, &e.Repo, &e.Outcome, &e.TraceID, &e.Details); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *PostgresStore) UpsertIncident(ctx context.Context, inc Incident) error {
	if inc.CreatedAt.IsZero() {
		inc.CreatedAt = s.now()
	}
	victimsJSON, _ := json.Marshal(inc.CollapsedVictims)
	linksJSON, _ := json.Marshal(inc.SpanLinks)
	var fbParam any
	if inc.Feedback != nil {
		b, _ := json.Marshal(inc.Feedback)
		fbParam = string(b)
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO incidents (id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json, breaking_sha, fix_pr_index, chaos_scenario, span_links_json, mttd_seconds, mttr_seconds, feedback_json, created_at, resolved_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12, $13::jsonb, $14, $15, $16::jsonb, $17, $18)
		ON CONFLICT(id) DO UPDATE SET
			severity = EXCLUDED.severity,
			status = EXCLUDED.status,
			root_service = EXCLUDED.root_service,
			summary = EXCLUDED.summary,
			collapsed_victims_json = EXCLUDED.collapsed_victims_json,
			breaking_sha = EXCLUDED.breaking_sha,
			fix_pr_index = EXCLUDED.fix_pr_index,
			chaos_scenario = EXCLUDED.chaos_scenario,
			span_links_json = EXCLUDED.span_links_json,
			mttd_seconds = EXCLUDED.mttd_seconds,
			mttr_seconds = EXCLUDED.mttr_seconds,
			feedback_json = COALESCE(EXCLUDED.feedback_json, incidents.feedback_json),
			resolved_at = EXCLUDED.resolved_at
	`, inc.ID, inc.Env, inc.Owner, inc.Repo, inc.Severity, inc.Status, inc.RootService, inc.Summary, string(victimsJSON), inc.BreakingSHA, inc.FixPRIndex, inc.ChaosScenario, string(linksJSON), inc.MTTDSeconds, inc.MTTRSeconds, fbParam, inc.CreatedAt, inc.ResolvedAt)
	return err
}

func (s *PostgresStore) GetIncident(ctx context.Context, id string) (*Incident, error) {
	return s.scanIncidentRow(s.pool.QueryRow(ctx, `
		SELECT id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json::text, breaking_sha, fix_pr_index, chaos_scenario, span_links_json::text, mttd_seconds, mttr_seconds, COALESCE(feedback_json::text, ''), created_at, resolved_at
		FROM incidents WHERE id = $1
	`, id))
}

func (s *PostgresStore) ListIncidents(ctx context.Context, filter IncidentFilter) ([]Incident, error) {
	q := `SELECT id, env, owner, repo, severity, status, root_service, summary, collapsed_victims_json::text, breaking_sha, fix_pr_index, chaos_scenario, span_links_json::text, mttd_seconds, mttr_seconds, COALESCE(feedback_json::text, ''), created_at, resolved_at FROM incidents WHERE 1=1`
	var args []any
	idx := 1
	if filter.Status != "" && filter.Status != "all" {
		q += fmt.Sprintf(" AND status = $%d", idx)
		args = append(args, filter.Status)
		idx++
	}
	if filter.Env != "" && filter.Env != "all" {
		q += fmt.Sprintf(" AND env = $%d", idx)
		args = append(args, filter.Env)
		idx++
	}
	if filter.Repo != "" && filter.Repo != "all" {
		q += fmt.Sprintf(" AND repo = $%d", idx)
		args = append(args, filter.Repo)
		idx++
	}
	if filter.ChaosOnly {
		q += ` AND chaos_scenario != ''`
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", idx)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Incident
	for rows.Next() {
		inc, err := s.scanIncidentRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *inc)
	}
	return out, rows.Err()
}

func (s *PostgresStore) scanIncidentRow(r pgx.Row) (*Incident, error) {
	var inc Incident
	var victimsStr, linksStr, fbStr string
	if err := r.Scan(&inc.ID, &inc.Env, &inc.Owner, &inc.Repo, &inc.Severity, &inc.Status, &inc.RootService, &inc.Summary, &victimsStr, &inc.BreakingSHA, &inc.FixPRIndex, &inc.ChaosScenario, &linksStr, &inc.MTTDSeconds, &inc.MTTRSeconds, &fbStr, &inc.CreatedAt, &inc.ResolvedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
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
	return &inc, nil
}

func (s *PostgresStore) SavePostmortem(ctx context.Context, pm Postmortem) error {
	if pm.CreatedAt.IsZero() {
		pm.CreatedAt = s.now()
	}
	actionsJSON, _ := json.Marshal(pm.ActionItems)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO postmortems (id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json, fix_pr_index, mttr_seconds, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb, $11, $12, $13)
		ON CONFLICT(id) DO UPDATE SET
			title = EXCLUDED.title,
			root_cause = EXCLUDED.root_cause,
			timeline_md = EXCLUDED.timeline_md,
			action_items_json = EXCLUDED.action_items_json,
			fix_pr_index = EXCLUDED.fix_pr_index,
			mttr_seconds = EXCLUDED.mttr_seconds
	`, pm.ID, pm.IncidentID, pm.Env, pm.Owner, pm.Repo, pm.Title, pm.RootCause, pm.BreakingSHA, pm.TimelineMD, string(actionsJSON), pm.FixPRIndex, pm.MTTRSeconds, pm.CreatedAt)
	return err
}

func (s *PostgresStore) GetPostmortem(ctx context.Context, id string) (*Postmortem, error) {
	var pm Postmortem
	var actionsStr string
	err := s.pool.QueryRow(ctx, `
		SELECT id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json::text, fix_pr_index, mttr_seconds, created_at
		FROM postmortems WHERE id = $1
	`, id).Scan(&pm.ID, &pm.IncidentID, &pm.Env, &pm.Owner, &pm.Repo, &pm.Title, &pm.RootCause, &pm.BreakingSHA, &pm.TimelineMD, &actionsStr, &pm.FixPRIndex, &pm.MTTRSeconds, &pm.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	_ = json.Unmarshal([]byte(actionsStr), &pm.ActionItems)
	return &pm, nil
}

func (s *PostgresStore) ListPostmortems(ctx context.Context, env, repo string, limit int) ([]Postmortem, error) {
	if limit <= 0 {
		limit = 100
	}
	q := `SELECT id, incident_id, env, owner, repo, title, root_cause, breaking_sha, timeline_md, action_items_json::text, fix_pr_index, mttr_seconds, created_at FROM postmortems WHERE 1=1`
	var args []any
	idx := 1
	if env != "" && env != "all" {
		q += fmt.Sprintf(" AND env = $%d", idx)
		args = append(args, env)
		idx++
	}
	if repo != "" && repo != "all" {
		q += fmt.Sprintf(" AND repo = $%d", idx)
		args = append(args, repo)
		idx++
	}
	q += fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", idx)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Postmortem
	for rows.Next() {
		var pm Postmortem
		var actionsStr string
		if err := rows.Scan(&pm.ID, &pm.IncidentID, &pm.Env, &pm.Owner, &pm.Repo, &pm.Title, &pm.RootCause, &pm.BreakingSHA, &pm.TimelineMD, &actionsStr, &pm.FixPRIndex, &pm.MTTRSeconds, &pm.CreatedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(actionsStr), &pm.ActionItems)
		out = append(out, pm)
	}
	return out, rows.Err()
}

func (s *PostgresStore) RecordLLMSpend(ctx context.Context, rec LLMSpendRecord) error {
	if rec.RecordedAt.IsZero() {
		rec.RecordedAt = s.now()
	}
	if rec.DayYYYYMMDD == "" {
		rec.DayYYYYMMDD = rec.RecordedAt.UTC().Format("2006-01-02")
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO llm_spend (provider, model, env, day_yyyymmdd, prompt_tokens, completion_tokens, cost_usd, trace_id, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
	`, rec.Provider, rec.Model, rec.Env, rec.DayYYYYMMDD, rec.PromptTokens, rec.CompletionTokens, rec.CostUSD, rec.TraceID, rec.RecordedAt)
	return err
}

func (s *PostgresStore) GetDailySpendUSD(ctx context.Context, provider, yyyyMMDD string) (float64, error) {
	var total float64
	err := s.pool.QueryRow(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0)::double precision FROM llm_spend WHERE provider = $1 AND day_yyyymmdd = $2
	`, provider, yyyyMMDD).Scan(&total)
	return total, err
}

func (s *PostgresStore) SaveEvalRun(ctx context.Context, run EvalRun) error {
	if run.CreatedAt.IsZero() {
		run.CreatedAt = s.now()
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO eval_runs (run_id, scenario, env, provider, model, ground_truth, predicted, accurate, false_positive, mttd_seconds, mttr_seconds, tool_calls, llm_turns, total_tokens, cost_usd, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		ON CONFLICT(run_id) DO UPDATE SET
			predicted = EXCLUDED.predicted,
			accurate = EXCLUDED.accurate,
			false_positive = EXCLUDED.false_positive,
			mttd_seconds = EXCLUDED.mttd_seconds,
			mttr_seconds = EXCLUDED.mttr_seconds,
			tool_calls = EXCLUDED.tool_calls,
			llm_turns = EXCLUDED.llm_turns,
			total_tokens = EXCLUDED.total_tokens,
			cost_usd = EXCLUDED.cost_usd
	`, run.RunID, run.Scenario, run.Env, run.Provider, run.Model, run.GroundTruth, run.Predicted, run.Accurate, run.FalsePositive, run.MTTDSeconds, run.MTTRSeconds, run.ToolCalls, run.LLMTurns, run.TotalTokens, run.CostUSD, run.CreatedAt)
	return err
}

func (s *PostgresStore) ListEvalRuns(ctx context.Context, limit int) ([]EvalRun, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.pool.Query(ctx, `
		SELECT run_id, scenario, env, provider, model, ground_truth, predicted, accurate, false_positive, mttd_seconds, mttr_seconds, tool_calls, llm_turns, total_tokens, cost_usd, created_at
		FROM eval_runs ORDER BY created_at DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []EvalRun
	for rows.Next() {
		var r EvalRun
		if err := rows.Scan(&r.RunID, &r.Scenario, &r.Env, &r.Provider, &r.Model, &r.GroundTruth, &r.Predicted, &r.Accurate, &r.FalsePositive, &r.MTTDSeconds, &r.MTTRSeconds, &r.ToolCalls, &r.LLMTurns, &r.TotalTokens, &r.CostUSD, &r.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) IndexDocument(ctx context.Context, doc MemoryDocument, embedding []float32) error {
	if doc.CreatedAt.IsZero() {
		doc.CreatedAt = s.now()
	}
	if len(embedding) == 0 {
		embedding = DeterministicEmbedding(doc.Title+" "+doc.Content+" "+doc.Service, DefaultEmbeddingDims)
	}
	metaJSON, _ := json.Marshal(doc.Metadata)
	vec := pgvector.NewVector(embedding)
	_, err := s.pool.Exec(ctx, `
		INSERT INTO memory_entries (id, kind, title, content, service, metadata_json, embedding, created_at)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7, $8)
		ON CONFLICT(id) DO UPDATE SET
			kind = EXCLUDED.kind,
			title = EXCLUDED.title,
			content = EXCLUDED.content,
			service = EXCLUDED.service,
			metadata_json = EXCLUDED.metadata_json,
			embedding = EXCLUDED.embedding
	`, doc.ID, doc.Kind, doc.Title, doc.Content, doc.Service, string(metaJSON), vec, doc.CreatedAt)
	return err
}

func (s *PostgresStore) HybridSearch(ctx context.Context, query string, queryEmbedding []float32, topK int) ([]MemoryHit, error) {
	if topK <= 0 {
		topK = 5
	}
	if len(queryEmbedding) == 0 {
		queryEmbedding = DeterministicEmbedding(query, DefaultEmbeddingDims)
	}
	vec := pgvector.NewVector(queryEmbedding)
	rows, err := s.pool.Query(ctx, BuildPostgresHybridRRFQuery(DefaultRRFK), query, vec, topK*4, topK)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []MemoryHit
	for rows.Next() {
		var h MemoryHit
		var metaStr string
		if err := rows.Scan(&h.Document.ID, &h.Document.Kind, &h.Document.Title, &h.Document.Content, &h.Document.Service, &metaStr, &h.Document.CreatedAt,
			&h.BM25Rank, &h.VectorRank, &h.VectorScore, &h.RRFScore); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(metaStr), &h.Document.Metadata)
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *PostgresStore) RecordRCAFeedback(ctx context.Context, incidentID string, accurate bool, actualRootService, correctionNote, operatorID string) error {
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
	_, err := s.pool.Exec(ctx, `
		INSERT INTO rca_feedback (incident_id, accurate, verdict, actual_root_service, correction_note, operator_id, recorded_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, incidentID, accurate, verdict, actualRootService, correctionNote, operatorID, now)
	if err != nil {
		return err
	}
	fbJSON, _ := json.Marshal(fb)
	_, _ = s.pool.Exec(ctx, `UPDATE incidents SET feedback_json = $1::jsonb WHERE id = $2`, string(fbJSON), incidentID)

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
	return s.IndexDocument(ctx, doc, DeterministicEmbedding(doc.Title+" "+doc.Content, DefaultEmbeddingDims))
}

func (s *PostgresStore) ListRCAFeedback(ctx context.Context, incidentID string) ([]RCAFeedback, error) {
	q := `SELECT incident_id, accurate, verdict, actual_root_service, correction_note, operator_id, recorded_at FROM rca_feedback`
	var args []any
	if incidentID != "" {
		q += ` WHERE incident_id = $1`
		args = append(args, incidentID)
	}
	q += ` ORDER BY id DESC`
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RCAFeedback
	for rows.Next() {
		var f RCAFeedback
		if err := rows.Scan(&f.IncidentID, &f.Accurate, &f.Verdict, &f.ActualRootService, &f.CorrectionNote, &f.OperatorID, &f.RecordedAt); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

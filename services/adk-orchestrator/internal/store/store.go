// Package store defines the dual-driver (SQLite WAL+FTS5 & PostgreSQL 17+pgvector)
// Store and MemoryStore contracts for adk-orchestrator (01 §4.6).
package store

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"time"
)

// Canonical Hybrid BM25 + Vector Reciprocal Rank Fusion constant (01 §4.6).
const (
	DefaultRRFK          = 60
	DefaultEmbeddingDims = 128
)

// Sentinel errors shared identically by SQLite and PostgreSQL drivers.
var (
	ErrNotFound          = errors.New("store: record not found")
	ErrAlreadyConsumed   = errors.New("store: approval already consumed or resolved")
	ErrApprovalExpired   = errors.New("store: approval TTL expired")
	ErrStaleRV           = errors.New("store: resourceVersion mismatch")
	ErrUnsupportedDriver = errors.New("store: unsupported storage driver")
)

// RepoState represents the Blank Repo Lifecycle State Machine (01 §4.8).
type RepoState string

const (
	RepoStateBlank      RepoState = "blank"
	RepoStateConfigured RepoState = "configured"
	RepoStateActive     RepoState = "active"
	RepoStateDetached   RepoState = "detached"
	RepoStateDeleting   RepoState = "deleting"
)

// ManagedRepo stores metadata and lifecycle state for an onboarded Gitea repository.
type ManagedRepo struct {
	Owner          string    `json:"owner"`
	Repo           string    `json:"repo"`
	Description    string    `json:"description,omitempty"`
	Language       string    `json:"language,omitempty"`
	DefaultBranch  string    `json:"default_branch"`
	State          RepoState `json:"state"`
	InitMode       string    `json:"init_mode,omitempty"`
	WebhookID      int64     `json:"webhook_id,omitempty"`
	GiteaURL       string    `json:"gitea_url,omitempty"`
	VSCodeURL      string    `json:"vscode_url,omitempty"`
	MigrationPaths []string  `json:"migration_paths,omitempty"`
	RollbackPolicy string    `json:"rollback_policy,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// DeploymentRecord captures a persisted deployment event for DORA/SLO/audit reporting.
type DeploymentRecord struct {
	ID                  string    `json:"id"`
	Env                 string    `json:"env"`
	Owner               string    `json:"owner"`
	Repo                string    `json:"repo"`
	CommitSHA           string    `json:"commit_sha"`
	ImageDigest         string    `json:"image_digest"`
	Revision            int64     `json:"revision"`
	Status              string    `json:"status"` // "pending" | "rolling" | "succeeded" | "failed" | "rolled_back"
	CosignVerified      bool      `json:"cosign_verified"`
	TrivyCritical       int       `json:"trivy_critical"`
	RiskScore           int       `json:"risk_score"`
	NonAutoRollbackable bool      `json:"non_auto_rollbackable"`
	LeadTimeSeconds     int64     `json:"lead_time_seconds"`
	OperatorID          string    `json:"operator_id,omitempty"`
	TraceID             string    `json:"trace_id,omitempty"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// RolloutCheckpoint persists progressive Gateway API canary state across pod failovers.
type RolloutCheckpoint struct {
	CanaryID         string    `json:"canary_id"`
	Env              string    `json:"env"`
	Owner            string    `json:"owner"`
	Repo             string    `json:"repo"`
	CommitSHA        string    `json:"commit_sha"`
	ImageDigest      string    `json:"image_digest"`
	RiskScore        int       `json:"risk_score"`
	Steps            []int32   `json:"steps"`
	CurrentStepIndex int       `json:"current_step_index"`
	StableWeight     int32     `json:"stable_weight"`
	CanaryWeight     int32     `json:"canary_weight"`
	Status           string    `json:"status"` // "running" | "paused_hitl" | "completed" | "aborted" | "failed"
	FencingToken     uint64    `json:"fencing_token"`
	LastError        string    `json:"last_error,omitempty"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// SyncTrain persists cross-repo A2A contract sync train state.
type SyncTrain struct {
	TrainID          string            `json:"train_id"`
	RootOwner        string            `json:"root_owner"`
	RootRepo         string            `json:"root_repo"`
	RootPRNumber     int64             `json:"root_pr_number"`
	Status           string            `json:"status"` // "pending" | "ready" | "running" | "hitl_pending" | "completed" | "rolled_back"
	TopologicalOrder []string          `json:"topological_order"`
	LinkedPRs        map[string]int64  `json:"linked_prs,omitempty"`
	ApprovalID       string            `json:"approval_id,omitempty"`
	Summary          string            `json:"summary,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
}

// SecretKeyFingerprint holds ONLY key name + truncated SHA-256 fingerprint (never plaintext).
type SecretKeyFingerprint struct {
	Key          string `json:"key"`
	SHA256Prefix string `json:"sha256_prefix"`
}

// PendingApproval represents a prod/migration HITL approval request (15m TTL, optimistic RV).
// Plaintext secrets are NEVER stored in PendingApproval — only StagedSecretName + fingerprints!
type PendingApproval struct {
	ApprovalID            string                 `json:"approval_id"`
	ActionType            string                 `json:"action_type"` // "promote" | "rollback" | "scale" | "drift_reconcile" | "secret_write" | "secret_delete" | "config_write" | "teardown" | "canary_abort" | "sync_train_promote" | "live_ops"
	Env                   string                 `json:"env"`
	Owner                 string                 `json:"owner"`
	Repo                  string                 `json:"repo"`
	CommitSHA             string                 `json:"commit_sha,omitempty"`
	ImageDigest           string                 `json:"image_digest,omitempty"`
	TargetRevision        int64                  `json:"target_revision,omitempty"`
	ResourceVersion       string                 `json:"resource_version"`
	RequestedBy           string                 `json:"requested_by"`
	Reason                string                 `json:"reason"`
	TouchesMigrations     bool                   `json:"touches_migrations"`
	RiskScore             int                    `json:"risk_score"`
	CanarySteps           []int32                `json:"canary_steps,omitempty"`
	StagedSecretName      string                 `json:"staged_secret_name,omitempty"`
	SecretKeyFingerprints []SecretKeyFingerprint `json:"secret_key_fingerprints,omitempty"`
	PayloadJSON           string                 `json:"payload_json,omitempty"`
	Status                string                 `json:"status"` // "pending" | "approved" | "rejected" | "expired"
	CreatedAt             time.Time              `json:"created_at"`
	ExpiresAt             time.Time              `json:"expires_at"`
	ResolvedAt            *time.Time             `json:"resolved_at,omitempty"`
	ResolvedBy            string                 `json:"resolved_by,omitempty"`
}

// AuditEntry is an immutable audit trail record.
type AuditEntry struct {
	ID         int64     `json:"id"`
	Timestamp  time.Time `json:"timestamp"`
	Actor      string    `json:"actor"`
	Action     string    `json:"action"`
	Env        string    `json:"env,omitempty"`
	Owner      string    `json:"owner,omitempty"`
	Repo       string    `json:"repo,omitempty"`
	Outcome    string    `json:"outcome"`
	TraceID    string    `json:"trace_id,omitempty"`
	Details    string    `json:"details,omitempty"`
}

// RCAFeedback captures human SRE accuracy feedback on an incident RCA.
type RCAFeedback struct {
	IncidentID        string    `json:"incident_id"`
	Accurate          bool      `json:"accurate"`
	Verdict           string    `json:"verdict"` // "accurate" | "wrong"
	ActualRootService string    `json:"actual_root_service,omitempty"`
	CorrectionNote    string    `json:"correction_note,omitempty"`
	OperatorID        string    `json:"operator_id"`
	RecordedAt        time.Time `json:"recorded_at"`
}

// Incident persists a causal root incident with collapsed downstream victims.
type Incident struct {
	ID               string            `json:"id"`
	Env              string            `json:"env"`
	Owner            string            `json:"owner"`
	Repo             string            `json:"repo"`
	Severity         string            `json:"severity"` // "critical" | "warning" | "info"
	Status           string            `json:"status"`   // "open" | "mitigated" | "resolved"
	RootService      string            `json:"root_service"`
	Summary          string            `json:"summary"`
	CollapsedVictims []string          `json:"collapsed_victims,omitempty"`
	BreakingSHA      string            `json:"breaking_sha,omitempty"`
	FixPRIndex       int64             `json:"fix_pr_index,omitempty"`
	ChaosScenario    string            `json:"chaos_scenario,omitempty"`
	SpanLinks        map[string]string `json:"span_links,omitempty"`
	MTTDSeconds      int64             `json:"mttd_seconds"`
	MTTRSeconds      int64             `json:"mttr_seconds"`
	Feedback         *RCAFeedback      `json:"feedback,omitempty"`
	CreatedAt        time.Time         `json:"created_at"`
	ResolvedAt       *time.Time        `json:"resolved_at,omitempty"`
}

// IncidentFilter filters ListIncidents queries.
type IncidentFilter struct {
	Status    string
	Env       string
	Repo      string
	ChaosOnly bool
	Limit     int
}

// Postmortem persists a deterministic incident postmortem for `/reports/postmortems`.
type Postmortem struct {
	ID            string    `json:"id"`
	IncidentID    string    `json:"incident_id"`
	Env           string    `json:"env"`
	Owner         string    `json:"owner"`
	Repo          string    `json:"repo"`
	Title         string    `json:"title"`
	RootCause     string    `json:"root_cause"`
	BreakingSHA   string    `json:"breaking_sha,omitempty"`
	TimelineMD    string    `json:"timeline_md"`
	ActionItems   []string  `json:"action_items,omitempty"`
	FixPRIndex    int64     `json:"fix_pr_index,omitempty"`
	MTTRSeconds   int64     `json:"mttr_seconds"`
	CreatedAt     time.Time `json:"created_at"`
}

// LLMSpendRecord records token & USD spend for daily circuit-breaker accounting.
type LLMSpendRecord struct {
	ID               int64     `json:"id"`
	Provider         string    `json:"provider"` // "lm_studio" | "gemini"
	Model            string    `json:"model"`
	Env              string    `json:"env"`
	DayYYYYMMDD      string    `json:"day_yyyymmdd"`
	PromptTokens     int64     `json:"prompt_tokens"`
	CompletionTokens int64     `json:"completion_tokens"`
	CostUSD          float64   `json:"cost_usd"`
	TraceID          string    `json:"trace_id,omitempty"`
	RecordedAt       time.Time `json:"recorded_at"`
}

// EvalRun stores a side-by-side LLM evaluation run (LM Studio Qwen 4 vs Google Gemini).
type EvalRun struct {
	RunID         string    `json:"run_id"`
	Scenario      string    `json:"scenario"`
	Env           string    `json:"env"`
	Provider      string    `json:"provider"` // "lm_studio_qwen4" | "gemini"
	Model         string    `json:"model"`
	GroundTruth   string    `json:"ground_truth"`
	Predicted     string    `json:"predicted"`
	Accurate      bool      `json:"accurate"`
	FalsePositive bool      `json:"false_positive"`
	MTTDSeconds   float64   `json:"mttd_seconds"`
	MTTRSeconds   float64   `json:"mttr_seconds"`
	ToolCalls     int       `json:"tool_calls"`
	LLMTurns      int       `json:"llm_turns"`
	TotalTokens   int64     `json:"total_tokens"`
	CostUSD       float64   `json:"cost_usd"`
	CreatedAt     time.Time `json:"created_at"`
}

// MemoryDocument is a runbook, postmortem, or RCA correction entry indexed for Hybrid RAG.
type MemoryDocument struct {
	ID        string            `json:"id"`
	Kind      string            `json:"kind"` // "runbook" | "postmortem" | "rca_feedback"
	Title     string            `json:"title"`
	Content   string            `json:"content"`
	Service   string            `json:"service,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
}

// MemoryHit is a ranked result returned by HybridSearch (BM25 + Vector RRF k=60).
type MemoryHit struct {
	Document    MemoryDocument `json:"document"`
	BM25Rank    int            `json:"bm25_rank,omitempty"`
	VectorRank  int            `json:"vector_rank,omitempty"`
	VectorScore float64        `json:"vector_score,omitempty"`
	RRFScore    float64        `json:"rrf_score"`
}

// Store defines the canonical control-plane persistence contract (01 §4.6).
type Store interface {
	// Managed Repos & Lifecycle
	UpsertRepo(ctx context.Context, r ManagedRepo) error
	GetRepo(ctx context.Context, owner, repo string) (*ManagedRepo, error)
	ListRepos(ctx context.Context) ([]ManagedRepo, error)
	UpdateRepoState(ctx context.Context, owner, repo string, state RepoState) error

	// Deployments
	SaveDeployment(ctx context.Context, d DeploymentRecord) error
	ListDeployments(ctx context.Context, env, owner, repo string, limit int) ([]DeploymentRecord, error)

	// Checkpointed Rollouts / Canaries & A2A Sync Trains
	SaveRolloutCheckpoint(ctx context.Context, cp RolloutCheckpoint) error
	GetActiveRollout(ctx context.Context, env, owner, repo string) (*RolloutCheckpoint, error)
	GetRolloutByID(ctx context.Context, canaryID string) (*RolloutCheckpoint, error)
	ListActiveRollouts(ctx context.Context) ([]RolloutCheckpoint, error)
	SaveSyncTrain(ctx context.Context, train SyncTrain) error
	GetSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error)
	ListSyncTrains(ctx context.Context) ([]SyncTrain, error)

	// HITL Approvals & Immutable Audit Trail
	CreatePendingApproval(ctx context.Context, a PendingApproval) error
	GetPendingApproval(ctx context.Context, approvalID string) (*PendingApproval, error)
	ListPendingApprovals(ctx context.Context, status string) ([]PendingApproval, error)
	ConsumeApproval(ctx context.Context, approvalID, operatorID, liveRV string) (*PendingApproval, error)
	RejectApproval(ctx context.Context, approvalID, operatorID, reason string) (*PendingApproval, error)
	AppendAuditLog(ctx context.Context, entry AuditEntry) error
	ListAuditLog(ctx context.Context, limit int) ([]AuditEntry, error)

	// Incidents, Postmortems, Spend Tracking & Eval Runs
	UpsertIncident(ctx context.Context, inc Incident) error
	GetIncident(ctx context.Context, id string) (*Incident, error)
	ListIncidents(ctx context.Context, filter IncidentFilter) ([]Incident, error)
	SavePostmortem(ctx context.Context, pm Postmortem) error
	GetPostmortem(ctx context.Context, id string) (*Postmortem, error)
	ListPostmortems(ctx context.Context, env, repo string, limit int) ([]Postmortem, error)
	RecordLLMSpend(ctx context.Context, rec LLMSpendRecord) error
	GetDailySpendUSD(ctx context.Context, provider, yyyyMMDD string) (float64, error)
	SaveEvalRun(ctx context.Context, run EvalRun) error
	ListEvalRuns(ctx context.Context, limit int) ([]EvalRun, error)

	Close() error
}

// MemoryStore provides Hybrid BM25 + Vector Cosine RRF (k=60) RAG over runbooks,
// postmortems, and human RCA feedback (01 §4.6).
type MemoryStore interface {
	IndexDocument(ctx context.Context, doc MemoryDocument, embedding []float32) error
	HybridSearch(ctx context.Context, query string, queryEmbedding []float32, topK int) ([]MemoryHit, error)
	RecordRCAFeedback(ctx context.Context, incidentID string, accurate bool, actualRootService, correctionNote, operatorID string) error
	ListRCAFeedback(ctx context.Context, incidentID string) ([]RCAFeedback, error)
}

// FullStore combines Store and MemoryStore across SQLite and PostgreSQL drivers.
type FullStore interface {
	Store
	MemoryStore
	Driver() string
}

// OpenConfig selects and configures the storage driver.
type OpenConfig struct {
	Driver      string // "sqlite" | "postgres"
	SQLitePath  string
	PostgresDSN string
}

// Open opens either the SQLite WAL+FTS5 or PostgreSQL 17+pgvector driver.
func Open(ctx context.Context, cfg OpenConfig) (FullStore, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Driver)) {
	case "", "sqlite":
		path := cfg.SQLitePath
		if path == "" {
			path = ":memory:"
		}
		return OpenSQLite(ctx, path)
	case "postgres", "postgresql":
		return OpenPostgres(ctx, cfg.PostgresDSN)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedDriver, cfg.Driver)
	}
}

// CosineSimilarity computes cosine similarity between two Float32 vectors in [-1, 1].
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// DeterministicEmbedding creates a deterministic normalized bag-of-tokens Float32
// embedding of dimension dims (default 128) for offline / deterministic RAG parity.
func DeterministicEmbedding(text string, dims int) []float32 {
	if dims <= 0 {
		dims = DefaultEmbeddingDims
	}
	vec := make([]float32, dims)
	tokens := tokenize(text)
	if len(tokens) == 0 {
		return vec
	}
	for _, tok := range tokens {
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		idx := int(h.Sum32()) % dims
		vec[idx] += 1.0
	}
	var norm float64
	for _, v := range vec {
		norm += float64(v * v)
	}
	if norm > 0 {
		inv := float32(1.0 / math.Sqrt(norm))
		for i := range vec {
			vec[i] *= inv
		}
	}
	return vec
}

func tokenize(s string) []string {
	s = strings.ToLower(s)
	return strings.FieldsFunc(s, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-')
	})
}

type rrfResult struct {
	id          string
	bm25Rank    int
	vectorRank  int
	vectorScore float64
	rrfScore    float64
}

// fuseRRF computes Reciprocal Rank Fusion: score = sum(1 / (k + rank_i)) with k=60.
func fuseRRF(bm25Order []string, vecOrder []string, vecScores map[string]float64, k int) []rrfResult {
	if k <= 0 {
		k = DefaultRRFK
	}
	byID := make(map[string]*rrfResult)
	for i, id := range bm25Order {
		rank := i + 1
		r := byID[id]
		if r == nil {
			r = &rrfResult{id: id}
			byID[id] = r
		}
		r.bm25Rank = rank
		r.rrfScore += 1.0 / float64(k+rank)
	}
	for i, id := range vecOrder {
		rank := i + 1
		r := byID[id]
		if r == nil {
			r = &rrfResult{id: id}
			byID[id] = r
		}
		r.vectorRank = rank
		r.vectorScore = vecScores[id]
		r.rrfScore += 1.0 / float64(k+rank)
	}
	out := make([]rrfResult, 0, len(byID))
	for _, r := range byID {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if math.Abs(out[i].rrfScore-out[j].rrfScore) > 1e-12 {
			return out[i].rrfScore > out[j].rrfScore
		}
		return out[i].id < out[j].id
	})
	return out
}

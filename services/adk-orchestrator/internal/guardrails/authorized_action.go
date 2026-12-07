// Package guardrails implements non-forgeable AuthorizedAction tokens,
// pre-CD Cosign + Trivy verification, DB migration rollback locks,
// rollback cooldown & oscillation circuit breakers, and the locked Phase 6
// PolicyEngine interface (01 §4.2, §4.5, §5.2).
package guardrails

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
)

// Default guardrail policy parameters.
const (
	MaxHITLApprovalTTL     = 15 * time.Minute
	DefaultCooldownWindow  = 10 * time.Minute
	DefaultFastBurnThresh  = 14.4
	OscillationHistorySize = 4
)

// DefaultMigrationGlobs matches SQL/ORM schema migration files (01 §4.5).
var DefaultMigrationGlobs = []string{
	"migrations/*.sql",
	"migrations/**/*.sql",
	"db/migrate/*",
	"db/migrate/**",
}

// Sentinel errors mapped directly to canonical API error codes.
var (
	ErrProdRequiresHITL         = errors.New("guardrails: prod mutations require authenticated HITL approval")
	ErrMigrationConfirmRequired = errors.New("guardrails: commit touches DB migrations and requires confirm_migration_risk=true")
	ErrUncorroboratedAction     = errors.New("guardrails: autonomous rollback requires deterministic non-LLM corroboration signal")
	ErrApprovalExpired          = errors.New("guardrails: HITL approval TTL (15m) expired")
	ErrStaleResourceVersion     = errors.New("guardrails: live resourceVersion mismatch")
	ErrInvalidOperatorAuth      = errors.New("guardrails: valid Bearer auth and X-Operator-ID are required")
	ErrRollbackCooldownActive   = errors.New("guardrails: rollback cooldown (10m) or oscillation circuit breaker active")
	ErrInvalidActionToken       = errors.New("guardrails: AuthorizedAction token is missing, forged, or expired")
)

// AuthorizedAction is structurally non-forgeable outside package guardrails:
// all fields (including the cryptographic seal) are unexported and zero-value
// structs are rejected by Valid() and ExecuteVerifiedRollback.
type AuthorizedAction struct {
	seal            string
	id              string
	env             string
	owner           string
	repo            string
	actionType      string
	targetRevision  int64
	commitSHA       string
	fencingToken    uint64
	operatorID      string // empty only for corroborated autonomous dev/stage actions
	corroboratedBy  string // "k8s_crashloop" | "vm_slo_burn" | "synthetic_down" | "hitl_approved"
	issuedAt        time.Time
	expiresAt       time.Time
	resourceVersion string
}

// Valid reports whether the AuthorizedAction was genuinely minted by guardrails and is unexpired.
func (a AuthorizedAction) Valid() bool {
	return a.ValidAt(time.Now().UTC())
}

// ValidAt checks token validity at a specific point in time (useful for deterministic tests).
func (a AuthorizedAction) ValidAt(now time.Time) bool {
	return a.seal != "" && a.id != "" && !a.expiresAt.IsZero() && now.Before(a.expiresAt)
}

// Accessor methods (read-only) for audit logging and execution verification.
func (a AuthorizedAction) ID() string              { return a.id }
func (a AuthorizedAction) Env() string             { return a.env }
func (a AuthorizedAction) Owner() string           { return a.owner }
func (a AuthorizedAction) Repo() string            { return a.repo }
func (a AuthorizedAction) ActionType() string      { return a.actionType }
func (a AuthorizedAction) TargetRevision() int64   { return a.targetRevision }
func (a AuthorizedAction) CommitSHA() string       { return a.commitSHA }
func (a AuthorizedAction) FencingToken() uint64    { return a.fencingToken }
func (a AuthorizedAction) OperatorID() string      { return a.operatorID }
func (a AuthorizedAction) CorroboratedBy() string  { return a.corroboratedBy }
func (a AuthorizedAction) ResourceVersion() string { return a.resourceVersion }
func (a AuthorizedAction) ExpiresAt() time.Time    { return a.expiresAt }

// CorroborationEvidence holds deterministic non-LLM signals and release metadata.
type CorroborationEvidence struct {
	Env                string
	Owner              string
	Repo               string
	ActionType         string // "rollback" | "promote" | "scale" | "drift_reconcile" | "secret_write" | "teardown"
	TargetRevision     int64
	CommitSHA          string
	FencingToken       uint64
	K8sCrashLoopCount  int
	SLOBurnRate5m      float64 // fast burn >= 14.4x
	SyntheticProbeDown bool
	TouchesMigrations  bool
	ConfirmMigration   bool
	LiveResourceVer    string
}

// HITLApproval holds authenticated human operator approval evidence.
type HITLApproval struct {
	ApprovalID         string
	OperatorID         string // verified X-Operator-ID paired with valid Bearer token
	BearerVerified     bool
	ApprovedAt         time.Time
	ExpiresAt          time.Time // max 15m TTL
	ResourceVersion    string    // must match live K8s Deployment resourceVersion
	ConfirmMigration   bool
}

// AuthorizationRequest unifies autonomous (dev/stage) and HITL (prod/migration) authorization.
type AuthorizationRequest struct {
	Evidence CorroborationEvidence
	HITL     *HITLApproval
	Now      time.Time
}

// Authorize is the single sanctioned entry point for minting a non-forgeable AuthorizedAction.
//   - prod mutations ALWAYS require a valid HITLApproval (autonomous prod actions are structurally impossible).
//   - Commits touching migrations/*.sql or db/migrate/* ALWAYS disable auto-rollback (even in stage)
//     and require confirm_migration_risk=true (ErrMigrationConfirmRequired -> 409).
//   - Autonomous dev/stage rollbacks require at least one deterministic non-LLM corroboration signal.
func Authorize(ctx context.Context, req AuthorizationRequest) (AuthorizedAction, error) {
	if ctx != nil && ctx.Err() != nil {
		return AuthorizedAction{}, ctx.Err()
	}
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if req.HITL != nil {
		return MintHITLAction(ctx, *req.HITL, req.Evidence, now)
	}
	return MintAutonomousRollback(ctx, req.Evidence, now)
}

// MintAutonomousRollback mints a corroborated token ONLY for non-prod, non-migration targets.
func MintAutonomousRollback(ctx context.Context, ev CorroborationEvidence, now time.Time) (AuthorizedAction, error) {
	if ctx != nil && ctx.Err() != nil {
		return AuthorizedAction{}, ctx.Err()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	env := strings.ToLower(strings.TrimSpace(ev.Env))
	if env == "prod" {
		return AuthorizedAction{}, ErrProdRequiresHITL
	}
	if ev.TouchesMigrations {
		return AuthorizedAction{}, ErrMigrationConfirmRequired
	}
	corroboratedBy := ""
	switch {
	case ev.K8sCrashLoopCount > 0:
		corroboratedBy = "k8s_crashloop"
	case ev.SLOBurnRate5m >= DefaultFastBurnThresh:
		corroboratedBy = "vm_slo_burn"
	case ev.SyntheticProbeDown:
		corroboratedBy = "synthetic_down"
	default:
		return AuthorizedAction{}, ErrUncorroboratedAction
	}

	return buildSealedAction(ev, "", corroboratedBy, now, now.Add(5*time.Minute)), nil
}

// MintHITLAction validates Bearer auth + X-Operator-ID, 15m TTL, live resourceVersion,
// and DB migration risk confirmation before minting a sealed AuthorizedAction.
func MintHITLAction(ctx context.Context, approval HITLApproval, ev CorroborationEvidence, now time.Time) (AuthorizedAction, error) {
	if ctx != nil && ctx.Err() != nil {
		return AuthorizedAction{}, ctx.Err()
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if !approval.BearerVerified || strings.TrimSpace(approval.OperatorID) == "" {
		return AuthorizedAction{}, ErrInvalidOperatorAuth
	}
	if approval.ExpiresAt.IsZero() || now.After(approval.ExpiresAt) {
		return AuthorizedAction{}, ErrApprovalExpired
	}
	if !approval.ApprovedAt.IsZero() && approval.ExpiresAt.Sub(approval.ApprovedAt) > MaxHITLApprovalTTL+time.Second {
		return AuthorizedAction{}, fmt.Errorf("%w: TTL exceeds 15m", ErrApprovalExpired)
	}
	if approval.ResourceVersion != "" && ev.LiveResourceVer != "" && approval.ResourceVersion != ev.LiveResourceVer {
		return AuthorizedAction{}, fmt.Errorf("%w: expected=%s live=%s", ErrStaleResourceVersion, approval.ResourceVersion, ev.LiveResourceVer)
	}
	if ev.TouchesMigrations && !approval.ConfirmMigration && !ev.ConfirmMigration {
		return AuthorizedAction{}, ErrMigrationConfirmRequired
	}

	exp := approval.ExpiresAt
	if exp.After(now.Add(MaxHITLApprovalTTL)) {
		exp = now.Add(MaxHITLApprovalTTL)
	}
	return buildSealedAction(ev, approval.OperatorID, "hitl_approved", now, exp), nil
}

func buildSealedAction(ev CorroborationEvidence, operatorID, corroboratedBy string, issuedAt, expiresAt time.Time) AuthorizedAction {
	actionType := ev.ActionType
	if actionType == "" {
		actionType = "rollback"
	}
	return AuthorizedAction{
		seal:            randomHex(16),
		id:              "ACT-" + randomHex(8),
		env:             strings.ToLower(strings.TrimSpace(ev.Env)),
		owner:           strings.TrimSpace(ev.Owner),
		repo:            strings.TrimSpace(ev.Repo),
		actionType:      actionType,
		targetRevision:  ev.TargetRevision,
		commitSHA:       ev.CommitSHA,
		fencingToken:    ev.FencingToken,
		operatorID:      operatorID,
		corroboratedBy:  corroboratedBy,
		issuedAt:        issuedAt.UTC(),
		expiresAt:       expiresAt.UTC(),
		resourceVersion: ev.LiveResourceVer,
	}
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// TouchesMigrationPaths checks whether any changed file path matches DB migration globs
// (migrations/*.sql, db/migrate/*, or custom .aiops.yaml migrations.paths).
func TouchesMigrationPaths(changedFiles []string, customGlobs []string) bool {
	globs := append([]string(nil), DefaultMigrationGlobs...)
	for _, g := range customGlobs {
		g = strings.TrimSpace(g)
		if g != "" {
			globs = append(globs, g)
		}
	}
	for _, f := range changedFiles {
		clean := strings.TrimPrefix(path.Clean(strings.ReplaceAll(strings.TrimSpace(f), "\\", "/")), "./")
		if strings.HasPrefix(clean, "db/migrate/") {
			return true
		}
		if strings.HasPrefix(clean, "migrations/") && strings.HasSuffix(strings.ToLower(clean), ".sql") {
			return true
		}
		for _, g := range globs {
			if ok, _ := path.Match(g, clean); ok {
				return true
			}
			// Match nested directories for `prefix/*` or `prefix/**` globs.
			if strings.HasSuffix(g, "/**") {
				prefix := strings.TrimSuffix(g, "**")
				if strings.HasPrefix(clean, prefix) {
					return true
				}
			}
		}
	}
	return false
}

// RollbackGuard enforces the 10-minute per-target rollback cooldown and
// revision oscillation circuit breaker (v2 -> v1 -> v2 -> v1).
type RollbackGuard struct {
	mu       sync.Mutex
	cooldown time.Duration
	now      func() time.Time
	lastAt   map[string]time.Time
	history  map[string][]string // recent target SHAs/revisions per (env/owner/repo)
}

// NewRollbackGuard constructs a RollbackGuard with default 10m cooldown.
func NewRollbackGuard(cooldown time.Duration, clock func() time.Time) *RollbackGuard {
	if cooldown <= 0 {
		cooldown = DefaultCooldownWindow
	}
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
	return &RollbackGuard{
		cooldown: cooldown,
		now:      clock,
		lastAt:   make(map[string]time.Time),
		history:  make(map[string][]string),
	}
}

// CheckAndRecord enforces cooldown and flip-flop oscillation limits before a rollback executes.
func (g *RollbackGuard) CheckAndRecord(env, owner, repo, targetRef string) error {
	g.mu.Lock()
	defer g.mu.Unlock()

	key := fmt.Sprintf("%s/%s/%s", strings.ToLower(env), owner, repo)
	now := g.now()

	if last, ok := g.lastAt[key]; ok {
		if remaining := g.cooldown - now.Sub(last); remaining > 0 {
			return fmt.Errorf("%w: cooldown active for %s (%s remaining)", ErrRollbackCooldownActive, key, remaining.Round(time.Second))
		}
	}

	hist := g.history[key]
	if isOscillating(hist, targetRef) {
		return fmt.Errorf("%w: revision oscillation circuit breaker tripped for %s (%v -> %s)", ErrRollbackCooldownActive, key, hist, targetRef)
	}

	g.lastAt[key] = now
	hist = append(hist, targetRef)
	if len(hist) > OscillationHistorySize {
		hist = hist[len(hist)-OscillationHistorySize:]
	}
	g.history[key] = hist
	return nil
}

// RecordDeploymentVersion tracks forward deployments so v2 -> v1 -> v2 -> v1 oscillation is detected.
func (g *RollbackGuard) RecordDeploymentVersion(env, owner, repo, ref string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := fmt.Sprintf("%s/%s/%s", strings.ToLower(env), owner, repo)
	hist := append(g.history[key], ref)
	if len(hist) > OscillationHistorySize {
		hist = hist[len(hist)-OscillationHistorySize:]
	}
	g.history[key] = hist
}

// isOscillating detects A -> B -> A -> B flip-flop pattern.
func isOscillating(hist []string, next string) bool {
	if len(hist) < 3 || next == "" {
		return false
	}
	n := len(hist)
	a, b, c := hist[n-3], hist[n-2], hist[n-1]
	return a == c && b == next && a != b
}

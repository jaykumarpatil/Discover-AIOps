// Package slo evaluates multi-window SLO burn rates (5m/1h/6h via telemetry.SLOEvaluator)
// and Synthetic prober outcomes (telemetry.ProbeResult), strictly enforcing
// Critical Invariant #10: pausing all incident triggers for repos in
// state == "blank" or state == "detached" (or "configured") in aiops_repos KV.
package slo

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
)

// RepoLifecycleState mirrors the canonical Blank Repo Lifecycle state machine (01 §4.8).
const (
	RepoStateBlank      = telemetry.TargetStateBlank      // "blank"
	RepoStateConfigured = telemetry.TargetStateConfigured // "configured"
	RepoStateActive     = telemetry.TargetStateActive     // "active"
	RepoStateDetached   = telemetry.TargetStateDetached   // "detached"
)

// RepoKVRecord is the minimal JSON schema read from the aiops_repos KV bucket.
type RepoKVRecord struct {
	Owner  string `json:"owner"`
	Repo   string `json:"repo"`
	Name   string `json:"name,omitempty"`
	State  string `json:"state"` // blank | configured | active | detached
	Paused bool   `json:"paused,omitempty"`
}

// IsRepoStatePaused reports whether SLO/Log/Prober/Drift watchers MUST be paused
// for the given repository lifecycle state (Critical Invariant #10).
func IsRepoStatePaused(state string) bool {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case RepoStateBlank, RepoStateDetached, RepoStateConfigured:
		return true
	default:
		return false
	}
}

// CheckRepoPaused inspects aiops_repos KV bucket for (owner, repo) and reports
// whether alerting/monitoring must be suppressed along with the observed state.
func CheckRepoPaused(ctx context.Context, kv events.KVStore, owner, repo string) (paused bool, state string, err error) {
	if kv == nil {
		return false, RepoStateActive, nil
	}
	owner = strings.TrimSpace(owner)
	repo = strings.TrimSpace(repo)
	if owner == "" || repo == "" {
		return false, "", nil
	}

	key := events.RepoKey(owner, repo)
	entry, getErr := kv.Get(ctx, events.BucketRepos, key)
	if getErr != nil {
		if getErr == events.ErrKeyNotFound || getErr == events.ErrBucketNotFound {
			return false, "", nil
		}
		return false, "", fmt.Errorf("slo: read aiops_repos/%s: %w", key, getErr)
	}
	if entry == nil || len(entry.Value) == 0 {
		return false, "", nil
	}

	var rec RepoKVRecord
	if unmarshalErr := json.Unmarshal(entry.Value, &rec); unmarshalErr != nil {
		// Fallback: treat plain-string value as state name.
		rawState := strings.TrimSpace(string(entry.Value))
		return IsRepoStatePaused(rawState), rawState, nil
	}
	if rec.Paused {
		return true, rec.State, nil
	}
	return IsRepoStatePaused(rec.State), rec.State, nil
}

// Target describes a service evaluated for multi-window SLO burn rates.
type Target struct {
	Owner              string  `json:"owner"`
	Repo               string  `json:"repo"`
	Service            string  `json:"service"`
	Env                string  `json:"env"`
	AvailabilityTarget float64 `json:"availability_target,omitempty"`
	FastBurnThreshold  float64 `json:"fast_burn_threshold,omitempty"`
	SlowBurnThreshold  float64 `json:"slow_burn_threshold,omitempty"`
}

// EvaluationOutcome wraps a multi-window SLOEvaluation with pause/alert metadata.
type EvaluationOutcome struct {
	Target     Target                   `json:"target"`
	Paused     bool                     `json:"paused"`
	RepoState  string                   `json:"repo_state,omitempty"`
	Evaluation *telemetry.SLOEvaluation `json:"evaluation,omitempty"`
	Alert      *topology.AlertSignal    `json:"alert,omitempty"`
}

// Evaluator evaluates VictoriaMetrics multi-window SLO burn rates and Synthetic
// prober outcomes while strictly honoring aiops_repos KV lifecycle state.
type Evaluator struct {
	sloEval *telemetry.SLOEvaluator
	kv      events.KVStore
}

// NewEvaluator constructs a new SLO & Synthetic Prober evaluator.
func NewEvaluator(sloEval *telemetry.SLOEvaluator, kv events.KVStore) *Evaluator {
	return &Evaluator{
		sloEval: sloEval,
		kv:      kv,
	}
}

// EvaluateTarget evaluates 5m/1h/6h SLO burn rates for target.
// If aiops_repos reports state == "blank", "detached", or "configured", it skips
// VictoriaMetrics evaluation and emits ZERO alerts (Paused == true, Alert == nil).
func (e *Evaluator) EvaluateTarget(ctx context.Context, target Target) (*EvaluationOutcome, error) {
	paused, state, err := CheckRepoPaused(ctx, e.kv, target.Owner, target.Repo)
	if err != nil {
		return nil, err
	}
	if paused {
		return &EvaluationOutcome{
			Target:    target,
			Paused:    true,
			RepoState: state,
		}, nil
	}
	if e.sloEval == nil {
		return nil, fmt.Errorf("slo: telemetry.SLOEvaluator is not configured")
	}

	svc := strings.TrimSpace(target.Service)
	if svc == "" {
		svc = target.Repo
	}
	eval, err := e.sloEval.Evaluate(ctx, telemetry.SLOConfig{
		Service:            svc,
		Env:                target.Env,
		AvailabilityTarget: target.AvailabilityTarget,
		FastBurnThreshold:  target.FastBurnThreshold,
		SlowBurnThreshold:  target.SlowBurnThreshold,
	})
	if err != nil {
		return nil, err
	}

	outcome := &EvaluationOutcome{
		Target:     target,
		Paused:     false,
		RepoState:  state,
		Evaluation: eval,
	}
	if eval.Alerting {
		sev := "warning"
		sigType := "slo_slow_burn"
		if eval.Severity == telemetry.BurnSeverityFastBurn {
			sev = "critical"
			sigType = "slo_fast_burn"
		}
		var errRate5m float64
		if len(eval.Windows) > 0 {
			errRate5m = eval.Windows[0].ErrorRate
		}
		outcome.Alert = &topology.AlertSignal{
			Env:        target.Env,
			Owner:      target.Owner,
			Repo:       target.Repo,
			Service:    svc,
			SignalType: sigType,
			Severity:   sev,
			ErrorRate:  errRate5m,
			BurnRate5m: eval.BurnRate5m,
			Summary:    fmt.Sprintf("SLO %s for %s (%s): %s", eval.Severity, svc, target.Env, eval.Reason),
			Timestamp:  eval.EvaluatedAt,
		}
	}
	return outcome, nil
}

// EvaluateProbeResult inspects a telemetry.ProbeResult and emits a topology.AlertSignal
// when the endpoint is down or TLS cert is expiring (< 30d), unless the repo is
// paused (blank/detached/configured) in aiops_repos KV or the probe target itself is paused.
func (e *Evaluator) EvaluateProbeResult(ctx context.Context, res telemetry.ProbeResult) (*topology.AlertSignal, bool, error) {
	if res.Paused {
		return nil, true, nil
	}
	paused, _, err := CheckRepoPaused(ctx, e.kv, res.Owner, res.Repo)
	if err != nil {
		return nil, false, err
	}
	if paused {
		return nil, true, nil
	}

	svc := strings.TrimSpace(res.Repo)
	if svc == "" {
		svc = res.TargetID
	}
	ts := res.CheckedAt
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	if !res.Up {
		summary := fmt.Sprintf("Synthetic probe failed for %s (%s): status=%d", res.URL, res.Env, res.StatusCode)
		if res.Error != "" {
			summary += " err=" + res.Error
		}
		return &topology.AlertSignal{
			Env:        res.Env,
			Owner:      res.Owner,
			Repo:       res.Repo,
			Service:    svc,
			SignalType: "synthetic_down",
			Severity:   "critical",
			Summary:    summary,
			Timestamp:  ts,
		}, false, nil
	}

	if res.HasTLS && res.TLSCertExpiryDays > 0 && res.TLSCertExpiryDays < 30 {
		return &topology.AlertSignal{
			Env:        res.Env,
			Owner:      res.Owner,
			Repo:       res.Repo,
			Service:    svc,
			SignalType: "tls_cert_expiring",
			Severity:   "warning",
			Summary:    fmt.Sprintf("TLS certificate for %s expires in %.1f days (< 30d threshold)", res.URL, res.TLSCertExpiryDays),
			Timestamp:  ts,
		}, false, nil
	}

	return nil, false, nil
}

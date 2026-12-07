// Package watcher implements horizontally scalable JetStream durable pull
// consumers on AIOPS_LOGS and AIOPS_EVENTS, enforcing Critical Invariant #10
// (zero false-alarm incidents for blank or detached repos in aiops_repos KV)
// and publishing 10s control-plane heartbeats to aiops_health/incident-engine.
package watcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/slo"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/prometheus/client_golang/prometheus"
)

// Durable consumer names shared across HPA 2..20 replicas so JetStream pull
// consumers load-balance log and event processing natively without duplicates.
const (
	DurableLogsConsumer   = "incident-engine-logs"
	DurableEventsConsumer = "incident-engine-events"
)

// LogMessagePayload matches the JSON structure published to AIOPS_LOGS by pkg/k8s-deployer.
type LogMessagePayload struct {
	Env       string    `json:"env"`
	Owner     string    `json:"owner"`
	Repo      string    `json:"repo"`
	Service   string    `json:"service,omitempty"`
	Pod       string    `json:"pod,omitempty"`
	Container string    `json:"container,omitempty"`
	Level     string    `json:"level"`
	Line      string    `json:"line"`
	Message   string    `json:"message,omitempty"`
	TraceID   string    `json:"trace_id,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// PlatformEventPayload matches events published to AIOPS_EVENTS (drift, crash, slo, prober).
type PlatformEventPayload struct {
	Type       string    `json:"type"` // "drift" | "slo_breach" | "synthetic_down" | "pod_crash" | "deploy"
	Env        string    `json:"env"`
	Owner      string    `json:"owner"`
	Repo       string    `json:"repo"`
	Service    string    `json:"service,omitempty"`
	Pod        string    `json:"pod,omitempty"`
	Severity   string    `json:"severity,omitempty"`
	Drifted    bool      `json:"drifted,omitempty"`
	ErrorRate  float64   `json:"error_rate,omitempty"`
	BurnRate5m float64   `json:"burn_rate_5m,omitempty"`
	Summary    string    `json:"summary,omitempty"`
	TraceID    string    `json:"trace_id,omitempty"`
	Timestamp  time.Time `json:"timestamp,omitempty"`
}

// AlertSink handles accepted alerts emitted by the watcher after blank/detached filtering.
type AlertSink func(ctx context.Context, alert topology.AlertSignal) error

// Config configures the durable pull consumer Watcher.
type Config struct {
	Bus         events.Bus
	SLOEval     *slo.Evaluator
	OnAlert     AlertSink
	Registry    prometheus.Registerer
	LogsDurable string
	EvDurable   string
}

// Watcher consumes AIOPS_LOGS and AIOPS_EVENTS via durable JetStream pull
// consumers and filters out all blank/detached/configured repos before emitting
// alert signals to the RCA/topology pipeline.
type Watcher struct {
	bus         events.Bus
	sloEval     *slo.Evaluator
	onAlert     AlertSink
	logsDurable string
	evDurable   string

	mu            sync.Mutex
	subs          []events.Subscription
	emittedCount  atomic.Int64
	pausedSkipped atomic.Int64

	alertsTotal        *prometheus.CounterVec
	pausedSkippedTotal *prometheus.CounterVec
}

// NewWatcher creates a Watcher wired to bus and onAlert.
func NewWatcher(cfg Config) (*Watcher, error) {
	if cfg.Bus == nil {
		return nil, fmt.Errorf("watcher: events.Bus is required")
	}
	logsDur := strings.TrimSpace(cfg.LogsDurable)
	if logsDur == "" {
		logsDur = DurableLogsConsumer
	}
	evDur := strings.TrimSpace(cfg.EvDurable)
	if evDur == "" {
		evDur = DurableEventsConsumer
	}

	w := &Watcher{
		bus:         cfg.Bus,
		sloEval:     cfg.SLOEval,
		onAlert:     cfg.OnAlert,
		logsDurable: logsDur,
		evDurable:   evDur,
		alertsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aiops_incident_engine_watcher_alerts_total",
			Help: "Total anomaly alerts accepted by incident-engine watchers.",
		}, []string{"source", "signal_type"}),
		pausedSkippedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "aiops_incident_engine_paused_repo_skips_total",
			Help: "Total log/event/SLO/prober triggers suppressed because repo is blank, configured, or detached.",
		}, []string{"source", "state"}),
	}
	if cfg.Registry != nil {
		_ = cfg.Registry.Register(w.alertsTotal)
		_ = cfg.Registry.Register(w.pausedSkippedTotal)
	}
	return w, nil
}

// Start registers durable JetStream pull consumers on AIOPS_LOGS and AIOPS_EVENTS.
func (w *Watcher) Start(ctx context.Context) error {
	logSub, err := w.bus.Consume(ctx, events.ConsumerOptions{
		Stream:        events.StreamLogs,
		Durable:       w.logsDurable,
		FilterSubject: events.SubjectLogsFilter,
		AckWait:       events.DefaultAckWait,
		MaxDeliver:    events.DefaultMaxDeliver,
		MaxAckPending: events.DefaultMaxAckPending,
	}, w.handleLogMessage)
	if err != nil {
		return fmt.Errorf("watcher: start AIOPS_LOGS consumer: %w", err)
	}

	evSub, err := w.bus.Consume(ctx, events.ConsumerOptions{
		Stream:        events.StreamEvents,
		Durable:       w.evDurable,
		FilterSubject: events.SubjectEventsFilter,
		AckWait:       events.DefaultAckWait,
		MaxDeliver:    events.DefaultMaxDeliver,
		MaxAckPending: events.DefaultMaxAckPending,
	}, w.handleEventMessage)
	if err != nil {
		_ = logSub.Stop()
		return fmt.Errorf("watcher: start AIOPS_EVENTS consumer: %w", err)
	}

	w.mu.Lock()
	w.subs = append(w.subs, logSub, evSub)
	w.mu.Unlock()
	return nil
}

// Stop gracefully drains all active JetStream pull consumer subscriptions.
func (w *Watcher) Stop() error {
	w.mu.Lock()
	subs := append([]events.Subscription(nil), w.subs...)
	w.subs = nil
	w.mu.Unlock()

	var firstErr error
	for _, sub := range subs {
		if err := sub.Drain(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// EmittedCount returns the number of alerts forwarded to OnAlert.
func (w *Watcher) EmittedCount() int64 {
	return w.emittedCount.Load()
}

// PausedSkippedCount returns the number of signals suppressed due to blank/detached/configured repo state.
func (w *Watcher) PausedSkippedCount() int64 {
	return w.pausedSkipped.Load()
}

// ProcessSLO evaluates an SLO target via the wired SLOEvaluator and forwards any alert.
// Repos in blank/detached/configured state produce zero alerts.
func (w *Watcher) ProcessSLO(ctx context.Context, target slo.Target) (*slo.EvaluationOutcome, error) {
	if w.sloEval == nil {
		return nil, fmt.Errorf("watcher: SLO evaluator not configured")
	}
	out, err := w.sloEval.EvaluateTarget(ctx, target)
	if err != nil {
		return nil, err
	}
	if out.Paused {
		w.recordSkip("slo", out.RepoState)
		return out, nil
	}
	if out.Alert != nil {
		if err := w.emit(ctx, "slo", *out.Alert); err != nil {
			return out, err
		}
	}
	return out, nil
}

// ProcessProbeResult evaluates a synthetic prober result and forwards any alert.
// Repos in blank/detached/configured state produce zero alerts.
func (w *Watcher) ProcessProbeResult(ctx context.Context, res telemetry.ProbeResult) error {
	if w.sloEval == nil {
		paused, state, err := slo.CheckRepoPaused(ctx, w.bus, res.Owner, res.Repo)
		if err != nil {
			return err
		}
		if paused || res.Paused {
			w.recordSkip("prober", state)
			return nil
		}
		if !res.Up {
			return w.emit(ctx, "prober", topology.AlertSignal{
				Env:        res.Env,
				Owner:      res.Owner,
				Repo:       res.Repo,
				Service:    res.Repo,
				SignalType: "synthetic_down",
				Severity:   "critical",
				Summary:    fmt.Sprintf("Synthetic probe down for %s (%s)", res.URL, res.Env),
				Timestamp:  time.Now().UTC(),
			})
		}
		return nil
	}

	alert, paused, err := w.sloEval.EvaluateProbeResult(ctx, res)
	if err != nil {
		return err
	}
	if paused {
		_, state, _ := slo.CheckRepoPaused(ctx, w.bus, res.Owner, res.Repo)
		w.recordSkip("prober", state)
		return nil
	}
	if alert != nil {
		return w.emit(ctx, "prober", *alert)
	}
	return nil
}

func (w *Watcher) handleLogMessage(ctx context.Context, msg events.ConsumerMessage) error {
	var payload LogMessagePayload
	if err := json.Unmarshal(msg.Data(), &payload); err != nil {
		// Unparseable log message: ack and ignore rather than poisoning the consumer.
		return nil
	}
	// Backfill env/owner/repo/level from canonical subject aiops.logs.<env>.<owner>.<repo>.<level>.
	if parts := strings.Split(msg.Subject(), "."); len(parts) >= 6 && parts[0] == "aiops" && parts[1] == "logs" {
		if payload.Env == "" {
			payload.Env = parts[2]
		}
		if payload.Owner == "" {
			payload.Owner = parts[3]
		}
		if payload.Repo == "" {
			payload.Repo = parts[4]
		}
		if payload.Level == "" {
			payload.Level = parts[5]
		}
	}

	// Critical Invariant #10: pause ALL log triggers for blank/detached/configured repos!
	paused, state, err := slo.CheckRepoPaused(ctx, w.bus, payload.Owner, payload.Repo)
	if err != nil {
		return err
	}
	if paused {
		w.recordSkip("logs", state)
		return nil
	}

	text := strings.TrimSpace(payload.Line)
	if text == "" {
		text = strings.TrimSpace(payload.Message)
	}
	level := strings.ToLower(strings.TrimSpace(payload.Level))
	signalType, severity, trigger := classifyLogAnomaly(level, text)
	if !trigger {
		return nil
	}

	svc := strings.TrimSpace(payload.Service)
	if svc == "" {
		svc = payload.Repo
	}
	ts := payload.Timestamp
	if ts.IsZero() {
		ts = msg.Timestamp()
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	return w.emit(ctx, "logs", topology.AlertSignal{
		Env:        payload.Env,
		Owner:      payload.Owner,
		Repo:       payload.Repo,
		Service:    svc,
		SignalType: signalType,
		Severity:   severity,
		Summary:    text,
		Pod:        payload.Pod,
		TraceID:    payload.TraceID,
		Timestamp:  ts,
	})
}

func (w *Watcher) handleEventMessage(ctx context.Context, msg events.ConsumerMessage) error {
	var payload PlatformEventPayload
	if err := json.Unmarshal(msg.Data(), &payload); err != nil {
		return nil
	}
	evType := strings.ToLower(strings.TrimSpace(payload.Type))
	// Ignore benign repo lifecycle/deploy notifications that are not anomaly alerts.
	if evType == "" || evType == "repo.created" || evType == "repo.added" || evType == "repo.removed" || evType == "deploy" {
		return nil
	}

	// Critical Invariant #10: pause ALL event/drift/SLO/prober triggers for blank/detached/configured repos!
	paused, state, err := slo.CheckRepoPaused(ctx, w.bus, payload.Owner, payload.Repo)
	if err != nil {
		return err
	}
	if paused {
		w.recordSkip("events", state)
		return nil
	}

	var sigType, severity string
	switch evType {
	case "drift", "gitops_drift":
		if !payload.Drifted && strings.TrimSpace(payload.Summary) == "" {
			return nil
		}
		sigType = "gitops_drift"
		severity = "warning"
	case "pod_crash", "crashloop", "crashloopbackoff":
		sigType = "crashloop"
		severity = "critical"
	case "slo_breach", "slo_fast_burn":
		sigType = "slo_fast_burn"
		severity = "critical"
	case "synthetic_down":
		sigType = "synthetic_down"
		severity = "critical"
	default:
		return nil
	}

	if payload.Severity != "" {
		severity = strings.ToLower(strings.TrimSpace(payload.Severity))
	}
	svc := strings.TrimSpace(payload.Service)
	if svc == "" {
		svc = payload.Repo
	}
	ts := payload.Timestamp
	if ts.IsZero() {
		ts = msg.Timestamp()
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}

	return w.emit(ctx, "events", topology.AlertSignal{
		Env:        payload.Env,
		Owner:      payload.Owner,
		Repo:       payload.Repo,
		Service:    svc,
		SignalType: sigType,
		Severity:   severity,
		ErrorRate:  payload.ErrorRate,
		BurnRate5m: payload.BurnRate5m,
		Summary:    payload.Summary,
		Pod:        payload.Pod,
		TraceID:    payload.TraceID,
		Timestamp:  ts,
	})
}

func (w *Watcher) emit(ctx context.Context, source string, alert topology.AlertSignal) error {
	w.emittedCount.Add(1)
	w.alertsTotal.WithLabelValues(source, alert.SignalType).Inc()
	if w.onAlert != nil {
		return w.onAlert(ctx, alert)
	}
	return nil
}

func (w *Watcher) recordSkip(source, state string) {
	if state == "" {
		state = "paused"
	}
	w.pausedSkipped.Add(1)
	w.pausedSkippedTotal.WithLabelValues(source, state).Inc()
}

func classifyLogAnomaly(level, line string) (signalType, severity string, trigger bool) {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "outofmemoryerror") || strings.Contains(lower, "java.lang.outofmemory") || strings.Contains(lower, "gc overhead limit"):
		return "jvm_oom", "critical", true
	case strings.Contains(lower, "crashloopbackoff") || strings.Contains(lower, "fatal error: reached heap limit") || strings.Contains(lower, "javascript heap out of memory"):
		return "crashloop", "critical", true
	case strings.Contains(lower, "goroutine leak") || strings.Contains(lower, "runtime: out of memory") || strings.Contains(lower, "too many goroutines"):
		return "goroutine_leak", "critical", true
	case strings.Contains(lower, "http 500") || strings.Contains(lower, "status=500") || strings.Contains(lower, "zerodivisionerror") || strings.Contains(lower, "internal server error"):
		return "http_500", "critical", true
	case level == "error" || level == "fatal" || level == "critical":
		return "log_error", "critical", true
	default:
		return "", "", false
	}
}

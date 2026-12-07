package deadman

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sync"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	StatusHealthy     = "healthy"
	StatusUnreachable = "unreachable"
)

// Status represents the evaluated Dead-Man's Switch state for adk-orchestrator.
type Status struct {
	Status                 string    `json:"status"`
	DeadManAlert           bool      `json:"dead_man_alert"`
	OrchestratorAgeSeconds int64     `json:"orchestrator_age_seconds"`
	StaleSeconds           int64     `json:"stale_seconds"`
	LastBeatUnix           int64     `json:"last_beat_unix"`
	LastSeenISO            string    `json:"last_seen_iso"`
	NATSReachable          bool      `json:"nats_reachable"`
	Reason                 string    `json:"reason,omitempty"`
	CheckedAt              time.Time `json:"checked_at"`
}

// PollerConfig configures the independent Dead-Man's Switch poller.
type PollerConfig struct {
	CheckInterval  time.Duration
	StaleThreshold time.Duration
	Clock          func() time.Time
	Registry       prometheus.Registerer
}

// Poller independently polls JetStream KV `aiops_health/adk-orchestrator` every
// CheckInterval (default 5s) and triggers dead_man_alert when missing or stale > 30s
// (3 missed 10s beats) while keeping all KV reads live.
type Poller struct {
	kv             events.KVStore
	checkInterval  time.Duration
	staleThreshold time.Duration
	nowFn          func() time.Time

	mu          sync.RWMutex
	status      Status
	subscribers map[uint64]chan Status
	nextSubID   uint64

	alertGauge prometheus.Gauge
	ageGauge   prometheus.Gauge
}

// NewPoller constructs an independent Dead-Man's Switch poller.
func NewPoller(kv events.KVStore, cfg PollerConfig) *Poller {
	interval := cfg.CheckInterval
	if interval <= 0 {
		interval = events.DeadManCheckInterval
	}
	threshold := cfg.StaleThreshold
	if threshold <= 0 {
		threshold = events.DeadManStaleThreshold
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	alertGauge := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "aiops_ui_deadman_alert",
		Help: "1 when adk-orchestrator heartbeat is missing or stale (>30s), 0 when healthy.",
	})
	ageGauge := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "aiops_ui_orchestrator_heartbeat_age_seconds",
		Help: "Age in seconds of the latest aiops_health/adk-orchestrator heartbeat.",
	})
	if cfg.Registry != nil {
		_ = cfg.Registry.Register(alertGauge)
		_ = cfg.Registry.Register(ageGauge)
	}

	now := nowFn().UTC()
	return &Poller{
		kv:             kv,
		checkInterval:  interval,
		staleThreshold: threshold,
		nowFn:          nowFn,
		subscribers:    make(map[uint64]chan Status),
		alertGauge:     alertGauge,
		ageGauge:       ageGauge,
		status: Status{
			Status:        StatusHealthy,
			DeadManAlert:  false,
			NATSReachable: true,
			CheckedAt:     now,
		},
	}
}

// Status returns the most recently evaluated Dead-Man's Switch status.
func (p *Poller) Status() Status {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.status
}

// Subscribe registers a channel receiving Dead-Man's Switch status updates.
func (p *Poller) Subscribe() (<-chan Status, func()) {
	ch := make(chan Status, 8)
	p.mu.Lock()
	p.nextSubID++
	id := p.nextSubID
	p.subscribers[id] = ch
	p.mu.Unlock()

	cancel := func() {
		p.mu.Lock()
		if existing, ok := p.subscribers[id]; ok {
			delete(p.subscribers, id)
			close(existing)
		}
		p.mu.Unlock()
	}
	return ch, cancel
}

// EvaluateEntry computes a Dead-Man's Switch Status from a KVEntry and current time.
func (p *Poller) EvaluateEntry(entry *events.KVEntry, err error) Status {
	now := p.nowFn().UTC()
	st := Status{
		CheckedAt:     now,
		NATSReachable: true,
	}

	if err != nil {
		st.Status = StatusUnreachable
		st.DeadManAlert = true
		if errors.Is(err, events.ErrKeyNotFound) || errors.Is(err, events.ErrBucketNotFound) {
			st.Reason = "adk-orchestrator heartbeat missing from aiops_health"
			st.OrchestratorAgeSeconds = int64(p.staleThreshold.Seconds()) + 1
			st.StaleSeconds = st.OrchestratorAgeSeconds
		} else {
			st.NATSReachable = false
			st.Reason = "nats jetstream kv unreachable: " + err.Error()
			st.OrchestratorAgeSeconds = int64(p.staleThreshold.Seconds()) + 1
			st.StaleSeconds = st.OrchestratorAgeSeconds
		}
		return st
	}

	if entry == nil || entry.Operation == events.KVDelete || entry.Operation == events.KVPurge {
		st.Status = StatusUnreachable
		st.DeadManAlert = true
		st.Reason = "adk-orchestrator heartbeat expired or deleted"
		st.OrchestratorAgeSeconds = int64(p.staleThreshold.Seconds()) + 1
		st.StaleSeconds = st.OrchestratorAgeSeconds
		return st
	}

	beatTime := extractHeartbeatTime(entry)
	if beatTime.IsZero() {
		st.Status = StatusUnreachable
		st.DeadManAlert = true
		st.Reason = "adk-orchestrator heartbeat timestamp invalid"
		st.OrchestratorAgeSeconds = int64(p.staleThreshold.Seconds()) + 1
		st.StaleSeconds = st.OrchestratorAgeSeconds
		return st
	}

	ageDur := now.Sub(beatTime)
	if ageDur < 0 {
		ageDur = 0
	}
	ageSec := int64(math.Floor(ageDur.Seconds()))

	st.LastBeatUnix = beatTime.Unix()
	st.LastSeenISO = beatTime.UTC().Format(time.RFC3339)
	st.OrchestratorAgeSeconds = ageSec
	st.StaleSeconds = ageSec

	if ageDur > p.staleThreshold {
		st.Status = StatusUnreachable
		st.DeadManAlert = true
		st.Reason = "adk-orchestrator heartbeat stale beyond threshold"
	} else {
		st.Status = StatusHealthy
		st.DeadManAlert = false
	}

	return st
}

// CheckOnce performs an immediate poll of aiops_health/adk-orchestrator, updates metrics,
// and notifies subscribers when the state transitions or remains alerted with updated age.
func (p *Poller) CheckOnce(ctx context.Context) Status {
	var entry *events.KVEntry
	var err error
	if p.kv == nil {
		err = errors.New("kv store not configured")
	} else {
		entry, err = p.kv.Get(ctx, events.BucketHealth, events.HealthKeyOrchestrator)
	}

	next := p.EvaluateEntry(entry, err)

	p.mu.Lock()
	prev := p.status
	p.status = next
	shouldNotify := prev.DeadManAlert != next.DeadManAlert ||
		prev.Status != next.Status ||
		prev.NATSReachable != next.NATSReachable ||
		(next.DeadManAlert && prev.OrchestratorAgeSeconds != next.OrchestratorAgeSeconds)

	var subs []chan Status
	if shouldNotify && len(p.subscribers) > 0 {
		subs = make([]chan Status, 0, len(p.subscribers))
		for _, ch := range p.subscribers {
			subs = append(subs, ch)
		}
	}
	p.mu.Unlock()

	if next.DeadManAlert {
		p.alertGauge.Set(1)
	} else {
		p.alertGauge.Set(0)
	}
	p.ageGauge.Set(float64(next.OrchestratorAgeSeconds))

	for _, ch := range subs {
		select {
		case ch <- next:
		default:
			// Drop if subscriber buffer full; next tick or snapshot will converge.
		}
	}

	return next
}

// Start runs the background Dead-Man's Switch polling loop until ctx is cancelled.
func (p *Poller) Start(ctx context.Context) {
	p.CheckOnce(ctx)

	ticker := time.NewTicker(p.checkInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.CheckOnce(ctx)
		}
	}
}

type heartbeatPayload struct {
	LastBeatUnix int64  `json:"last_beat_unix"`
	Timestamp    string `json:"timestamp"`
	UpdatedAt    string `json:"updated_at"`
	LastSeenISO  string `json:"last_seen_iso"`
	Status       string `json:"status"`
}

func extractHeartbeatTime(entry *events.KVEntry) time.Time {
	if entry == nil {
		return time.Time{}
	}
	if len(entry.Value) > 0 {
		var hb heartbeatPayload
		if err := json.Unmarshal(entry.Value, &hb); err == nil {
			if hb.LastBeatUnix > 0 {
				return time.Unix(hb.LastBeatUnix, 0).UTC()
			}
			for _, candidate := range []string{hb.Timestamp, hb.UpdatedAt, hb.LastSeenISO} {
				if candidate == "" {
					continue
				}
				if ts, err := time.Parse(time.RFC3339Nano, candidate); err == nil {
					return ts.UTC()
				}
				if ts, err := time.Parse(time.RFC3339, candidate); err == nil {
					return ts.UTC()
				}
			}
		}
	}
	if !entry.Created.IsZero() {
		return entry.Created.UTC()
	}
	return time.Time{}
}

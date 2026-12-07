package watcher

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
)

// HeartbeatPayload matches the canonical aiops_health/<service> KV schema (01 §4.12).
type HeartbeatPayload struct {
	Service    string    `json:"service"`
	InstanceID string    `json:"instance_id"`
	Version    string    `json:"version"`
	Status     string    `json:"status"` // "healthy" | "degraded"
	ReadOnly   bool      `json:"read_only"`
	Timestamp  time.Time `json:"timestamp"`
}

// HeartbeatConfig configures the 10s Dead-Man's Switch heartbeat publisher
// targeting aiops_health/incident-engine.
type HeartbeatConfig struct {
	KV         events.KVStore
	InstanceID string
	Version    string
	Interval   time.Duration
	Clock      func() time.Time
	OnError    func(error)
}

// HeartbeatPublisher writes periodic health heartbeats to aiops_health/incident-engine.
type HeartbeatPublisher struct {
	cfg HeartbeatConfig
}

// NewHeartbeatPublisher constructs a HeartbeatPublisher with a 10s default cadence.
func NewHeartbeatPublisher(cfg HeartbeatConfig) *HeartbeatPublisher {
	if cfg.Interval <= 0 {
		cfg.Interval = events.HeartbeatInterval
	}
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return time.Now().UTC() }
	}
	if cfg.InstanceID == "" {
		cfg.InstanceID = "incident-engine"
	}
	if cfg.Version == "" {
		cfg.Version = "1.0.0"
	}
	return &HeartbeatPublisher{cfg: cfg}
}

// Beat writes a single heartbeat to aiops_health/incident-engine.
func (h *HeartbeatPublisher) Beat(ctx context.Context) error {
	if h.cfg.KV == nil {
		return fmt.Errorf("watcher: heartbeat KVStore is nil")
	}
	payload := HeartbeatPayload{
		Service:    events.HealthKeyIncidentEngine,
		InstanceID: h.cfg.InstanceID,
		Version:    h.cfg.Version,
		Status:     "healthy",
		ReadOnly:   true,
		Timestamp:  h.cfg.Clock(),
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("watcher: marshal heartbeat: %w", err)
	}
	if _, err := h.cfg.KV.Put(ctx, events.BucketHealth, events.HealthKeyIncidentEngine, raw); err != nil {
		return fmt.Errorf("watcher: put aiops_health/%s: %w", events.HealthKeyIncidentEngine, err)
	}
	return nil
}

// Run immediately publishes one heartbeat and then ticks every cfg.Interval (default 10s)
// until ctx is cancelled.
func (h *HeartbeatPublisher) Run(ctx context.Context) error {
	if err := h.Beat(ctx); err != nil && h.cfg.OnError != nil {
		h.cfg.OnError(err)
	}
	ticker := time.NewTicker(h.cfg.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := h.Beat(ctx); err != nil && h.cfg.OnError != nil {
				h.cfg.OnError(err)
			}
		}
	}
}

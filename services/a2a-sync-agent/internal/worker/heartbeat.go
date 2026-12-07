// Package worker provides the 10-second Dead-Man's Switch heartbeat publisher
// (aiops_health/a2a-sync-agent) and durable JetStream pull consumer for
// contract/PR events.
package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
)

// HeartbeatPayload is written every 10s to JetStream KV bucket aiops_health
// under key a2a-sync-agent (01-research-and-blockers.md §4.12 & R-08).
type HeartbeatPayload struct {
	Service       string    `json:"service"`
	InstanceID    string    `json:"instance_id"`
	Status        string    `json:"status"`
	Version       string    `json:"version"`
	Timestamp     time.Time `json:"timestamp"`
	UptimeSeconds int64     `json:"uptime_seconds"`
}

// HeartbeatConfig configures the HeartbeatPublisher.
type HeartbeatConfig struct {
	KV         events.KVStore
	InstanceID string
	Version    string
	Interval   time.Duration // defaults to events.HeartbeatInterval (10s)
	Clock      func() time.Time
	OnError    func(error)
}

// HeartbeatPublisher periodically publishes liveness heartbeats into aiops_health/a2a-sync-agent.
type HeartbeatPublisher struct {
	kv         events.KVStore
	instanceID string
	version    string
	interval   time.Duration
	nowFn      func() time.Time
	startedAt  time.Time
	onError    func(error)
}

// NewHeartbeatPublisher constructs a HeartbeatPublisher defaulting to the
// canonical 10-second interval (events.HeartbeatInterval).
func NewHeartbeatPublisher(cfg HeartbeatConfig) *HeartbeatPublisher {
	interval := cfg.Interval
	if interval <= 0 {
		interval = events.HeartbeatInterval
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	instanceID := cfg.InstanceID
	if instanceID == "" {
		instanceID = events.HealthKeySyncAgent
	}
	version := cfg.Version
	if version == "" {
		version = "1.0.0"
	}
	return &HeartbeatPublisher{
		kv:         cfg.KV,
		instanceID: instanceID,
		version:    version,
		interval:   interval,
		nowFn:      nowFn,
		startedAt:  nowFn(),
		onError:    cfg.OnError,
	}
}

// BeatOnce writes a single heartbeat entry to aiops_health/a2a-sync-agent.
func (h *HeartbeatPublisher) BeatOnce(ctx context.Context) error {
	if h.kv == nil {
		return fmt.Errorf("worker: KVStore is required for heartbeat")
	}
	now := h.nowFn().UTC()
	uptime := int64(now.Sub(h.startedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	payload := HeartbeatPayload{
		Service:       events.HealthKeySyncAgent,
		InstanceID:    h.instanceID,
		Status:        "healthy",
		Version:       h.version,
		Timestamp:     now,
		UptimeSeconds: uptime,
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("worker: marshal heartbeat: %w", err)
	}
	if _, err := h.kv.Put(ctx, events.BucketHealth, events.HealthKeySyncAgent, raw); err != nil {
		return fmt.Errorf("worker: put %s/%s: %w", events.BucketHealth, events.HealthKeySyncAgent, err)
	}
	return nil
}

// Run immediately publishes one heartbeat and then repeats every Interval until ctx is cancelled.
func (h *HeartbeatPublisher) Run(ctx context.Context) error {
	if err := h.BeatOnce(ctx); err != nil && h.onError != nil {
		h.onError(err)
	}
	ticker := time.NewTicker(h.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if err := h.BeatOnce(ctx); err != nil && h.onError != nil {
				h.onError(err)
			}
		}
	}
}

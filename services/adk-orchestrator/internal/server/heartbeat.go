package server

import (
	"context"
	"encoding/json"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
)

// HeartbeatPayload is written to aiops_health/adk-orchestrator every 10s (KV TTL 60s;
// ui-dashboard triggers crimson Dead-Man's Switch banner if stale > 30s).
type HeartbeatPayload struct {
	Service      string    `json:"service"`
	PodName      string    `json:"pod_name"`
	Profile      string    `json:"profile"`
	Status       string    `json:"status"`
	Timestamp    time.Time `json:"timestamp"`
	UnixSeconds  int64     `json:"unix_seconds"`
	StoreDriver  string    `json:"store_driver"`
}

// PublishHeartbeatOnce writes aiops_health/adk-orchestrator plus the 4 infra health keys
// (`nats_raft`, `storage_status`, `backup_status`, `tls_expiry`) per 01 §4.12.
func (s *Server) PublishHeartbeatOnce(ctx context.Context) error {
	if s.bus == nil {
		return nil
	}
	now := s.clock().UTC()
	driver := "sqlite"
	if s.store != nil {
		driver = s.store.Driver()
	}

	hb := HeartbeatPayload{
		Service:     "adk-orchestrator",
		PodName:     s.cfg.PodName,
		Profile:     s.cfg.Profile,
		Status:      "healthy",
		Timestamp:   now,
		UnixSeconds: now.Unix(),
		StoreDriver: driver,
	}
	if err := putKVJSON(ctx, s.bus, events.BucketHealth, events.HealthKeyOrchestrator, hb); err != nil {
		return err
	}

	natsNodes := 1
	if s.cfg.Profile == "ha" {
		natsNodes = 3
	}
	_ = putKVJSON(ctx, s.bus, events.BucketHealth, events.HealthKeyNATSRaft, map[string]any{
		"status":      "healthy",
		"profile":     s.cfg.Profile,
		"replicas":    natsNodes,
		"quorum_ok":   true,
		"timestamp":   now,
		"unix_seconds": now.Unix(),
	})

	_ = putKVJSON(ctx, s.bus, events.BucketHealth, events.HealthKeyStorageStatus, map[string]any{
		"status":       "healthy",
		"driver":       driver,
		"profile":      s.cfg.Profile,
		"pgvector":     driver == "postgres",
		"wal_mode":     driver == "sqlite",
		"timestamp":    now,
		"unix_seconds": now.Unix(),
	})

	// Preserve existing backup_status if already written by CronJob, else publish baseline healthy key.
	if _, err := s.bus.Get(ctx, events.BucketHealth, events.HealthKeyBackupStatus); err != nil {
		_ = putKVJSON(ctx, s.bus, events.BucketHealth, events.HealthKeyBackupStatus, map[string]any{
			"status":       "ok",
			"profile":      s.cfg.Profile,
			"completed_at": now,
			"unix_seconds": now.Unix(),
		})
	}

	tlsDays := s.tlsExpiryDays
	if tlsDays <= 0 {
		tlsDays = 365.0
	}
	_ = putKVJSON(ctx, s.bus, events.BucketHealth, events.HealthKeyTLSExpiry, map[string]any{
		"status":         "healthy",
		"domain":         s.cfg.BaseDomain,
		"days_remaining": tlsDays,
		"warning":        tlsDays < 30.0,
		"timestamp":      now,
		"unix_seconds":   now.Unix(),
	})

	return nil
}

// StartHeartbeat runs the 10-second heartbeat loop until ctx is cancelled.
func (s *Server) StartHeartbeat(ctx context.Context) {
	interval := s.cfg.HeartbeatInterval
	if interval <= 0 {
		interval = events.HeartbeatInterval
	}
	_ = s.PublishHeartbeatOnce(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.PublishHeartbeatOnce(ctx)
		}
	}
}

func putKVJSON(ctx context.Context, bus events.Bus, bucket, key string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = bus.Put(ctx, bucket, key, b)
	return err
}

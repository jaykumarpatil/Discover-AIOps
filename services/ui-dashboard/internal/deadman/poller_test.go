package deadman

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/prometheus/client_golang/prometheus"
)

func TestPollerTriggersAlertAfter30sAndRecovers(t *testing.T) {
	var mu sync.Mutex
	currentTime := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	now := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return currentTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		currentTime = currentTime.Add(d)
		mu.Unlock()
	}

	mock := events.NewMemoryMock(events.WithMockClock(now))
	defer mock.Close()

	reg := prometheus.NewRegistry()
	poller := NewPoller(mock, PollerConfig{
		CheckInterval:  10 * time.Millisecond,
		StaleThreshold: 30 * time.Second,
		Clock:          now,
		Registry:       reg,
	})

	// 1. Missing heartbeat -> alert=true, nats_reachable=true.
	st := poller.CheckOnce(context.Background())
	if !st.DeadManAlert || st.Status != StatusUnreachable || !st.NATSReachable {
		t.Fatalf("expected missing heartbeat alert with NATS reachable, got %+v", st)
	}

	// 2. Write fresh heartbeat -> healthy.
	hbPayload, _ := json.Marshal(map[string]any{
		"service":        "adk-orchestrator",
		"status":         "healthy",
		"last_beat_unix": now().Unix(),
	})
	if _, err := mock.Put(context.Background(), events.BucketHealth, events.HealthKeyOrchestrator, hbPayload); err != nil {
		t.Fatalf("put heartbeat: %v", err)
	}

	st = poller.CheckOnce(context.Background())
	if st.DeadManAlert || st.Status != StatusHealthy || st.OrchestratorAgeSeconds != 0 {
		t.Fatalf("expected healthy status, got %+v", st)
	}

	// 3. At exactly 30s -> still healthy (threshold is > 30s).
	advance(30 * time.Second)
	st = poller.CheckOnce(context.Background())
	if st.DeadManAlert || st.OrchestratorAgeSeconds != 30 {
		t.Fatalf("expected healthy at 30s boundary, got %+v", st)
	}

	// Subscribe to transitions before crossing > 30s.
	subCh, cancelSub := poller.Subscribe()
	defer cancelSub()

	// 4. Advance to 31s -> Dead-Man's Switch triggers!
	advance(1 * time.Second)
	st = poller.CheckOnce(context.Background())
	if !st.DeadManAlert || st.Status != StatusUnreachable || st.OrchestratorAgeSeconds != 31 {
		t.Fatalf("expected dead_man_alert at 31s, got %+v", st)
	}

	select {
	case notified := <-subCh:
		if !notified.DeadManAlert || notified.OrchestratorAgeSeconds != 31 {
			t.Fatalf("unexpected subscriber payload: %+v", notified)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for dead-man alert subscriber notification")
	}

	// 5. Verify KV reads remain live even while dead_man_alert is true.
	if _, err := mock.Put(context.Background(), events.BucketRepos, "admin.go-gateway-svc", []byte(`{"owner":"admin","repo":"go-gateway-svc","state":"active"}`)); err != nil {
		t.Fatalf("put repo while orchestrator stale: %v", err)
	}
	snap, err := mock.SnapshotAll(context.Background())
	if err != nil {
		t.Fatalf("SnapshotAll while dead_man_alert=true failed: %v", err)
	}
	if _, ok := snap.Buckets[events.BucketRepos]["admin.go-gateway-svc"]; !ok {
		t.Fatal("expected KV bucket read to remain live during dead-man alert")
	}

	// 6. Fresh heartbeat restores healthy state via background Start loop.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go poller.Start(ctx)

	freshPayload, _ := json.Marshal(map[string]any{
		"service":        "adk-orchestrator",
		"status":         "healthy",
		"last_beat_unix": now().Unix(),
	})
	if _, err := mock.Put(context.Background(), events.BucketHealth, events.HealthKeyOrchestrator, freshPayload); err != nil {
		t.Fatalf("put fresh heartbeat: %v", err)
	}

	deadline := time.After(2 * time.Second)
	for {
		select {
		case recovered := <-subCh:
			if !recovered.DeadManAlert && recovered.Status == StatusHealthy {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for recovery notification, current=%+v", poller.Status())
		}
	}
}

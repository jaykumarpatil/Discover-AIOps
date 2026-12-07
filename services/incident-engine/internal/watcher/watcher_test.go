package watcher

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/slo"
	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/prometheus/client_golang/prometheus"
)

// TestBlankAndDetachedReposEmitZeroFalseAlarmIncidents verifies Critical Invariant #10:
// repos in state=="blank" or state=="detached" produce ZERO incidents across
// AIOPS_LOGS, AIOPS_EVENTS (drift/crash/SLO), and Synthetic prober inputs,
// while active repos continue emitting incidents normally.
func TestBlankAndDetachedReposEmitZeroFalseAlarmIncidents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	putRepoState := func(owner, repo, state string) {
		raw, _ := json.Marshal(slo.RepoKVRecord{Owner: owner, Repo: repo, State: state})
		if _, err := bus.Put(ctx, events.BucketRepos, events.RepoKey(owner, repo), raw); err != nil {
			t.Fatalf("put repo state %s/%s=%s: %v", owner, repo, state, err)
		}
	}
	putRepoState("admin", "blank-starter-svc", slo.RepoStateBlank)
	putRepoState("admin", "detached-legacy-svc", slo.RepoStateDetached)
	putRepoState("admin", "python-ml-risk-svc", slo.RepoStateActive)

	var (
		mu       sync.Mutex
		received []topology.AlertSignal
		activeCh = make(chan topology.AlertSignal, 4)
	)
	reg := prometheus.NewRegistry()
	w, err := NewWatcher(Config{
		Bus:      bus,
		SLOEval:  slo.NewEvaluator(nil, bus),
		Registry: reg,
		OnAlert: func(_ context.Context, alert topology.AlertSignal) error {
			mu.Lock()
			received = append(received, alert)
			mu.Unlock()
			activeCh <- alert
			return nil
		},
	})
	if err != nil {
		t.Fatalf("NewWatcher: %v", err)
	}
	if err := w.Start(ctx); err != nil {
		t.Fatalf("Watcher.Start: %v", err)
	}
	defer func() { _ = w.Stop() }()

	// 1. Publish fatal ERROR logs and DRIFT/CRASH events for BOTH blank and detached repos.
	for _, repo := range []string{"blank-starter-svc", "detached-legacy-svc"} {
		_, err = bus.PublishJSON(ctx, events.LogLevelSubject("dev", "admin", repo, "error"), LogMessagePayload{
			Env:   "dev",
			Owner: "admin",
			Repo:  repo,
			Level: "error",
			Line:  "HTTP 500 Internal Server Error ZeroDivisionError",
		})
		if err != nil {
			t.Fatalf("publish log for %s: %v", repo, err)
		}
		_, err = bus.PublishJSON(ctx, "aiops.events.drift.dev.admin."+repo, PlatformEventPayload{
			Type:    "gitops_drift",
			Env:     "dev",
			Owner:   "admin",
			Repo:    repo,
			Drifted: true,
			Summary: "out-of-band replica mismatch",
		})
		if err != nil {
			t.Fatalf("publish drift event for %s: %v", repo, err)
		}
		if err := w.ProcessProbeResult(ctx, telemetry.ProbeResult{
			Env:        "dev",
			Owner:      "admin",
			Repo:       repo,
			URL:        "https://dev.demo.test/" + repo + "/livez",
			Up:         false,
			StatusCode: 503,
		}); err != nil {
			t.Fatalf("ProcessProbeResult(%s): %v", repo, err)
		}
	}

	// 2. Publish 1 error log for the ACTIVE repo to synchronize pull consumer processing.
	_, err = bus.PublishJSON(ctx, events.LogLevelSubject("dev", "admin", "python-ml-risk-svc", "error"), LogMessagePayload{
		Env:   "dev",
		Owner: "admin",
		Repo:  "python-ml-risk-svc",
		Level: "error",
		Pod:   "python-ml-risk-svc-7d9f-abc",
		Line:  "HTTP 500 ZeroDivisionError in /risk/score",
	})
	if err != nil {
		t.Fatalf("publish active log: %v", err)
	}

	select {
	case got := <-activeCh:
		if got.Repo != "python-ml-risk-svc" {
			t.Fatalf("expected only active repo alert, got alert for %q", got.Repo)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for active repo alert")
	}

	// Wait briefly to confirm no stray alerts arrive from blank/detached repos.
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(received) != 1 {
		t.Fatalf("expected exactly 1 alert (active repo only), got %d: %+v", len(received), received)
	}
	for _, a := range received {
		if a.Repo == "blank-starter-svc" || a.Repo == "detached-legacy-svc" {
			t.Fatalf("CRITICAL INVARIANT #10 VIOLATION: emitted false-alarm alert for paused repo %q", a.Repo)
		}
	}
	if w.PausedSkippedCount() < 4 {
		t.Fatalf("expected at least 4 paused repo skips recorded, got %d", w.PausedSkippedCount())
	}
}

func TestHeartbeatPublisherWritesToAIOPsHealthIncidentEngine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	bus := events.NewMemoryMock()
	if err := bus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}

	hb := NewHeartbeatPublisher(HeartbeatConfig{
		KV:         bus,
		InstanceID: "incident-engine-pod-0",
		Version:    "1.2.3",
		Interval:   25 * time.Millisecond,
	})

	done := make(chan error, 1)
	go func() {
		done <- hb.Run(ctx)
	}()

	time.Sleep(70 * time.Millisecond)
	cancel()
	<-done

	entry, err := bus.Get(context.Background(), events.BucketHealth, events.HealthKeyIncidentEngine)
	if err != nil {
		t.Fatalf("Get aiops_health/incident-engine: %v", err)
	}
	var payload HeartbeatPayload
	if err := json.Unmarshal(entry.Value, &payload); err != nil {
		t.Fatalf("unmarshal heartbeat: %v", err)
	}
	if payload.Service != events.HealthKeyIncidentEngine || payload.InstanceID != "incident-engine-pod-0" || !payload.ReadOnly {
		t.Fatalf("unexpected heartbeat payload: %+v", payload)
	}
	if entry.Revision < 2 {
		t.Fatalf("expected multiple heartbeat ticks (revision >= 2), got %d", entry.Revision)
	}
}

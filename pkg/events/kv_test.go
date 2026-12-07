package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestKVAll11BucketsSnapshotAndCASAndTTL(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	mock := NewMemoryMock(WithMockClock(clock), WithMockReplicas(3))
	defer func() { _ = mock.Close() }()

	if err := mock.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology: %v", err)
	}
	if !mock.TopologyEnsured() {
		t.Fatalf("expected TopologyEnsured() == true")
	}
	if len(mock.StreamConfigs()) != 4 {
		t.Fatalf("expected 4 streams, got %d", len(mock.StreamConfigs()))
	}
	if len(mock.KVConfigs()) != 11 {
		t.Fatalf("expected 11 KV buckets, got %d", len(mock.KVConfigs()))
	}

	// Populate all 7 health keys in aiops_health and 1 key in every other bucket.
	for _, hk := range AllHealthKeys() {
		if _, err := mock.Put(ctx, BucketHealth, hk, []byte(fmt.Sprintf(`{"status":"ok","key":%q}`, hk))); err != nil {
			t.Fatalf("put health key %s: %v", hk, err)
		}
	}
	for _, b := range AllKVBuckets() {
		if b == BucketHealth {
			continue
		}
		if _, err := mock.Put(ctx, b, "sample.key", []byte(`{"bucket":"`+b+`"}`)); err != nil {
			t.Fatalf("put bucket %s: %v", b, err)
		}
	}

	snap, err := mock.SnapshotAll(ctx)
	if err != nil {
		t.Fatalf("SnapshotAll: %v", err)
	}
	if len(snap.Buckets) != 11 {
		t.Fatalf("SnapshotAll bucket count = %d, want 11", len(snap.Buckets))
	}
	if len(snap.Buckets[BucketHealth]) != 7 {
		t.Fatalf("aiops_health snapshot count = %d, want 7", len(snap.Buckets[BucketHealth]))
	}
	if snap.HeadSeq < 7 {
		t.Fatalf("SnapshotAll HeadSeq = %d, want >= 7", snap.HeadSeq)
	}

	// Verify Create / Update CAS / DeleteRevision semantics.
	rev1, err := mock.Create(ctx, BucketDeployments, "prod.admin.svc", []byte(`{"v":1}`))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := mock.Create(ctx, BucketDeployments, "prod.admin.svc", []byte(`{"v":2}`)); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("duplicate Create err = %v, want ErrKeyExists", err)
	}
	if _, err := mock.Update(ctx, BucketDeployments, "prod.admin.svc", []byte(`{"v":2}`), rev1+99); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("stale Update err = %v, want ErrCASConflict", err)
	}
	rev2, err := mock.Update(ctx, BucketDeployments, "prod.admin.svc", []byte(`{"v":2}`), rev1)
	if err != nil || rev2 <= rev1 {
		t.Fatalf("valid Update failed: rev2=%d rev1=%d err=%v", rev2, rev1, err)
	}
	if err := mock.DeleteRevision(ctx, BucketDeployments, "prod.admin.svc", rev1); !errors.Is(err, ErrCASConflict) {
		t.Fatalf("stale DeleteRevision err = %v, want ErrCASConflict", err)
	}
	if err := mock.DeleteRevision(ctx, BucketDeployments, "prod.admin.svc", rev2); err != nil {
		t.Fatalf("valid DeleteRevision failed: %v", err)
	}
	if _, err := mock.Get(ctx, BucketDeployments, "prod.admin.svc"); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("Get after delete err = %v, want ErrKeyNotFound", err)
	}

	// Verify aiops_health 60s TTL (R-08).
	mu.Lock()
	now = now.Add(59 * time.Second)
	mu.Unlock()
	if _, err := mock.Get(ctx, BucketHealth, HealthKeyOrchestrator); err != nil {
		t.Fatalf("expected aiops_health key alive at 59s: %v", err)
	}

	mu.Lock()
	now = now.Add(2 * time.Second) // 61s elapsed
	mu.Unlock()
	if _, err := mock.Get(ctx, BucketHealth, HealthKeyOrchestrator); !errors.Is(err, ErrKeyNotFound) {
		t.Fatalf("expected aiops_health key expired at 61s, got %v", err)
	}
	keys, err := mock.Keys(ctx, BucketHealth)
	if err != nil || len(keys) != 0 {
		t.Fatalf("expected 0 active health keys after TTL expiry, got keys=%v err=%v", keys, err)
	}
}

func TestKVWatchLiveUpdates(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mock := NewMemoryMock()
	defer func() { _ = mock.Close() }()

	// Seed an initial key before Watch starts.
	if _, err := mock.Put(ctx, BucketDeployments, EnvRepoKey("dev", "admin", "go-gateway-svc"), []byte(`{"rev":"1"}`)); err != nil {
		t.Fatalf("seed put: %v", err)
	}
	// Seed a non-matching key in prod.
	if _, err := mock.Put(ctx, BucketDeployments, EnvRepoKey("prod", "admin", "go-gateway-svc"), []byte(`{"rev":"1"}`)); err != nil {
		t.Fatalf("seed prod put: %v", err)
	}

	watcher, err := mock.Watch(ctx, BucketDeployments, "dev.>")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}

	// 1. Initial snapshot entry for dev.admin.go-gateway-svc.
	select {
	case e := <-watcher.Updates():
		if e == nil || e.Key != "dev.admin.go-gateway-svc" || e.Operation != KVPut || string(e.Value) != `{"rev":"1"}` {
			t.Fatalf("unexpected initial watch entry: %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for initial watch entry")
	}

	// 2. Non-matching prod mutation must NOT trigger watcher; matching dev put and delete MUST trigger.
	_, _ = mock.Put(ctx, BucketDeployments, EnvRepoKey("prod", "admin", "node-orders-svc"), []byte(`{"rev":"2"}`))
	_, _ = mock.Put(ctx, BucketDeployments, EnvRepoKey("dev", "admin", "node-orders-svc"), []byte(`{"rev":"2"}`))
	_ = mock.Delete(ctx, BucketDeployments, EnvRepoKey("dev", "admin", "go-gateway-svc"))

	select {
	case e := <-watcher.Updates():
		if e.Key != "dev.admin.node-orders-svc" || e.Operation != KVPut {
			t.Fatalf("expected live put for dev.admin.node-orders-svc, got %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for live put watch event")
	}

	select {
	case e := <-watcher.Updates():
		if e.Key != "dev.admin.go-gateway-svc" || e.Operation != KVDelete {
			t.Fatalf("expected live delete for dev.admin.go-gateway-svc, got %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for live delete watch event")
	}

	if err := watcher.Stop(); err != nil {
		t.Fatalf("watcher.Stop: %v", err)
	}
	// Channel must be closed after Stop.
	select {
	case _, ok := <-watcher.Updates():
		if ok {
			t.Fatalf("expected watcher channel to be closed after Stop")
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for watcher channel close")
	}
}

func TestMapKVError(t *testing.T) {
	cases := []struct {
		in   error
		want error
	}{
		{jetstream.ErrBucketNotFound, ErrBucketNotFound},
		{jetstream.ErrKeyNotFound, ErrKeyNotFound},
		{jetstream.ErrKeyDeleted, ErrKeyNotFound},
		{jetstream.ErrKeyExists, ErrKeyExists},
		{jetstream.ErrKeyRevisionMismatch, ErrCASConflict},
		{jetstream.ErrStreamNotFound, ErrStreamNotFound},
	}
	for _, tc := range cases {
		got := mapKVError(tc.in)
		if !errors.Is(got, tc.want) {
			t.Errorf("mapKVError(%v) = %v, want %v", tc.in, got, tc.want)
		}
	}

	casErr := mapKVCASError(&jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamWrongLastSequence})
	if !errors.Is(casErr, ErrCASConflict) {
		t.Errorf("mapKVCASError(10071) = %v, want ErrCASConflict", casErr)
	}
	casErr2 := mapKVCASError(jetstream.ErrKeyRevisionMismatch)
	if !errors.Is(casErr2, ErrCASConflict) {
		t.Errorf("mapKVCASError(ErrKeyRevisionMismatch) = %v, want ErrCASConflict", casErr2)
	}
}

package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLeaseManagerLifecycleAndMonotonicTokens(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	mock := NewMemoryMock(WithMockClock(clock))
	defer func() { _ = mock.Close() }()
	lm := mock.Leases()

	key := TargetLeaseKey("prod", "admin", "go-gateway-svc")

	// 1. Acquire
	l1, err := lm.Acquire(ctx, key, "orch-pod-a:run-1", 120*time.Second)
	if err != nil {
		t.Fatalf("Acquire l1: %v", err)
	}
	if l1.Key != key || l1.HolderID != "orch-pod-a:run-1" || l1.FencingToken == 0 || l1.Revision != l1.FencingToken {
		t.Fatalf("unexpected l1: %+v", l1)
	}

	// Second contender blocked while active.
	if _, err := lm.Acquire(ctx, key, "orch-pod-b:run-2", 120*time.Second); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("contender Acquire err = %v, want ErrLeaseHeld", err)
	}

	// Get matches l1.
	got, err := lm.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.FencingToken != l1.FencingToken || got.HolderID != l1.HolderID {
		t.Fatalf("Get = %+v, want %+v", got, l1)
	}

	// 2. Renew advances Revision & FencingToken monotonically.
	mu.Lock()
	now = now.Add(30 * time.Second)
	mu.Unlock()

	l2, err := lm.Renew(ctx, l1, 120*time.Second)
	if err != nil {
		t.Fatalf("Renew l1: %v", err)
	}
	if l2.FencingToken <= l1.FencingToken || l2.Revision <= l1.Revision {
		t.Fatalf("expected strictly monotonic token on Renew: l2=%+v l1=%+v", l2, l1)
	}
	// Stale l1 cannot Renew or Release anymore.
	if _, err := lm.Renew(ctx, l1, 120*time.Second); !errors.Is(err, ErrLeaseNotOwned) {
		t.Fatalf("stale Renew err = %v, want ErrLeaseNotOwned", err)
	}
	if err := lm.Release(ctx, l1); !errors.Is(err, ErrLeaseNotOwned) {
		t.Fatalf("stale Release err = %v, want ErrLeaseNotOwned", err)
	}

	// 3. Release succeeds with latest lease.
	if err := lm.Release(ctx, l2); err != nil {
		t.Fatalf("Release l2: %v", err)
	}
	if _, err := lm.Get(ctx, key); !errors.Is(err, ErrLeaseNotFound) {
		t.Fatalf("Get after release err = %v, want ErrLeaseNotFound", err)
	}

	// 4. Re-Acquire gets strictly higher fencing token than l2!
	l3, err := lm.Acquire(ctx, key, "orch-pod-b:run-3", 120*time.Second)
	if err != nil {
		t.Fatalf("Acquire l3: %v", err)
	}
	if l3.FencingToken <= l2.FencingToken {
		t.Fatalf("expected l3.FencingToken (%d) > l2.FencingToken (%d)", l3.FencingToken, l2.FencingToken)
	}

	// 5. Supersede forcibly takes over with strictly higher fencing token and invalidates l3.
	l4, err := lm.Supersede(ctx, key, "orch-pod-c:emergency-rollback", "HITL emergency rollback", 120*time.Second)
	if err != nil {
		t.Fatalf("Supersede l4: %v", err)
	}
	if l4.FencingToken <= l3.FencingToken || l4.HolderID != "orch-pod-c:emergency-rollback" || l4.Reason != "HITL emergency rollback" {
		t.Fatalf("unexpected l4: %+v (prev l3=%+v)", l4, l3)
	}
	if _, err := lm.Renew(ctx, l3, 120*time.Second); !errors.Is(err, ErrLeaseNotOwned) {
		t.Fatalf("superseded holder Renew err = %v, want ErrLeaseNotOwned", err)
	}
	if err := lm.Release(ctx, l3); !errors.Is(err, ErrLeaseNotOwned) {
		t.Fatalf("superseded holder Release err = %v, want ErrLeaseNotOwned", err)
	}

	// Confirm l4 is still active after rejected l3 Release.
	gotAfter, err := lm.Get(ctx, key)
	if err != nil || gotAfter.HolderID != l4.HolderID || gotAfter.FencingToken != l4.FencingToken {
		t.Fatalf("Supersede lease damaged after rejected old Release: got=%+v err=%v", gotAfter, err)
	}

	// 6. Renew fails with ErrLeaseExpired when lease has expired (before bucket TTL purge).
	shortKey := TrainLeaseKey("train-99")
	shortLease, err := lm.Acquire(ctx, shortKey, "sync-pod-1:run-1", 10*time.Second)
	if err != nil {
		t.Fatalf("Acquire shortLease: %v", err)
	}
	mu.Lock()
	now = now.Add(15 * time.Second) // > 10s lease TTL, < 120s bucket TTL
	mu.Unlock()
	if _, err := lm.Renew(ctx, shortLease, 10*time.Second); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("Renew expired lease err = %v, want ErrLeaseExpired", err)
	}
}

func TestLeaseManagerConcurrentAcquireContention(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	mock := NewMemoryMock(WithMockClock(clock))
	defer func() { _ = mock.Close() }()
	lm := mock.Leases()

	key := TargetLeaseKey("stage", "admin", "node-orders-svc")

	// Phase A: 32 concurrent goroutines race to Acquire a fresh lease.
	const contenders = 32
	start := make(chan struct{})
	var wins atomic.Int32
	var heldErrs atomic.Int32
	var otherErrs atomic.Int32
	var winnerMu sync.Mutex
	var winner *Lease
	var wg sync.WaitGroup

	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			lease, err := lm.Acquire(ctx, key, fmt.Sprintf("pod-%d:run-1", id), 10*time.Second)
			if err == nil {
				wins.Add(1)
				winnerMu.Lock()
				winner = lease
				winnerMu.Unlock()
				return
			}
			if errors.Is(err, ErrLeaseHeld) {
				heldErrs.Add(1)
				return
			}
			otherErrs.Add(1)
		}(i)
	}

	close(start)
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("expected exactly 1 winner out of %d contenders, got %d (held=%d other=%d)",
			contenders, wins.Load(), heldErrs.Load(), otherErrs.Load())
	}
	if heldErrs.Load() != contenders-1 || otherErrs.Load() != 0 {
		t.Fatalf("expected %d ErrLeaseHeld and 0 other errors, got held=%d other=%d",
			contenders-1, heldErrs.Load(), otherErrs.Load())
	}
	firstToken := winner.FencingToken

	// Phase B: Advance clock past lease expiry (15s > 10s, < 120s bucket TTL) and
	// race 24 goroutines for atomic CAS expired-lease takeover.
	clockMu.Lock()
	now = now.Add(15 * time.Second)
	clockMu.Unlock()

	const takeoverContenders = 24
	start2 := make(chan struct{})
	var wins2 atomic.Int32
	var held2 atomic.Int32
	var other2 atomic.Int32
	var winner2 *Lease
	var wg2 sync.WaitGroup

	for i := 0; i < takeoverContenders; i++ {
		wg2.Add(1)
		go func(id int) {
			defer wg2.Done()
			<-start2
			lease, err := lm.Acquire(ctx, key, fmt.Sprintf("pod-%d:run-2", id), 60*time.Second)
			if err == nil {
				wins2.Add(1)
				winnerMu.Lock()
				winner2 = lease
				winnerMu.Unlock()
				return
			}
			if errors.Is(err, ErrLeaseHeld) {
				held2.Add(1)
				return
			}
			other2.Add(1)
		}(i)
	}

	close(start2)
	wg2.Wait()

	if wins2.Load() != 1 {
		t.Fatalf("expired takeover: expected exactly 1 winner, got %d (held=%d other=%d)",
			wins2.Load(), held2.Load(), other2.Load())
	}
	if held2.Load() != takeoverContenders-1 || other2.Load() != 0 {
		t.Fatalf("expired takeover: expected %d ErrLeaseHeld, got held=%d other=%d",
			takeoverContenders-1, held2.Load(), other2.Load())
	}
	if winner2.FencingToken <= firstToken {
		t.Fatalf("takeover fencing token (%d) must be strictly > firstToken (%d)", winner2.FencingToken, firstToken)
	}
}

func TestLeaseManagerValidationErrors(t *testing.T) {
	ctx := context.Background()
	mock := NewMemoryMock()
	defer func() { _ = mock.Close() }()
	lm := mock.Leases()

	if _, err := lm.Acquire(ctx, "", "holder", time.Minute); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("empty key Acquire = %v, want ErrInvalidLease", err)
	}
	if _, err := lm.Renew(ctx, nil, time.Minute); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("nil Renew = %v, want ErrInvalidLease", err)
	}
	if err := lm.Release(ctx, &Lease{}); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("empty Release = %v, want ErrInvalidLease", err)
	}
	if _, err := lm.Supersede(ctx, "", "h", "r", time.Minute); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("empty Supersede = %v, want ErrInvalidLease", err)
	}
	if _, err := lm.Get(ctx, ""); !errors.Is(err, ErrInvalidLease) {
		t.Fatalf("empty Get = %v, want ErrInvalidLease", err)
	}
}

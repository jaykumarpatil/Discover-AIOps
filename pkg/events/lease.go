package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// DefaultLeaseTTL is the default duration of a deploy or sync-train lease (01 §4.6).
const DefaultLeaseTTL = LeasesBucketTTL

// Lease sentinel errors.
var (
	ErrLeaseHeld     = errors.New("events: lease is currently held by another active owner")
	ErrLeaseNotFound = errors.New("events: lease not found")
	ErrLeaseNotOwned = errors.New("events: lease is not owned by caller or revision changed")
	ErrLeaseExpired  = errors.New("events: lease has expired")
	ErrInvalidLease  = errors.New("events: invalid lease parameters")
)

// Lease represents an exclusive distributed lock with a strictly monotonic fencing token
// backed by JetStream KV revisions in aiops_leases (01-research-and-blockers.md §4.6).
type Lease struct {
	Key          string    `json:"key"`           // "lease.<env>.<owner>.<repo>" or "train.<sync_train_id>"
	HolderID     string    `json:"holder_id"`     // "<pod_name>:<run_id>"
	FencingToken uint64    `json:"fencing_token"` // strictly monotonic JetStream KV revision
	Revision     uint64    `json:"revision"`      // underlying KV CAS revision
	AcquiredAt   time.Time `json:"acquired_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	Reason       string    `json:"reason,omitempty"`
}

// IsExpired reports whether the lease has reached or passed its expiry timestamp at now.
func (l *Lease) IsExpired(now time.Time) bool {
	if l == nil {
		return true
	}
	return !l.ExpiresAt.After(now)
}

// LeaseManager coordinates exclusive per-target deploy and sync-train leases using
// atomic CAS operations over the aiops_leases KV bucket.
type LeaseManager interface {
	Acquire(ctx context.Context, key, holderID string, ttl time.Duration) (*Lease, error)
	Renew(ctx context.Context, lease *Lease, ttl time.Duration) (*Lease, error)
	Release(ctx context.Context, lease *Lease) error
	Supersede(ctx context.Context, key, newHolderID, reason string, ttl time.Duration) (*Lease, error)
	Get(ctx context.Context, key string) (*Lease, error)
}

// LeaseOption configures KVLeaseManager.
type LeaseOption func(*KVLeaseManager)

// WithLeaseClock overrides the clock used for lease acquisition and expiry checks (useful in tests).
func WithLeaseClock(fn func() time.Time) LeaseOption {
	return func(m *KVLeaseManager) {
		if fn != nil {
			m.nowFn = fn
		}
	}
}

// KVLeaseManager implements LeaseManager using atomic KV Create/Update/DeleteRevision CAS
// over BucketLeases ("aiops_leases"). Works identically on live *Client and *MemoryMock.
type KVLeaseManager struct {
	kv     KVStore
	bucket string
	nowFn  func() time.Time
}

var _ LeaseManager = (*KVLeaseManager)(nil)

// NewKVLeaseManager creates a LeaseManager backed by the provided KVStore.
func NewKVLeaseManager(kv KVStore, opts ...LeaseOption) *KVLeaseManager {
	m := &KVLeaseManager{
		kv:     kv,
		bucket: BucketLeases,
		nowFn:  func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	return m
}

func (m *KVLeaseManager) now() time.Time {
	return m.nowFn().UTC()
}

// Acquire exclusively claims key for holderID for ttl. If an active unexpired lease
// already exists, ErrLeaseHeld is returned. If an expired lease exists, a single
// contender atomically takes over via KV CAS Update and receives a strictly higher
// FencingToken.
func (m *KVLeaseManager) Acquire(ctx context.Context, key, holderID string, ttl time.Duration) (*Lease, error) {
	if key == "" || holderID == "" {
		return nil, fmt.Errorf("%w: key and holderID are required", ErrInvalidLease)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}

	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		now := m.now()
		candidate := Lease{
			Key:        key,
			HolderID:   holderID,
			AcquiredAt: now,
			ExpiresAt:  now.Add(ttl),
		}
		raw, err := json.Marshal(candidate)
		if err != nil {
			return nil, fmt.Errorf("events: marshal lease %s: %w", key, err)
		}

		rev, err := m.kv.Create(ctx, m.bucket, key, raw)
		if err == nil {
			candidate.Revision = rev
			candidate.FencingToken = rev
			return &candidate, nil
		}
		if !errors.Is(err, ErrKeyExists) {
			return nil, err
		}

		// Key exists: inspect whether the current holder's lease is still active or expired.
		entry, getErr := m.kv.Get(ctx, m.bucket, key)
		if getErr != nil {
			if errors.Is(getErr, ErrKeyNotFound) {
				// Concurrently deleted between Create and Get; retry Create.
				continue
			}
			return nil, getErr
		}

		existing, unmarshalErr := decodeLeaseEntry(entry)
		if unmarshalErr == nil && !existing.IsExpired(now) {
			return nil, fmt.Errorf("%w: key=%s holder=%s expires_at=%s",
				ErrLeaseHeld, key, existing.HolderID, existing.ExpiresAt.Format(time.RFC3339))
		}

		// Existing lease is expired (or malformed): attempt atomic CAS takeover.
		rev, updErr := m.kv.Update(ctx, m.bucket, key, raw, entry.Revision)
		if updErr == nil {
			candidate.Revision = rev
			candidate.FencingToken = rev
			return &candidate, nil
		}
		if errors.Is(updErr, ErrCASConflict) {
			// Another concurrent contender won the CAS race.
			return nil, fmt.Errorf("%w: key=%s lost expired-lease CAS race", ErrLeaseHeld, key)
		}
		return nil, updErr
	}

	return nil, fmt.Errorf("%w: key=%s contended during acquisition", ErrLeaseHeld, key)
}

// Renew extends an active lease owned by the caller using CAS on lease.Revision.
// Returns ErrLeaseNotOwned if superseded or modified, and ErrLeaseExpired if expired.
func (m *KVLeaseManager) Renew(ctx context.Context, lease *Lease, ttl time.Duration) (*Lease, error) {
	if lease == nil || lease.Key == "" || lease.HolderID == "" || lease.Revision == 0 {
		return nil, fmt.Errorf("%w: valid lease with key, holderID, and revision is required", ErrInvalidLease)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}

	entry, err := m.kv.Get(ctx, m.bucket, lease.Key)
	if err != nil {
		if errors.Is(err, ErrKeyNotFound) {
			return nil, fmt.Errorf("%w: key=%s", ErrLeaseNotFound, lease.Key)
		}
		return nil, err
	}

	cur, err := decodeLeaseEntry(entry)
	if err != nil {
		return nil, err
	}
	if cur.HolderID != lease.HolderID || entry.Revision != lease.Revision {
		return nil, fmt.Errorf("%w: key=%s expected holder=%s rev=%d, actual holder=%s rev=%d",
			ErrLeaseNotOwned, lease.Key, lease.HolderID, lease.Revision, cur.HolderID, entry.Revision)
	}

	now := m.now()
	if cur.IsExpired(now) {
		return nil, fmt.Errorf("%w: key=%s expired at %s", ErrLeaseExpired, lease.Key, cur.ExpiresAt.Format(time.RFC3339))
	}

	renewed := Lease{
		Key:        lease.Key,
		HolderID:   lease.HolderID,
		AcquiredAt: cur.AcquiredAt,
		ExpiresAt:  now.Add(ttl),
		Reason:     cur.Reason,
	}
	raw, err := json.Marshal(renewed)
	if err != nil {
		return nil, fmt.Errorf("events: marshal renewed lease %s: %w", lease.Key, err)
	}

	newRev, err := m.kv.Update(ctx, m.bucket, lease.Key, raw, lease.Revision)
	if err != nil {
		if errors.Is(err, ErrCASConflict) {
			return nil, fmt.Errorf("%w: %v", ErrLeaseNotOwned, err)
		}
		return nil, err
	}
	renewed.Revision = newRev
	renewed.FencingToken = newRev
	return &renewed, nil
}

// Release atomically releases a lease owned by the caller, refusing to delete a lease
// that was already superseded or modified by another holder.
func (m *KVLeaseManager) Release(ctx context.Context, lease *Lease) error {
	if lease == nil || lease.Key == "" || lease.HolderID == "" || lease.Revision == 0 {
		return fmt.Errorf("%w: valid lease with key, holderID, and revision is required", ErrInvalidLease)
	}

	entry, err := m.kv.Get(ctx, m.bucket, lease.Key)
	if err != nil {
		if errors.Is(err, ErrKeyNotFound) {
			return fmt.Errorf("%w: key=%s", ErrLeaseNotFound, lease.Key)
		}
		return err
	}

	cur, err := decodeLeaseEntry(entry)
	if err != nil {
		return err
	}
	if cur.HolderID != lease.HolderID || entry.Revision != lease.Revision {
		return fmt.Errorf("%w: key=%s expected holder=%s rev=%d, actual holder=%s rev=%d",
			ErrLeaseNotOwned, lease.Key, lease.HolderID, lease.Revision, cur.HolderID, entry.Revision)
	}

	if casDel, ok := m.kv.(kvCASDeleter); ok {
		if err := casDel.DeleteRevision(ctx, m.bucket, lease.Key, lease.Revision); err != nil {
			if errors.Is(err, ErrCASConflict) {
				return fmt.Errorf("%w: %v", ErrLeaseNotOwned, err)
			}
			if errors.Is(err, ErrKeyNotFound) {
				return fmt.Errorf("%w: key=%s", ErrLeaseNotFound, lease.Key)
			}
			return err
		}
		return nil
	}

	if err := m.kv.Delete(ctx, m.bucket, lease.Key); err != nil {
		if errors.Is(err, ErrKeyNotFound) {
			return fmt.Errorf("%w: key=%s", ErrLeaseNotFound, lease.Key)
		}
		return err
	}
	return nil
}

// Supersede forcibly claims key for newHolderID (e.g., emergency rollback or HITL override),
// advancing the CAS revision and minting a strictly higher FencingToken so the previous
// holder's stale mutations and Renew/Release calls are rejected.
func (m *KVLeaseManager) Supersede(ctx context.Context, key, newHolderID, reason string, ttl time.Duration) (*Lease, error) {
	if key == "" || newHolderID == "" {
		return nil, fmt.Errorf("%w: key and newHolderID are required", ErrInvalidLease)
	}
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}

	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		now := m.now()
		candidate := Lease{
			Key:        key,
			HolderID:   newHolderID,
			AcquiredAt: now,
			ExpiresAt:  now.Add(ttl),
			Reason:     reason,
		}
		raw, err := json.Marshal(candidate)
		if err != nil {
			return nil, fmt.Errorf("events: marshal supersede lease %s: %w", key, err)
		}

		entry, getErr := m.kv.Get(ctx, m.bucket, key)
		if getErr != nil {
			if errors.Is(getErr, ErrKeyNotFound) {
				rev, createErr := m.kv.Create(ctx, m.bucket, key, raw)
				if createErr == nil {
					candidate.Revision = rev
					candidate.FencingToken = rev
					return &candidate, nil
				}
				if errors.Is(createErr, ErrKeyExists) {
					continue
				}
				return nil, createErr
			}
			return nil, getErr
		}

		rev, updErr := m.kv.Update(ctx, m.bucket, key, raw, entry.Revision)
		if updErr == nil {
			candidate.Revision = rev
			candidate.FencingToken = rev
			return &candidate, nil
		}
		if errors.Is(updErr, ErrCASConflict) {
			continue
		}
		return nil, updErr
	}

	return nil, fmt.Errorf("%w: key=%s supersede exceeded retry budget", ErrCASConflict, key)
}

// Get returns the current lease stored at key, or ErrLeaseNotFound if absent.
func (m *KVLeaseManager) Get(ctx context.Context, key string) (*Lease, error) {
	if key == "" {
		return nil, fmt.Errorf("%w: key is required", ErrInvalidLease)
	}
	entry, err := m.kv.Get(ctx, m.bucket, key)
	if err != nil {
		if errors.Is(err, ErrKeyNotFound) {
			return nil, fmt.Errorf("%w: key=%s", ErrLeaseNotFound, key)
		}
		return nil, err
	}
	return decodeLeaseEntry(entry)
}

func decodeLeaseEntry(entry *KVEntry) (*Lease, error) {
	var l Lease
	if err := json.Unmarshal(entry.Value, &l); err != nil {
		return nil, fmt.Errorf("events: decode lease %s: %w", entry.Key, err)
	}
	if l.Key == "" {
		l.Key = entry.Key
	}
	l.Revision = entry.Revision
	l.FencingToken = entry.Revision
	return &l, nil
}

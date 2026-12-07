package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Sentinel errors returned uniformly by live JetStream Client and MemoryMock.
var (
	ErrBucketNotFound = errors.New("events: kv bucket not found")
	ErrKeyNotFound    = errors.New("events: kv key not found")
	ErrKeyExists      = errors.New("events: kv key already exists")
	ErrCASConflict    = errors.New("events: kv compare-and-swap revision mismatch")
	ErrStreamNotFound = errors.New("events: jetstream stream not found")
	ErrClosed         = errors.New("events: client is closed")
)

// Message represents a published or retrieved JetStream message.
type Message struct {
	Subject   string            `json:"subject"`
	Data      []byte            `json:"data"`
	Headers   map[string]string `json:"headers,omitempty"`
	Sequence  uint64            `json:"sequence"`
	Timestamp time.Time         `json:"timestamp"`
	Stream    string            `json:"stream,omitempty"`
}

// PublishAck describes the JetStream acknowledgement of a published message.
type PublishAck struct {
	Stream   string `json:"stream"`
	Sequence uint64 `json:"sequence"`
}

// KVOperation identifies the mutation type of a KVEntry.
type KVOperation string

const (
	KVPut    KVOperation = "put"
	KVDelete KVOperation = "delete"
	KVPurge  KVOperation = "purge"
)

// KVEntry is a snapshot or watch update for a single JetStream KV key.
type KVEntry struct {
	Bucket    string      `json:"bucket"`
	Key       string      `json:"key"`
	Value     []byte      `json:"value"`
	Revision  uint64      `json:"revision"`
	Created   time.Time   `json:"created"`
	Operation KVOperation `json:"operation"`
}

// KVWatcher streams live updates from a KV bucket.
type KVWatcher interface {
	// Updates yields non-nil KVEntry values (initial snapshot followed by live mutations)
	// and closes when Stop is called or the watch context is cancelled.
	Updates() <-chan *KVEntry
	// Stop terminates the watch subscription and releases resources.
	Stop() error
}

// FullSnapshot captures all canonical KV buckets at a point in time for UI hydration.
type FullSnapshot struct {
	Buckets map[string]map[string]*KVEntry `json:"buckets"`
	HeadSeq uint64                         `json:"head_seq"`
	TakenAt time.Time                      `json:"taken_at"`
}

// Publisher publishes DLP-scrubbed messages onto JetStream streams.
type Publisher interface {
	Publish(ctx context.Context, subject string, data []byte, headers ...map[string]string) (*PublishAck, error)
	PublishJSON(ctx context.Context, subject string, v any, headers ...map[string]string) (*PublishAck, error)
}

// KVStore defines the key-value operations implemented by both live JetStream KV
// and in-memory MemoryMock.
type KVStore interface {
	Keys(ctx context.Context, bucket string) ([]string, error)
	Get(ctx context.Context, bucket, key string) (*KVEntry, error)
	Put(ctx context.Context, bucket, key string, value []byte) (uint64, error)
	Create(ctx context.Context, bucket, key string, value []byte) (uint64, error)
	Update(ctx context.Context, bucket, key string, value []byte, expectedRev uint64) (uint64, error)
	Delete(ctx context.Context, bucket, key string) error
	SnapshotBucket(ctx context.Context, bucket string) (map[string]*KVEntry, error)
	SnapshotAll(ctx context.Context) (*FullSnapshot, error)
	Watch(ctx context.Context, bucket, pattern string) (KVWatcher, error)
}

// kvCASDeleter is an optional extension implemented by Client and MemoryMock so
// LeaseManager.Release performs atomic compare-and-delete on the exact revision.
type kvCASDeleter interface {
	DeleteRevision(ctx context.Context, bucket, key string, expectedRev uint64) error
}

// Bus is the unified eventing, KV state, log tailing, and distributed lease interface
// implemented by both live NATS JetStream (*Client) and offline (*MemoryMock).
type Bus interface {
	Publisher
	KVStore
	EnsureTopology(ctx context.Context) error
	Consume(ctx context.Context, opts ConsumerOptions, handler ConsumeHandler) (Subscription, error)
	TailLogs(ctx context.Context, subject string, limit int) ([]Message, error)
	Leases() LeaseManager
	Close() error
}

// ClientConfig configures a live NATS JetStream Client.
type ClientConfig struct {
	URL         string
	Name        string
	Replicas    int
	Scrubber    *telemetry.Scrubber
	NATSOptions []nats.Option
	// Conn optionally injects an already-established *nats.Conn.
	// When supplied, Close() does not close the caller-owned connection unless OwnsConn is true.
	Conn     *nats.Conn
	OwnsConn bool
}

// Client is the live NATS JetStream implementation of Bus using the modern
// github.com/nats-io/nats.go/jetstream package.
type Client struct {
	nc       *nats.Conn
	ownsConn bool
	js       jetstream.JetStream
	scrubber *telemetry.Scrubber
	replicas int
	leases   LeaseManager

	mu      sync.RWMutex
	buckets map[string]jetstream.KeyValue
	closed  bool
}

var _ Bus = (*Client)(nil)
var _ kvCASDeleter = (*Client)(nil)

// NewClient connects to NATS (or wraps cfg.Conn) and initializes modern JetStream
// via jetstream.New(nc).
func NewClient(cfg ClientConfig) (*Client, error) {
	nc := cfg.Conn
	ownsConn := cfg.OwnsConn

	if nc == nil {
		url := cfg.URL
		if url == "" {
			url = nats.DefaultURL
		}
		opts := make([]nats.Option, 0, len(cfg.NATSOptions)+1)
		if cfg.Name != "" {
			opts = append(opts, nats.Name(cfg.Name))
		}
		opts = append(opts, cfg.NATSOptions...)

		var err error
		nc, err = nats.Connect(url, opts...)
		if err != nil {
			return nil, fmt.Errorf("events: connect nats (%s): %w", url, err)
		}
		ownsConn = true
	}

	js, err := jetstream.New(nc)
	if err != nil {
		if ownsConn {
			nc.Close()
		}
		return nil, fmt.Errorf("events: init jetstream: %w", err)
	}

	scrubber := cfg.Scrubber
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}

	replicas := cfg.Replicas
	if replicas < 1 {
		replicas = 1
	}

	c := &Client{
		nc:       nc,
		ownsConn: ownsConn,
		js:       js,
		scrubber: scrubber,
		replicas: replicas,
		buckets:  make(map[string]jetstream.KeyValue, len(AllKVBuckets())),
	}
	c.leases = NewKVLeaseManager(c)
	return c, nil
}

// JetStream returns the underlying modern jetstream.JetStream context.
func (c *Client) JetStream() jetstream.JetStream {
	return c.js
}

// Conn returns the underlying *nats.Conn.
func (c *Client) Conn() *nats.Conn {
	return c.nc
}

// Scrubber returns the DLP Scrubber enforced on Boundary #2 publishes.
func (c *Client) Scrubber() *telemetry.Scrubber {
	return c.scrubber
}

// Leases returns the distributed CAS LeaseManager backed by aiops_leases.
func (c *Client) Leases() LeaseManager {
	return c.leases
}

// EnsureTopology idempotently provisions all 4 canonical JetStream streams
// (including AIOPS_LOGS 6h/1GB ring buffer limits) and all 11 KV buckets
// (including aiops_health 60s TTL per R-08).
func (c *Client) EnsureTopology(ctx context.Context) error {
	if err := c.checkOpen(); err != nil {
		return err
	}

	for _, sc := range DefaultStreamConfigs(c.replicas) {
		if _, err := c.js.CreateOrUpdateStream(ctx, sc); err != nil {
			return fmt.Errorf("events: ensure stream %s: %w", sc.Name, err)
		}
	}

	for _, kvc := range DefaultKVConfigs(c.replicas) {
		kv, err := c.js.CreateOrUpdateKeyValue(ctx, kvc)
		if err != nil {
			return fmt.Errorf("events: ensure kv bucket %s: %w", kvc.Bucket, err)
		}
		c.mu.Lock()
		c.buckets[kvc.Bucket] = kv
		c.mu.Unlock()
	}

	return nil
}

// Close marks the client closed and drains/closes the underlying NATS connection if owned.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()

	if c.ownsConn && c.nc != nil {
		c.nc.Close()
	}
	return nil
}

func (c *Client) checkOpen() error {
	c.mu.RLock()
	closed := c.closed
	c.mu.RUnlock()
	if closed {
		return ErrClosed
	}
	return nil
}

func (c *Client) getBucket(ctx context.Context, name string) (jetstream.KeyValue, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	c.mu.RLock()
	kv, ok := c.buckets[name]
	c.mu.RUnlock()
	if ok {
		return kv, nil
	}

	kv, err := c.js.KeyValue(ctx, name)
	if err != nil {
		return nil, mapKVError(err)
	}
	c.mu.Lock()
	c.buckets[name] = kv
	c.mu.Unlock()
	return kv, nil
}

// Keys lists all active keys in the given KV bucket.
func (c *Client) Keys(ctx context.Context, bucket string) ([]string, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return nil, err
	}
	keys, err := kv.Keys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return nil, nil
		}
		return nil, mapKVError(err)
	}
	return keys, nil
}

// Get retrieves the latest entry for key in bucket.
func (c *Client) Get(ctx context.Context, bucket, key string) (*KVEntry, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return nil, err
	}
	entry, err := kv.Get(ctx, key)
	if err != nil {
		return nil, mapKVError(err)
	}
	return fromJSEntry(entry), nil
}

// Put unconditionally sets key in bucket and returns the new revision.
func (c *Client) Put(ctx context.Context, bucket, key string, value []byte) (uint64, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Put(ctx, key, value)
	if err != nil {
		return 0, mapKVError(err)
	}
	return rev, nil
}

// Create atomically inserts key only if it does not currently exist.
func (c *Client) Create(ctx context.Context, bucket, key string, value []byte) (uint64, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Create(ctx, key, value)
	if err != nil {
		return 0, mapKVError(err)
	}
	return rev, nil
}

// Update atomically replaces key only if its current revision equals expectedRev.
func (c *Client) Update(ctx context.Context, bucket, key string, value []byte, expectedRev uint64) (uint64, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return 0, err
	}
	rev, err := kv.Update(ctx, key, value, expectedRev)
	if err != nil {
		return 0, mapKVCASError(err)
	}
	return rev, nil
}

// Delete places a delete marker for key in bucket.
func (c *Client) Delete(ctx context.Context, bucket, key string) error {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return err
	}
	if err := kv.Delete(ctx, key); err != nil {
		return mapKVError(err)
	}
	return nil
}

// DeleteRevision atomically deletes key only if its latest revision matches expectedRev.
func (c *Client) DeleteRevision(ctx context.Context, bucket, key string, expectedRev uint64) error {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return err
	}
	if err := kv.Delete(ctx, key, jetstream.LastRevision(expectedRev)); err != nil {
		return mapKVCASError(err)
	}
	return nil
}

// SnapshotBucket returns a point-in-time map of all active keys and entries in bucket.
func (c *Client) SnapshotBucket(ctx context.Context, bucket string) (map[string]*KVEntry, error) {
	keys, err := c.Keys(ctx, bucket)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*KVEntry, len(keys))
	for _, k := range keys {
		entry, err := c.Get(ctx, bucket, k)
		if err != nil {
			if errors.Is(err, ErrKeyNotFound) {
				continue
			}
			return nil, err
		}
		out[k] = entry
	}
	return out, nil
}

// SnapshotAll returns a point-in-time snapshot across all 11 canonical KV buckets.
func (c *Client) SnapshotAll(ctx context.Context) (*FullSnapshot, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	snap := &FullSnapshot{
		Buckets: make(map[string]map[string]*KVEntry, len(AllKVBuckets())),
		TakenAt: time.Now().UTC(),
	}
	for _, b := range AllKVBuckets() {
		entries, err := c.SnapshotBucket(ctx, b)
		if err != nil {
			if errors.Is(err, ErrBucketNotFound) {
				snap.Buckets[b] = map[string]*KVEntry{}
				continue
			}
			return nil, fmt.Errorf("events: snapshot bucket %s: %w", b, err)
		}
		for _, e := range entries {
			if e.Revision > snap.HeadSeq {
				snap.HeadSeq = e.Revision
			}
		}
		snap.Buckets[b] = entries
	}
	return snap, nil
}

// Watch subscribes to initial and live updates for keys matching pattern in bucket.
// An empty pattern defaults to ">" (all keys).
func (c *Client) Watch(ctx context.Context, bucket, pattern string) (KVWatcher, error) {
	kv, err := c.getBucket(ctx, bucket)
	if err != nil {
		return nil, err
	}
	if pattern == "" {
		pattern = ">"
	}
	w, err := kv.Watch(ctx, pattern)
	if err != nil {
		return nil, mapKVError(err)
	}
	return newJSKVWatcher(ctx, w), nil
}

type jsKVWatcher struct {
	w      jetstream.KeyWatcher
	ch     chan *KVEntry
	cancel context.CancelFunc
	once   sync.Once
}

func newJSKVWatcher(ctx context.Context, w jetstream.KeyWatcher) *jsKVWatcher {
	wCtx, cancel := context.WithCancel(ctx)
	adapter := &jsKVWatcher{
		w:      w,
		ch:     make(chan *KVEntry, 64),
		cancel: cancel,
	}
	go adapter.pump(wCtx)
	return adapter
}

func (a *jsKVWatcher) pump(ctx context.Context) {
	defer close(a.ch)
	defer func() { _ = a.w.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return
		case entry, ok := <-a.w.Updates():
			if !ok {
				return
			}
			if entry == nil {
				continue
			}
			converted := fromJSEntry(entry)
			select {
			case a.ch <- converted:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (a *jsKVWatcher) Updates() <-chan *KVEntry {
	return a.ch
}

func (a *jsKVWatcher) Stop() error {
	var err error
	a.once.Do(func() {
		a.cancel()
		err = a.w.Stop()
	})
	return err
}

func fromJSEntry(e jetstream.KeyValueEntry) *KVEntry {
	var op KVOperation
	switch e.Operation() {
	case jetstream.KeyValueDelete:
		op = KVDelete
	case jetstream.KeyValuePurge:
		op = KVPurge
	default:
		op = KVPut
	}
	val := make([]byte, len(e.Value()))
	copy(val, e.Value())
	return &KVEntry{
		Bucket:    e.Bucket(),
		Key:       e.Key(),
		Value:     val,
		Revision:  e.Revision(),
		Created:   e.Created().UTC(),
		Operation: op,
	}
}

func mapKVError(err error) error {
	if err == nil {
		return nil
	}
	// Check ErrKeyRevisionMismatch before ErrKeyExists because nats.go's ErrKeyExists
	// matches JetStream error code 10071 broadly on single-replica streams.
	switch {
	case errors.Is(err, jetstream.ErrBucketNotFound):
		return fmt.Errorf("%w: %v", ErrBucketNotFound, err)
	case errors.Is(err, jetstream.ErrKeyNotFound), errors.Is(err, jetstream.ErrKeyDeleted):
		return fmt.Errorf("%w: %v", ErrKeyNotFound, err)
	case errors.Is(err, jetstream.ErrKeyRevisionMismatch):
		return fmt.Errorf("%w: %v", ErrCASConflict, err)
	case errors.Is(err, jetstream.ErrKeyExists):
		return fmt.Errorf("%w: %v", ErrKeyExists, err)
	case errors.Is(err, jetstream.ErrStreamNotFound):
		return fmt.Errorf("%w: %v", ErrStreamNotFound, err)
	}
	return err
}

func mapKVCASError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, jetstream.ErrKeyRevisionMismatch) {
		return fmt.Errorf("%w: %v", ErrCASConflict, err)
	}
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence {
		return fmt.Errorf("%w: %v", ErrCASConflict, err)
	}
	return mapKVError(err)
}

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/nats-io/nats.go/jetstream"
)

// MockOption configures a MemoryMock instance.
type MockOption func(*MemoryMock)

// WithMockScrubber configures a custom DLP Scrubber for Boundary #2 publish enforcement.
func WithMockScrubber(s *telemetry.Scrubber) MockOption {
	return func(m *MemoryMock) {
		if s != nil {
			m.scrubber = s
		}
	}
}

// WithMockClock configures a deterministic clock used for KV TTLs, timestamps, and leases.
func WithMockClock(fn func() time.Time) MockOption {
	return func(m *MemoryMock) {
		if fn != nil {
			m.nowFn = fn
		}
	}
}

// WithMockReplicas configures the replica count recorded in DefaultStreamConfigs/DefaultKVConfigs.
func WithMockReplicas(replicas int) MockOption {
	return func(m *MemoryMock) {
		if replicas >= 1 {
			m.replicas = replicas
		}
	}
}

type mockStream struct {
	cfg      jetstream.StreamConfig
	messages []Message
	nextSeq  uint64
	bytes    int64
	subs     map[uint64]*mockSubscription
	cursors  map[string]uint64 // durable name -> last delivered sequence
}

type mockKVRecord struct {
	entry     KVEntry
	expiresAt time.Time
}

type mockBucket struct {
	cfg      jetstream.KeyValueConfig
	records  map[string]*mockKVRecord
	nextRev  uint64
	watchers map[uint64]*mockKVWatcher
}

// MemoryMock is a thread-safe, race-free in-memory implementation of Bus, KVStore,
// Publisher, Consume, TailLogs, and LeaseManager for fast offline unit tests.
type MemoryMock struct {
	mu              sync.RWMutex
	scrubber        *telemetry.Scrubber
	nowFn           func() time.Time
	replicas        int
	streams         map[string]*mockStream
	buckets         map[string]*mockBucket
	leases          *KVLeaseManager
	topologyEnsured bool
	nextSubID       uint64
	nextWatchID     uint64
	closed          bool
}

var _ Bus = (*MemoryMock)(nil)
var _ kvCASDeleter = (*MemoryMock)(nil)

// NewMemoryMock creates a ready-to-use in-memory Bus with all 4 canonical streams
// and 11 canonical KV buckets initialized.
func NewMemoryMock(opts ...MockOption) *MemoryMock {
	m := &MemoryMock{
		scrubber: telemetry.NewScrubber(),
		nowFn:    func() time.Time { return time.Now().UTC() },
		replicas: 1,
		streams:  make(map[string]*mockStream, 4),
		buckets:  make(map[string]*mockBucket, 11),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	m.initTopologyLocked()
	m.leases = NewKVLeaseManager(m, WithLeaseClock(m.now))
	return m
}

func (m *MemoryMock) now() time.Time {
	return m.nowFn().UTC()
}

func (m *MemoryMock) initTopologyLocked() {
	for _, sc := range DefaultStreamConfigs(m.replicas) {
		if existing, ok := m.streams[sc.Name]; ok {
			existing.cfg = sc
		} else {
			m.streams[sc.Name] = &mockStream{
				cfg:     sc,
				subs:    make(map[uint64]*mockSubscription),
				cursors: make(map[string]uint64),
			}
		}
	}
	for _, kvc := range DefaultKVConfigs(m.replicas) {
		if existing, ok := m.buckets[kvc.Bucket]; ok {
			existing.cfg = kvc
		} else {
			m.buckets[kvc.Bucket] = &mockBucket{
				cfg:      kvc,
				records:  make(map[string]*mockKVRecord),
				watchers: make(map[uint64]*mockKVWatcher),
			}
		}
	}
}

// EnsureTopology idempotently ensures all 4 streams and 11 KV buckets exist in memory.
func (m *MemoryMock) EnsureTopology(ctx context.Context) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	m.initTopologyLocked()
	m.topologyEnsured = true
	return nil
}

// TopologyEnsured reports whether EnsureTopology was explicitly invoked.
func (m *MemoryMock) TopologyEnsured() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.topologyEnsured
}

// StreamConfigs returns a copy of all provisioned stream configurations (for assertions).
func (m *MemoryMock) StreamConfigs() map[string]jetstream.StreamConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]jetstream.StreamConfig, len(m.streams))
	for name, s := range m.streams {
		out[name] = s.cfg
	}
	return out
}

// KVConfigs returns a copy of all provisioned KV bucket configurations (for assertions).
func (m *MemoryMock) KVConfigs() map[string]jetstream.KeyValueConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]jetstream.KeyValueConfig, len(m.buckets))
	for name, b := range m.buckets {
		out[name] = b.cfg
	}
	return out
}

// Messages returns a snapshot of messages currently retained in stream (for assertions).
func (m *MemoryMock) Messages(stream string) []Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	s, ok := m.streams[stream]
	if !ok {
		return nil
	}
	out := make([]Message, len(s.messages))
	for i, msg := range s.messages {
		out[i] = cloneMessage(msg)
	}
	return out
}

// Scrubber returns the Boundary #2 DLP Scrubber attached to the mock.
func (m *MemoryMock) Scrubber() *telemetry.Scrubber {
	return m.scrubber
}

// Leases returns the CAS LeaseManager backed by this mock's aiops_leases bucket.
func (m *MemoryMock) Leases() LeaseManager {
	return m.leases
}

// Close shuts down all active subscriptions and KV watchers cleanly.
func (m *MemoryMock) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true

	var subs []*mockSubscription
	for _, s := range m.streams {
		for _, sub := range s.subs {
			subs = append(subs, sub)
		}
		clear(s.subs)
	}
	var watchers []*mockKVWatcher
	for _, b := range m.buckets {
		for _, w := range b.watchers {
			watchers = append(watchers, w)
		}
		clear(b.watchers)
	}
	m.mu.Unlock()

	for _, sub := range subs {
		_ = sub.Stop()
	}
	for _, w := range watchers {
		w.closeLockedSafe()
	}
	return nil
}

// Publish enforces Boundary #2 DLP scrubbing, injects W3C trace headers, appends the
// message to the matching stream, and delivers it to matching active pull consumers.
func (m *MemoryMock) Publish(ctx context.Context, subject string, data []byte, headers ...map[string]string) (*PublishAck, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if subject == "" {
		return nil, fmt.Errorf("events: publish subject is required")
	}

	streamName, ok := StreamForSubject(subject)
	if !ok {
		return nil, fmt.Errorf("%w: no stream matches subject %q", ErrStreamNotFound, subject)
	}

	scrubbed := ScrubPublishPayload(m.scrubber, data)
	mergedHeaders := InjectTraceHeaders(ctx, headers...)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	s, exists := m.streams[streamName]
	if !exists {
		m.mu.Unlock()
		return nil, fmt.Errorf("%w: %s", ErrStreamNotFound, streamName)
	}

	now := m.now()
	s.nextSeq++
	payloadCopy := make([]byte, len(scrubbed))
	copy(payloadCopy, scrubbed)

	msg := Message{
		Subject:   subject,
		Data:      payloadCopy,
		Headers:   cloneStringMap(mergedHeaders),
		Sequence:  s.nextSeq,
		Timestamp: now,
		Stream:    streamName,
	}
	s.messages = append(s.messages, msg)
	s.bytes += int64(len(payloadCopy))
	pruneStreamLocked(s, now)

	// Collect matching subscribers to notify outside lock.
	var targets []*mockSubscription
	for _, sub := range s.subs {
		if sub.opts.FilterSubject == "" || MatchSubject(sub.opts.FilterSubject, subject) {
			targets = append(targets, sub)
		}
	}
	m.mu.Unlock()

	for _, sub := range targets {
		sub.enqueue(cloneMessage(msg))
	}

	return &PublishAck{
		Stream:   streamName,
		Sequence: msg.Sequence,
	}, nil
}

// PublishJSON marshals v as JSON, applies Boundary #2 DLP scrubbing, injects W3C trace
// headers, and publishes onto the matching in-memory stream.
func (m *MemoryMock) PublishJSON(ctx context.Context, subject string, v any, headers ...map[string]string) (*PublishAck, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("events: marshal json for %s: %w", subject, err)
	}
	withCT := make([]map[string]string, 0, len(headers)+1)
	withCT = append(withCT, map[string]string{HeaderContentType: "application/json"})
	withCT = append(withCT, headers...)
	return m.Publish(ctx, subject, raw, withCT...)
}

func pruneStreamLocked(s *mockStream, now time.Time) {
	if s.cfg.MaxAge > 0 {
		cutoff := now.Add(-s.cfg.MaxAge)
		idx := 0
		for idx < len(s.messages) && s.messages[idx].Timestamp.Before(cutoff) {
			s.bytes -= int64(len(s.messages[idx].Data))
			idx++
		}
		if idx > 0 {
			s.messages = append([]Message(nil), s.messages[idx:]...)
		}
	}
	if s.cfg.MaxBytes > 0 {
		idx := 0
		for idx < len(s.messages) && s.bytes > s.cfg.MaxBytes {
			s.bytes -= int64(len(s.messages[idx].Data))
			idx++
		}
		if idx > 0 {
			s.messages = append([]Message(nil), s.messages[idx:]...)
		}
	}
	if s.bytes < 0 {
		s.bytes = 0
	}
}

// TailLogs returns up to the last limit messages matching subject from AIOPS_LOGS
// in chronological order.
func (m *MemoryMock) TailLogs(ctx context.Context, subject string, limit int) ([]Message, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if limit <= 0 {
		limit = DefaultLogTailLimit
	}
	if subject == "" {
		subject = SubjectLogsFilter
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	s, ok := m.streams[StreamLogs]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrStreamNotFound, StreamLogs)
	}
	pruneStreamLocked(s, m.now())

	ring := make([]Message, 0, limit)
	for _, msg := range s.messages {
		if MatchSubject(subject, msg.Subject) {
			ring = appendRingMessage(ring, cloneMessage(msg), limit)
		}
	}
	return ring, nil
}

// Consume registers a durable pull consumer on MemoryMock and dispatches matching
// messages asynchronously with explicit Ack/Nak/Term and MaxDeliver redelivery semantics.
func (m *MemoryMock) Consume(ctx context.Context, opts ConsumerOptions, handler ConsumeHandler) (Subscription, error) {
	if handler == nil {
		return nil, fmt.Errorf("events: consume handler is required")
	}
	streamName := opts.Stream
	if streamName == "" && opts.FilterSubject != "" {
		if inferred, ok := StreamForSubject(opts.FilterSubject); ok {
			streamName = inferred
		}
	}
	if streamName == "" {
		return nil, fmt.Errorf("events: consumer stream name is required")
	}

	cfg := DefaultConsumerConfig(opts)
	opts.Stream = streamName
	opts.AckWait = cfg.AckWait
	opts.MaxDeliver = cfg.MaxDeliver
	opts.MaxAckPending = cfg.MaxAckPending

	if ctx == nil {
		ctx = context.Background()
	}
	subCtx, cancel := context.WithCancel(ctx)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel()
		return nil, ErrClosed
	}
	s, ok := m.streams[streamName]
	if !ok {
		m.mu.Unlock()
		cancel()
		return nil, fmt.Errorf("%w: %s", ErrStreamNotFound, streamName)
	}
	pruneStreamLocked(s, m.now())

	m.nextSubID++
	subID := m.nextSubID
	sub := &mockSubscription{
		id:      subID,
		mock:    m,
		stream:  streamName,
		opts:    opts,
		handler: handler,
		ctx:     subCtx,
		cancel:  cancel,
		queue:   make(chan Message, max(opts.MaxAckPending*2, 128)),
		done:    make(chan struct{}),
	}

	var backlog []Message
	if opts.DeliverPolicy != jetstream.DeliverNewPolicy {
		var cursor uint64
		if opts.Durable != "" {
			cursor = s.cursors[opts.Durable]
		}
		for _, msg := range s.messages {
			if msg.Sequence <= cursor {
				continue
			}
			if opts.FilterSubject == "" || MatchSubject(opts.FilterSubject, msg.Subject) {
				backlog = append(backlog, cloneMessage(msg))
			}
		}
	}
	s.subs[subID] = sub
	m.mu.Unlock()

	go sub.run(backlog)
	return sub, nil
}

type mockSubscription struct {
	id      uint64
	mock    *MemoryMock
	stream  string
	opts    ConsumerOptions
	handler ConsumeHandler
	ctx     context.Context
	cancel  context.CancelFunc

	mu      sync.Mutex
	stopped bool
	queue   chan Message
	done    chan struct{}
}

func (s *mockSubscription) enqueue(msg Message) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	select {
	case s.queue <- msg:
	default:
		// If channel is full, block only until ctx cancels.
		s.mu.Unlock()
		select {
		case s.queue <- msg:
		case <-s.ctx.Done():
		}
		return
	}
	s.mu.Unlock()
}

func (s *mockSubscription) run(backlog []Message) {
	defer close(s.done)
	defer s.unregister()

	for _, msg := range backlog {
		if s.ctx.Err() != nil {
			return
		}
		s.deliver(msg)
	}

	for {
		select {
		case <-s.ctx.Done():
			return
		case msg := <-s.queue:
			s.deliver(msg)
		}
	}
}

func (s *mockSubscription) deliver(msg Message) {
	maxDeliver := s.opts.MaxDeliver
	if maxDeliver <= 0 {
		maxDeliver = DefaultMaxDeliver
	}

	for attempt := 1; attempt <= maxDeliver; attempt++ {
		if s.ctx.Err() != nil {
			return
		}
		cm := &mockConsumerMessage{msg: msg}
		msgCtx := ExtractTraceContext(s.ctx, msg.Headers)
		err := s.handler(msgCtx, cm)

		outcome := cm.outcome()
		if outcome == mockOutcomeNone {
			if err != nil {
				outcome = mockOutcomeNak
			} else {
				outcome = mockOutcomeAck
			}
		}

		switch outcome {
		case mockOutcomeAck, mockOutcomeTerm:
			s.advanceCursor(msg.Sequence)
			return
		case mockOutcomeNak:
			if delay := cm.nakDelay(); delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-s.ctx.Done():
					timer.Stop()
					return
				}
			}
			// Retry up to maxDeliver.
		}
	}
	// Exhausted MaxDeliver; advance cursor so durable consumer does not block forever.
	s.advanceCursor(msg.Sequence)
}

func (s *mockSubscription) advanceCursor(seq uint64) {
	if s.opts.Durable == "" {
		return
	}
	s.mock.mu.Lock()
	if st, ok := s.mock.streams[s.stream]; ok && seq > st.cursors[s.opts.Durable] {
		st.cursors[s.opts.Durable] = seq
	}
	s.mock.mu.Unlock()
}

func (s *mockSubscription) unregister() {
	s.mock.mu.Lock()
	if st, ok := s.mock.streams[s.stream]; ok {
		delete(st.subs, s.id)
	}
	s.mock.mu.Unlock()
}

func (s *mockSubscription) Stop() error {
	s.mu.Lock()
	if !s.stopped {
		s.stopped = true
		s.cancel()
	}
	s.mu.Unlock()
	<-s.done
	return nil
}

func (s *mockSubscription) Drain() error {
	return s.Stop()
}

const (
	mockOutcomeNone int32 = iota
	mockOutcomeAck
	mockOutcomeNak
	mockOutcomeTerm
)

type mockConsumerMessage struct {
	msg   Message
	state atomic.Int32
	delay atomic.Int64
}

func (m *mockConsumerMessage) Subject() string            { return m.msg.Subject }
func (m *mockConsumerMessage) Data() []byte               { return m.msg.Data }
func (m *mockConsumerMessage) Headers() map[string]string { return cloneStringMap(m.msg.Headers) }
func (m *mockConsumerMessage) Sequence() uint64           { return m.msg.Sequence }
func (m *mockConsumerMessage) Timestamp() time.Time       { return m.msg.Timestamp }

func (m *mockConsumerMessage) Ack() error {
	m.state.CompareAndSwap(mockOutcomeNone, mockOutcomeAck)
	return nil
}

func (m *mockConsumerMessage) Nak() error {
	m.state.CompareAndSwap(mockOutcomeNone, mockOutcomeNak)
	return nil
}

func (m *mockConsumerMessage) NakWithDelay(delay time.Duration) error {
	m.delay.Store(int64(delay))
	m.state.CompareAndSwap(mockOutcomeNone, mockOutcomeNak)
	return nil
}

func (m *mockConsumerMessage) Term() error {
	m.state.CompareAndSwap(mockOutcomeNone, mockOutcomeTerm)
	return nil
}

func (m *mockConsumerMessage) outcome() int32          { return m.state.Load() }
func (m *mockConsumerMessage) nakDelay() time.Duration { return time.Duration(m.delay.Load()) }

// --- KVStore implementation on MemoryMock ---

func (m *MemoryMock) getBucketLocked(bucket string) (*mockBucket, error) {
	if m.closed {
		return nil, ErrClosed
	}
	b, ok := m.buckets[bucket]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrBucketNotFound, bucket)
	}
	return b, nil
}

func (m *MemoryMock) isRecordActiveLocked(rec *mockKVRecord, now time.Time) bool {
	if rec == nil {
		return false
	}
	if !rec.expiresAt.IsZero() && !rec.expiresAt.After(now) {
		return false
	}
	return true
}

func (m *MemoryMock) pruneExpiredLocked(b *mockBucket, now time.Time) {
	for k, rec := range b.records {
		if !m.isRecordActiveLocked(rec, now) {
			delete(b.records, k)
		}
	}
}

// Keys lists all active (non-expired) keys in bucket in sorted order.
func (m *MemoryMock) Keys(ctx context.Context, bucket string) ([]string, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		return nil, err
	}
	m.pruneExpiredLocked(b, m.now())

	if len(b.records) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(b.records))
	for k := range b.records {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, nil
}

// Get retrieves the current entry for key in bucket.
func (m *MemoryMock) Get(ctx context.Context, bucket, key string) (*KVEntry, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		return nil, err
	}
	rec, ok := b.records[key]
	if !ok || !m.isRecordActiveLocked(rec, m.now()) {
		delete(b.records, key)
		return nil, fmt.Errorf("%w: %s/%s", ErrKeyNotFound, bucket, key)
	}
	return cloneKVEntry(&rec.entry), nil
}

// Put unconditionally sets key in bucket, advancing the bucket revision and notifying watchers.
func (m *MemoryMock) Put(ctx context.Context, bucket, key string, value []byte) (uint64, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	entry, watchers := m.writeRecordLocked(b, key, value)
	m.mu.Unlock()

	notifyWatchers(watchers, entry)
	return entry.Revision, nil
}

// Create atomically inserts key only if it does not currently exist (or has expired).
func (m *MemoryMock) Create(ctx context.Context, bucket, key string, value []byte) (uint64, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	now := m.now()
	if rec, ok := b.records[key]; ok && m.isRecordActiveLocked(rec, now) {
		m.mu.Unlock()
		return 0, fmt.Errorf("%w: %s/%s", ErrKeyExists, bucket, key)
	}
	entry, watchers := m.writeRecordLocked(b, key, value)
	m.mu.Unlock()

	notifyWatchers(watchers, entry)
	return entry.Revision, nil
}

// Update atomically replaces key only if its active revision equals expectedRev.
func (m *MemoryMock) Update(ctx context.Context, bucket, key string, value []byte, expectedRev uint64) (uint64, error) {
	if ctx != nil && ctx.Err() != nil {
		return 0, ctx.Err()
	}
	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return 0, err
	}
	now := m.now()
	rec, ok := b.records[key]
	if !ok || !m.isRecordActiveLocked(rec, now) {
		delete(b.records, key)
		m.mu.Unlock()
		return 0, fmt.Errorf("%w: %s/%s missing (expected rev %d)", ErrCASConflict, bucket, key, expectedRev)
	}
	if rec.entry.Revision != expectedRev {
		m.mu.Unlock()
		return 0, fmt.Errorf("%w: %s/%s expected rev %d, got %d", ErrCASConflict, bucket, key, expectedRev, rec.entry.Revision)
	}
	entry, watchers := m.writeRecordLocked(b, key, value)
	m.mu.Unlock()

	notifyWatchers(watchers, entry)
	return entry.Revision, nil
}

// Delete removes key from bucket and notifies active watchers with a KVDelete entry.
func (m *MemoryMock) Delete(ctx context.Context, bucket, key string) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	entry, watchers := m.deleteRecordLocked(b, key)
	m.mu.Unlock()

	notifyWatchers(watchers, entry)
	return nil
}

// DeleteRevision atomically deletes key only if its current revision equals expectedRev.
func (m *MemoryMock) DeleteRevision(ctx context.Context, bucket, key string, expectedRev uint64) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	now := m.now()
	rec, ok := b.records[key]
	if !ok || !m.isRecordActiveLocked(rec, now) {
		delete(b.records, key)
		m.mu.Unlock()
		return fmt.Errorf("%w: %s/%s", ErrKeyNotFound, bucket, key)
	}
	if rec.entry.Revision != expectedRev {
		m.mu.Unlock()
		return fmt.Errorf("%w: %s/%s expected rev %d, got %d", ErrCASConflict, bucket, key, expectedRev, rec.entry.Revision)
	}
	entry, watchers := m.deleteRecordLocked(b, key)
	m.mu.Unlock()

	notifyWatchers(watchers, entry)
	return nil
}

func (m *MemoryMock) writeRecordLocked(b *mockBucket, key string, value []byte) (*KVEntry, []*mockKVWatcher) {
	now := m.now()
	b.nextRev++
	valCopy := make([]byte, len(value))
	copy(valCopy, value)

	entry := KVEntry{
		Bucket:    b.cfg.Bucket,
		Key:       key,
		Value:     valCopy,
		Revision:  b.nextRev,
		Created:   now,
		Operation: KVPut,
	}
	var exp time.Time
	if b.cfg.TTL > 0 {
		exp = now.Add(b.cfg.TTL)
	}
	b.records[key] = &mockKVRecord{
		entry:     entry,
		expiresAt: exp,
	}
	return cloneKVEntry(&entry), matchingWatchersLocked(b, key)
}

func (m *MemoryMock) deleteRecordLocked(b *mockBucket, key string) (*KVEntry, []*mockKVWatcher) {
	now := m.now()
	b.nextRev++
	delete(b.records, key)

	entry := KVEntry{
		Bucket:    b.cfg.Bucket,
		Key:       key,
		Revision:  b.nextRev,
		Created:   now,
		Operation: KVDelete,
	}
	return cloneKVEntry(&entry), matchingWatchersLocked(b, key)
}

func matchingWatchersLocked(b *mockBucket, key string) []*mockKVWatcher {
	var out []*mockKVWatcher
	for _, w := range b.watchers {
		if MatchSubject(w.pattern, key) {
			out = append(out, w)
		}
	}
	return out
}

func notifyWatchers(watchers []*mockKVWatcher, entry *KVEntry) {
	for _, w := range watchers {
		w.send(cloneKVEntry(entry))
	}
}

// SnapshotBucket returns a deep copy of all active entries in bucket.
func (m *MemoryMock) SnapshotBucket(ctx context.Context, bucket string) (map[string]*KVEntry, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		return nil, err
	}
	m.pruneExpiredLocked(b, m.now())

	out := make(map[string]*KVEntry, len(b.records))
	for k, rec := range b.records {
		out[k] = cloneKVEntry(&rec.entry)
	}
	return out, nil
}

// SnapshotAll returns a deep-copied snapshot across all 11 canonical KV buckets.
func (m *MemoryMock) SnapshotAll(ctx context.Context) (*FullSnapshot, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	now := m.now()
	snap := &FullSnapshot{
		Buckets: make(map[string]map[string]*KVEntry, len(AllKVBuckets())),
		TakenAt: now,
	}
	for _, name := range AllKVBuckets() {
		b, ok := m.buckets[name]
		if !ok {
			snap.Buckets[name] = map[string]*KVEntry{}
			continue
		}
		m.pruneExpiredLocked(b, now)
		if b.nextRev > snap.HeadSeq {
			snap.HeadSeq = b.nextRev
		}
		entries := make(map[string]*KVEntry, len(b.records))
		for k, rec := range b.records {
			entries[k] = cloneKVEntry(&rec.entry)
		}
		snap.Buckets[name] = entries
	}
	return snap, nil
}

// Watch emits current keys matching pattern followed by all live Put/Delete updates.
func (m *MemoryMock) Watch(ctx context.Context, bucket, pattern string) (KVWatcher, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if pattern == "" {
		pattern = ">"
	}

	m.mu.Lock()
	b, err := m.getBucketLocked(bucket)
	if err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.pruneExpiredLocked(b, m.now())

	var initialKeys []string
	for k := range b.records {
		if MatchSubject(pattern, k) {
			initialKeys = append(initialKeys, k)
		}
	}
	sort.Strings(initialKeys)

	m.nextWatchID++
	w := &mockKVWatcher{
		id:      m.nextWatchID,
		mock:    m,
		bucket:  bucket,
		pattern: pattern,
		ch:      make(chan *KVEntry, max(len(initialKeys)+64, 64)),
		done:    make(chan struct{}),
	}
	for _, k := range initialKeys {
		w.ch <- cloneKVEntry(&b.records[k].entry)
	}
	b.watchers[w.id] = w
	m.mu.Unlock()

	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = w.Stop()
			case <-w.done:
			}
		}()
	}

	return w, nil
}

type mockKVWatcher struct {
	id      uint64
	mock    *MemoryMock
	bucket  string
	pattern string

	mu     sync.Mutex
	closed bool
	ch     chan *KVEntry
	done   chan struct{}
}

func (w *mockKVWatcher) Updates() <-chan *KVEntry {
	return w.ch
}

func (w *mockKVWatcher) send(entry *KVEntry) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	select {
	case w.ch <- entry:
	default:
	}
}

func (w *mockKVWatcher) closeLockedSafe() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.closed {
		w.closed = true
		close(w.done)
		close(w.ch)
	}
}

func (w *mockKVWatcher) Stop() error {
	w.mock.mu.Lock()
	if b, ok := w.mock.buckets[w.bucket]; ok {
		delete(b.watchers, w.id)
	}
	w.mock.mu.Unlock()

	w.closeLockedSafe()
	return nil
}

func cloneKVEntry(e *KVEntry) *KVEntry {
	if e == nil {
		return nil
	}
	cp := *e
	if e.Value != nil {
		cp.Value = make([]byte, len(e.Value))
		copy(cp.Value, e.Value)
	}
	return &cp
}

func cloneMessage(m Message) Message {
	cp := m
	if m.Data != nil {
		cp.Data = make([]byte, len(m.Data))
		copy(cp.Data, m.Data)
	}
	cp.Headers = cloneStringMap(m.Headers)
	return cp
}

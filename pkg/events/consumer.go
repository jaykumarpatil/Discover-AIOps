package events

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// Canonical durable pull consumer defaults (01-research-and-blockers.md §2.2).
const (
	DefaultAckWait       = 30 * time.Second
	DefaultMaxDeliver    = 5
	DefaultMaxAckPending = 64
	DefaultLogTailLimit  = 200
)

// ConsumerMessage abstracts a JetStream pull consumer message so downstream services
// share identical handlers across live NATS JetStream and offline MemoryMock tests.
type ConsumerMessage interface {
	Subject() string
	Data() []byte
	Headers() map[string]string
	Sequence() uint64
	Timestamp() time.Time
	Ack() error
	Nak() error
	NakWithDelay(delay time.Duration) error
	Term() error
}

// ConsumeHandler processes a delivered pull consumer message.
// If the handler returns nil without explicitly calling Ack/Nak/Term, the message is
// automatically acknowledged. If it returns an error without settling, Nak() is invoked.
type ConsumeHandler func(ctx context.Context, msg ConsumerMessage) error

// ConsumerOptions configures a durable pull consumer.
type ConsumerOptions struct {
	Stream        string
	Durable       string
	FilterSubject string
	AckWait       time.Duration
	MaxDeliver    int
	MaxAckPending int
	DeliverPolicy jetstream.DeliverPolicy
}

// Subscription represents an active JetStream pull consumer loop.
type Subscription interface {
	Stop() error
	Drain() error
}

// DefaultConsumerConfig constructs a canonical JetStream durable pull ConsumerConfig
// with AckExplicitPolicy, AckWait=30s, MaxDeliver=5, and MaxAckPending=64 defaults.
func DefaultConsumerConfig(opts ConsumerOptions) jetstream.ConsumerConfig {
	ackWait := opts.AckWait
	if ackWait <= 0 {
		ackWait = DefaultAckWait
	}
	maxDeliver := opts.MaxDeliver
	if maxDeliver <= 0 {
		maxDeliver = DefaultMaxDeliver
	}
	maxAckPending := opts.MaxAckPending
	if maxAckPending <= 0 {
		maxAckPending = DefaultMaxAckPending
	}
	return jetstream.ConsumerConfig{
		Durable:       opts.Durable,
		FilterSubject: opts.FilterSubject,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       ackWait,
		MaxDeliver:    maxDeliver,
		MaxAckPending: maxAckPending,
		DeliverPolicy: opts.DeliverPolicy,
	}
}

// Consume registers/updates a durable pull consumer and starts dispatching messages
// to handler using modern jetstream.Consumer.Consume(...).
func (c *Client) Consume(ctx context.Context, opts ConsumerOptions, handler ConsumeHandler) (Subscription, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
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
	cons, err := c.js.CreateOrUpdateConsumer(ctx, streamName, cfg)
	if err != nil {
		return nil, fmt.Errorf("events: create pull consumer %s on %s: %w", cfg.Durable, streamName, mapKVError(err))
	}

	cc, err := cons.Consume(func(msg jetstream.Msg) {
		wrapped := newJSConsumerMessage(msg)
		msgCtx := ExtractTraceContext(ctx, wrapped.Headers())
		err := handler(msgCtx, wrapped)
		if !wrapped.isSettled() {
			if err != nil {
				_ = wrapped.Nak()
			} else {
				_ = wrapped.Ack()
			}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("events: start pull consumer %s on %s: %w", cfg.Durable, streamName, err)
	}

	sub := &jsSubscription{
		cc:   cc,
		done: make(chan struct{}),
	}
	if ctx != nil && ctx.Done() != nil {
		go func() {
			select {
			case <-ctx.Done():
				_ = sub.Stop()
			case <-sub.done:
			}
		}()
	}
	return sub, nil
}

// TailLogs fetches up to the most recent limit log messages matching subject from
// AIOPS_LOGS in chronological order (used by ui-dashboard BFF for previous=false
// 200-line log hydration without Kubernetes RBAC).
func (c *Client) TailLogs(ctx context.Context, subject string, limit int) ([]Message, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultLogTailLimit
	}
	if subject == "" {
		subject = SubjectLogsFilter
	}

	stream, err := c.js.Stream(ctx, StreamLogs)
	if err != nil {
		return nil, mapKVError(err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return nil, mapKVError(err)
	}
	if info.State.Msgs == 0 || info.State.LastSeq == 0 {
		return nil, nil
	}

	consCfg := jetstream.ConsumerConfig{
		FilterSubject:     subject,
		AckPolicy:         jetstream.AckNonePolicy,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		InactiveThreshold: 5 * time.Second,
	}

	// Bound scan window when stream is very large by starting near the tail when possible.
	if info.State.LastSeq > uint64(limit*20) && info.State.FirstSeq < info.State.LastSeq-uint64(limit*20) {
		consCfg.DeliverPolicy = jetstream.DeliverByStartSequencePolicy
		consCfg.OptStartSeq = info.State.LastSeq - uint64(limit*20) + 1
	}

	cons, err := stream.CreateConsumer(ctx, consCfg)
	if err != nil {
		return nil, fmt.Errorf("events: create tail consumer on %s: %w", StreamLogs, err)
	}
	defer func() {
		if ci := cons.CachedInfo(); ci != nil && ci.Name != "" {
			_ = stream.DeleteConsumer(context.Background(), ci.Name)
		}
	}()

	ring := make([]Message, 0, limit)
	const batchSize = 256
	for {
		batch, err := cons.FetchNoWait(batchSize)
		if err != nil {
			if errors.Is(err, nats.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
				break
			}
			return nil, fmt.Errorf("events: tail fetch: %w", err)
		}
		count := 0
		for msg := range batch.Messages() {
			count++
			ring = appendRingMessage(ring, fromJSMsg(msg, StreamLogs), limit)
		}
		if batch.Error() != nil && !errors.Is(batch.Error(), jetstream.ErrNoMessages) {
			return nil, fmt.Errorf("events: tail batch error: %w", batch.Error())
		}
		if count < batchSize {
			break
		}
	}

	return ring, nil
}

func appendRingMessage(ring []Message, m Message, limit int) []Message {
	if limit <= 0 {
		return ring
	}
	if len(ring) < limit {
		return append(ring, m)
	}
	copy(ring, ring[1:])
	ring[len(ring)-1] = m
	return ring
}

type jsSubscription struct {
	cc   jetstream.ConsumeContext
	once sync.Once
	done chan struct{}
}

func (s *jsSubscription) Stop() error {
	s.once.Do(func() {
		if s.cc != nil {
			s.cc.Stop()
		}
		if s.done != nil {
			close(s.done)
		}
	})
	return nil
}

func (s *jsSubscription) Drain() error {
	s.once.Do(func() {
		if s.cc != nil {
			s.cc.Drain()
		}
		if s.done != nil {
			close(s.done)
		}
	})
	return nil
}

type jsConsumerMessage struct {
	msg     jetstream.Msg
	headers map[string]string
	seq     uint64
	ts      time.Time
	settled atomic.Bool
}

func newJSConsumerMessage(msg jetstream.Msg) *jsConsumerMessage {
	var seq uint64
	var ts time.Time
	if meta, err := msg.Metadata(); err == nil && meta != nil {
		seq = meta.Sequence.Stream
		ts = meta.Timestamp.UTC()
	}
	return &jsConsumerMessage{
		msg:     msg,
		headers: natsHeaderToMap(msg.Headers()),
		seq:     seq,
		ts:      ts,
	}
}

func (m *jsConsumerMessage) Subject() string            { return m.msg.Subject() }
func (m *jsConsumerMessage) Data() []byte               { return m.msg.Data() }
func (m *jsConsumerMessage) Headers() map[string]string { return cloneStringMap(m.headers) }
func (m *jsConsumerMessage) Sequence() uint64           { return m.seq }
func (m *jsConsumerMessage) Timestamp() time.Time       { return m.ts }

func (m *jsConsumerMessage) isSettled() bool { return m.settled.Load() }

func (m *jsConsumerMessage) Ack() error {
	m.settled.Store(true)
	return m.msg.Ack()
}

func (m *jsConsumerMessage) Nak() error {
	m.settled.Store(true)
	return m.msg.Nak()
}

func (m *jsConsumerMessage) NakWithDelay(delay time.Duration) error {
	m.settled.Store(true)
	return m.msg.NakWithDelay(delay)
}

func (m *jsConsumerMessage) Term() error {
	m.settled.Store(true)
	return m.msg.Term()
}

func fromJSMsg(msg jetstream.Msg, stream string) Message {
	var seq uint64
	var ts time.Time
	if meta, err := msg.Metadata(); err == nil && meta != nil {
		seq = meta.Sequence.Stream
		ts = meta.Timestamp.UTC()
	}
	data := make([]byte, len(msg.Data()))
	copy(data, msg.Data())
	return Message{
		Subject:   msg.Subject(),
		Data:      data,
		Headers:   natsHeaderToMap(msg.Headers()),
		Sequence:  seq,
		Timestamp: ts,
		Stream:    stream,
	}
}

func natsHeaderToMap(h nats.Header) map[string]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string]string, len(h))
	for k, vals := range h {
		if len(vals) > 0 {
			out[k] = vals[0]
		}
	}
	return out
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

package events

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

func TestDefaultConsumerConfig(t *testing.T) {
	cfg := DefaultConsumerConfig(ConsumerOptions{
		Durable:       "incident-engine-logs",
		FilterSubject: SubjectLogsFilter,
	})
	if cfg.Durable != "incident-engine-logs" {
		t.Fatalf("Durable = %q", cfg.Durable)
	}
	if cfg.AckPolicy != jetstream.AckExplicitPolicy {
		t.Fatalf("AckPolicy = %v, want AckExplicitPolicy", cfg.AckPolicy)
	}
	if cfg.AckWait != 30*time.Second {
		t.Fatalf("AckWait = %v, want 30s", cfg.AckWait)
	}
	if cfg.MaxDeliver != 5 {
		t.Fatalf("MaxDeliver = %d, want 5", cfg.MaxDeliver)
	}
	if cfg.MaxAckPending != 64 {
		t.Fatalf("MaxAckPending = %d, want 64", cfg.MaxAckPending)
	}
}

func TestConsumeDurablePullAndRedeliveryAndTraceContext(t *testing.T) {
	ctx := context.Background()
	_, shutdown, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "consumer-test",
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	defer func() { _ = shutdown(ctx) }()

	mock := NewMemoryMock(WithMockScrubber(telemetry.NewScrubber(telemetry.WithRegistry(prometheus.NewRegistry()))))
	defer func() { _ = mock.Close() }()

	// Publish one backlog event before consumer starts (matching WorkspaceSyncFilter).
	spanCtx, span := otel.Tracer("test").Start(ctx, "repo-create")
	wantTraceID := span.SpanContext().TraceID()
	_, err = mock.PublishJSON(spanCtx, SubjectRepoCreated, map[string]string{"owner": "admin", "repo": "svc-a"})
	span.End()
	if err != nil {
		t.Fatalf("publish backlog: %v", err)
	}

	var mu sync.Mutex
	var received []string
	var traceMatch atomic.Bool
	var attempts atomic.Int32
	doneCh := make(chan struct{}, 2)

	sub, err := mock.Consume(ctx, ConsumerOptions{
		Stream:        StreamEvents,
		Durable:       "workspace-sync",
		FilterSubject: WorkspaceSyncFilter,
		MaxDeliver:    3,
	}, func(mctx context.Context, msg ConsumerMessage) error {
		if msg.Subject() == SubjectRepoCreated {
			if sc := trace.SpanContextFromContext(mctx); sc.IsValid() && sc.TraceID() == wantTraceID {
				traceMatch.Store(true)
			}
			mu.Lock()
			received = append(received, msg.Subject())
			mu.Unlock()
			doneCh <- struct{}{}
			return nil // auto-ack
		}

		// Simulate transient failure on first attempt for SubjectRepoAdded, then succeed on 2nd attempt.
		n := attempts.Add(1)
		if n == 1 {
			return errors.New("transient error triggers nak")
		}
		mu.Lock()
		received = append(received, msg.Subject())
		mu.Unlock()
		doneCh <- struct{}{}
		return msg.Ack()
	})
	if err != nil {
		t.Fatalf("Consume: %v", err)
	}

	// Publish a non-matching event (should NOT be delivered to workspace-sync) and a matching event.
	if _, err := mock.PublishJSON(ctx, DeployEventSubject("dev", "admin", "svc-a"), map[string]string{"ok": "1"}); err != nil {
		t.Fatalf("publish deploy: %v", err)
	}
	if _, err := mock.PublishJSON(ctx, SubjectRepoAdded, map[string]string{"owner": "admin", "repo": "svc-b"}); err != nil {
		t.Fatalf("publish repo added: %v", err)
	}

	for i := 0; i < 2; i++ {
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for message %d", i+1)
		}
	}

	if err := sub.Stop(); err != nil {
		t.Fatalf("sub.Stop: %v", err)
	}

	if !traceMatch.Load() {
		t.Fatalf("expected W3C traceparent context to propagate into consumer handler")
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts after Nak redelivery, got %d", attempts.Load())
	}

	mu.Lock()
	if len(received) != 2 || received[0] != SubjectRepoCreated || received[1] != SubjectRepoAdded {
		t.Fatalf("unexpected received subjects: %v", received)
	}
	mu.Unlock()

	// Restart durable consumer with same Durable name: previously acked messages must NOT replay.
	replayed := make(chan string, 4)
	sub2, err := mock.Consume(ctx, ConsumerOptions{
		Stream:        StreamEvents,
		Durable:       "workspace-sync",
		FilterSubject: WorkspaceSyncFilter,
	}, func(_ context.Context, msg ConsumerMessage) error {
		replayed <- msg.Subject()
		return nil
	})
	if err != nil {
		t.Fatalf("Consume restart: %v", err)
	}
	if _, err := mock.PublishJSON(ctx, SubjectRepoRemoved, map[string]string{"owner": "admin", "repo": "svc-b"}); err != nil {
		t.Fatalf("publish repo removed: %v", err)
	}

	select {
	case subj := <-replayed:
		if subj != SubjectRepoRemoved {
			t.Fatalf("durable consumer replayed %q instead of only new %q", subj, SubjectRepoRemoved)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for new message on restarted durable consumer")
	}
	_ = sub2.Drain()
}

func TestTailLogs200LineHydrationAndFiltering(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	mock := NewMemoryMock(
		WithMockScrubber(telemetry.NewScrubber(telemetry.WithRegistry(prometheus.NewRegistry()))),
		WithMockClock(clock),
	)
	defer func() { _ = mock.Close() }()

	// Publish 250 log lines for dev/admin/go-gateway-svc interleaved with another repo.
	for i := 1; i <= 250; i++ {
		subj := LogLevelSubject("dev", "admin", "go-gateway-svc", "info")
		if i%10 == 0 {
			subj = LogLevelSubject("dev", "admin", "go-gateway-svc", "error")
		}
		_, err := mock.PublishJSON(ctx, subj, map[string]any{
			"line":    i,
			"message": fmt.Sprintf("log-%03d email=dev%d@example.com", i, i),
		})
		if err != nil {
			t.Fatalf("publish log %d: %v", i, err)
		}
		if i%5 == 0 {
			_, _ = mock.PublishJSON(ctx, LogLevelSubject("stage", "admin", "node-orders-svc", "warn"), map[string]any{"line": i})
		}
	}

	// Default limit <= 0 must return exactly 200 most recent lines in chronological order.
	tail, err := mock.TailLogs(ctx, LogFilterSubject("dev", "admin", "go-gateway-svc"), 0)
	if err != nil {
		t.Fatalf("TailLogs: %v", err)
	}
	if len(tail) != DefaultLogTailLimit {
		t.Fatalf("TailLogs default len = %d, want %d", len(tail), DefaultLogTailLimit)
	}
	if !strings.Contains(string(tail[0].Data), "log-051") {
		t.Fatalf("first tailed log = %s, want log-051", string(tail[0].Data))
	}
	if !strings.Contains(string(tail[199].Data), "log-250") {
		t.Fatalf("last tailed log = %s, want log-250", string(tail[199].Data))
	}
	for i := 1; i < len(tail); i++ {
		if tail[i].Sequence <= tail[i-1].Sequence {
			t.Fatalf("TailLogs not strictly chronological at %d: %d <= %d", i, tail[i].Sequence, tail[i-1].Sequence)
		}
	}
	// Verify DLP Boundary #2 scrubbed emails inside AIOPS_LOGS.
	if strings.Contains(string(tail[199].Data), "@example.com") || !strings.Contains(string(tail[199].Data), telemetry.TokenRedactedEmail) {
		t.Fatalf("expected DLP-scrubbed log line, got %s", string(tail[199].Data))
	}

	// Verify explicit smaller limit and level filter.
	errTail, err := mock.TailLogs(ctx, LogLevelSubject("dev", "admin", "go-gateway-svc", "error"), 5)
	if err != nil {
		t.Fatalf("TailLogs error filter: %v", err)
	}
	if len(errTail) != 5 {
		t.Fatalf("errTail len = %d, want 5", len(errTail))
	}
	if !strings.Contains(string(errTail[0].Data), "log-210") || !strings.Contains(string(errTail[4].Data), "log-250") {
		t.Fatalf("unexpected error tail window: first=%s last=%s", string(errTail[0].Data), string(errTail[4].Data))
	}

	// Verify 6h MaxAge eviction on AIOPS_LOGS.
	clockMu.Lock()
	now = now.Add(7 * time.Hour)
	clockMu.Unlock()

	expiredTail, err := mock.TailLogs(ctx, LogFilterSubject("dev", "admin", "go-gateway-svc"), 200)
	if err != nil {
		t.Fatalf("TailLogs after 7h: %v", err)
	}
	if len(expiredTail) != 0 {
		t.Fatalf("expected 0 logs after 6h MaxAge expiry, got %d", len(expiredTail))
	}
}

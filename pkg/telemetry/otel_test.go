package telemetry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type recordingExporter struct {
	mu    sync.Mutex
	spans []sdktrace.ReadOnlySpan
}

func (r *recordingExporter) ExportSpans(_ context.Context, spans []sdktrace.ReadOnlySpan) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, spans...)
	return nil
}

func (r *recordingExporter) Shutdown(context.Context) error { return nil }

func (r *recordingExporter) Spans() []sdktrace.ReadOnlySpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]sdktrace.ReadOnlySpan, len(r.spans))
	copy(cp, r.spans)
	return cp
}

// captureRawExporter grabs the original ReadOnlySpan before RedactingSpanExporter wraps it
// so we can prove B-05 immutability: the original span is NEVER mutated.
type dualInspectExporter struct {
	raw        *recordingExporter
	redacting  *RedactingSpanExporter
	downstream *recordingExporter
}

func (d *dualInspectExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	_ = d.raw.ExportSpans(ctx, spans)
	return d.redacting.ExportSpans(ctx, spans)
}

func (d *dualInspectExporter) Shutdown(ctx context.Context) error {
	return d.redacting.Shutdown(ctx)
}

func TestRedactingSpanExporterScrubsAndPreservesImmutability(t *testing.T) {
	reg := prometheus.NewRegistry()
	scrubber := NewScrubber(WithRegistry(reg))

	rawRec := &recordingExporter{}
	downRec := &recordingExporter{}
	dual := &dualInspectExporter{
		raw:        rawRec,
		redacting:  NewRedactingSpanExporter(downRec, scrubber),
		downstream: downRec,
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSyncer(dual),
	)
	defer func() { _ = tp.Shutdown(context.Background()) }()

	tracer := tp.Tracer("test-tracer")
	_, span := tracer.Start(context.Background(), "checkout")
	span.SetAttributes(
		attribute.String("user.email", "victim@example.com"),
		attribute.String("db.password", "raw-db-secret"),
		attribute.String("http.request.header.authorization", "Bearer supersecrettoken12345"),
		attribute.String("order.note", "card 4532-0151-1283-0366 ssn 123-45-6789"),
		attribute.StringSlice("tags", []string{"ok", "pat=gitea_abcdef1234567890abcdef"}),
		attribute.Int("http.status_code", 500),
	)
	span.AddEvent("payment failed for victim@example.com", trace.WithAttributes(
		attribute.String("exception.message", "auth failed with AIzaSyD-1234567890abcdefghijklmnopqrstuvwx"),
		attribute.String("exception.stacktrace", "panic: postgres://admin:s3cr3t@db:5432/app\n\tat main.go:42"),
	))
	span.RecordError(errors.New("denied Bearer mysecrettokenvalue999"))
	span.SetStatus(codes.Error, "failed for victim@example.com using sk-proj-abcdefghijklmnopqrstuvwxyz123456")
	span.End()

	rawSpans := rawRec.Spans()
	downSpans := downRec.Spans()
	if len(rawSpans) != 1 || len(downSpans) != 1 {
		t.Fatalf("expected 1 span in raw (%d) and downstream (%d)", len(rawSpans), len(downSpans))
	}

	// Verify downstream redacted span scrubbed Attributes, Events, and Status().Description.
	redacted := downSpans[0]
	attrMap := make(map[string]attribute.Value)
	for _, kv := range redacted.Attributes() {
		attrMap[string(kv.Key)] = kv.Value
	}

	if got := attrMap["user.email"].AsString(); got != TokenRedactedEmail {
		t.Errorf("redacted user.email = %q, want %q", got, TokenRedactedEmail)
	}
	if got := attrMap["db.password"].AsString(); got != TokenRedactedSecret {
		t.Errorf("redacted db.password = %q, want %q", got, TokenRedactedSecret)
	}
	if got := attrMap["http.request.header.authorization"].AsString(); got != TokenRedactedSecret {
		t.Errorf("redacted authorization = %q, want %q", got, TokenRedactedSecret)
	}
	if got := attrMap["order.note"].AsString(); got != "card "+TokenRedactedPAN+" ssn "+TokenRedactedSSN {
		t.Errorf("redacted order.note = %q", got)
	}
	tags := attrMap["tags"].AsStringSlice()
	if len(tags) != 2 || tags[0] != "ok" || tags[1] != "pat="+TokenRedactedSecret {
		t.Errorf("redacted tags = %v", tags)
	}
	if got := attrMap["http.status_code"].AsInt64(); got != 500 {
		t.Errorf("http.status_code = %d, want 500", got)
	}

	events := redacted.Events()
	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}
	if events[0].Name != "payment failed for "+TokenRedactedEmail {
		t.Errorf("redacted event[0].Name = %q", events[0].Name)
	}
	for _, ev := range events {
		for _, kv := range ev.Attributes {
			if kv.Value.Type() == attribute.STRING {
				val := kv.Value.AsString()
				for _, leak := range []string{"AIzaSyD", "s3cr3t", "mysecrettokenvalue999"} {
					if strings.Contains(val, leak) {
						t.Errorf("event attr %s leaked %q: %q", kv.Key, leak, val)
					}
				}
			}
		}
	}

	statusDesc := redacted.Status().Description
	if strings.Contains(statusDesc, "victim@example.com") || strings.Contains(statusDesc, "sk-proj-") {
		t.Errorf("redacted Status().Description leaked sensitive data: %q", statusDesc)
	}

	// B-05 IMMUTABILITY PROOF: Original ReadOnlySpan MUST remain untouched!
	orig := rawSpans[0]
	origAttrs := make(map[string]attribute.Value)
	for _, kv := range orig.Attributes() {
		origAttrs[string(kv.Key)] = kv.Value
	}
	if origAttrs["db.password"].AsString() != "raw-db-secret" {
		t.Errorf("original ReadOnlySpan was mutated! db.password=%q", origAttrs["db.password"].AsString())
	}
	if !strings.Contains(orig.Status().Description, "victim@example.com") {
		t.Errorf("original ReadOnlySpan status was mutated: %q", orig.Status().Description)
	}

	// Verify Prometheus counter incremented under BoundaryOTelSpan.
	secretCnt := testutil.ToFloat64(scrubber.RedactionsCounter().WithLabelValues(BoundaryOTelSpan, CategorySecret))
	emailCnt := testutil.ToFloat64(scrubber.RedactionsCounter().WithLabelValues(BoundaryOTelSpan, CategoryEmail))
	panCnt := testutil.ToFloat64(scrubber.RedactionsCounter().WithLabelValues(BoundaryOTelSpan, CategoryPAN))
	ssnCnt := testutil.ToFloat64(scrubber.RedactionsCounter().WithLabelValues(BoundaryOTelSpan, CategorySSN))
	if secretCnt == 0 || emailCnt == 0 || panCnt == 0 || ssnCnt == 0 {
		t.Errorf("expected non-zero otel_span DLP counters: secret=%v email=%v pan=%v ssn=%v", secretCnt, emailCnt, panCnt, ssnCnt)
	}
}

func TestInitTracerPropagatorAndCrossTraceLinks(t *testing.T) {
	reg := prometheus.NewRegistry()
	scrubber := NewScrubber(WithRegistry(reg))
	rec := &recordingExporter{}

	tp, shutdown, err := InitTracer(context.Background(), TracerConfig{
		ServiceName:    "adk-orchestrator",
		ServiceVersion: "0.1.0",
		Environment:    "dev",
		Exporter:       rec,
		Scrubber:       scrubber,
		SyncExport:     true,
	})
	if err != nil {
		t.Fatalf("InitTracer() error = %v", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	// Verify W3C composite propagator (TraceContext + Baggage).
	tracer := tp.Tracer("causal-test")
	t1Ctx, t1Span := tracer.Start(context.Background(), "deploy-T1")
	t1Span.SetAttributes(attribute.String("token", "secret-val"))

	m, err := baggage.NewMember("env", "dev")
	if err != nil {
		t.Fatalf("baggage.NewMember: %v", err)
	}
	bag, err := baggage.New(m)
	if err != nil {
		t.Fatalf("baggage.New: %v", err)
	}
	t1Ctx = baggage.ContextWithBaggage(t1Ctx, bag)

	carrier := propagation.MapCarrier{}
	InjectTraceContext(t1Ctx, carrier)
	if carrier.Get("traceparent") == "" {
		t.Fatalf("expected traceparent header in W3C carrier, got %v", carrier)
	}
	if !strings.Contains(carrier.Get("baggage"), "env=dev") {
		t.Fatalf("expected baggage header env=dev, got %q", carrier.Get("baggage"))
	}

	extracted := ExtractTraceContext(context.Background(), carrier)
	if gotTraceID := trace.SpanContextFromContext(extracted).TraceID(); gotTraceID != t1Span.SpanContext().TraceID() {
		t.Fatalf("extracted traceID=%s, want %s", gotTraceID, t1Span.SpanContext().TraceID())
	}
	if gotEnv := baggage.FromContext(extracted).Member("env").Value(); gotEnv != "dev" {
		t.Fatalf("extracted baggage env=%q, want dev", gotEnv)
	}
	t1Span.End()

	// Cross-trace causality: T1 -> T2 -> T3 via StartLinkedSpan.
	_, t2Span := StartLinkedSpan(context.Background(), otel.Tracer("incident-engine"), "incident-T2", t1Span.SpanContext())
	t2SC := t2Span.SpanContext()
	t2Span.End()

	_, t3Span := StartLinkedSpanMulti(context.Background(), otel.Tracer("adk-orchestrator"), "rollback-T3", []trace.SpanContext{t1Span.SpanContext(), t2SC})
	t3Span.End()

	spans := rec.Spans()
	if len(spans) != 3 {
		t.Fatalf("expected 3 exported spans, got %d", len(spans))
	}

	// Verify T1 secret attribute was redacted by InitTracer's RedactingSpanExporter wrapper.
	for _, kv := range spans[0].Attributes() {
		if kv.Key == "token" && kv.Value.AsString() != TokenRedactedSecret {
			t.Errorf("InitTracer did not wrap exporter with RedactingSpanExporter: token=%q", kv.Value.AsString())
		}
	}

	// Verify T2 links to T1, and T3 links to T1 and T2.
	if links := spans[1].Links(); len(links) != 1 || links[0].SpanContext.TraceID() != t1Span.SpanContext().TraceID() {
		t.Errorf("T2 links = %+v, want link to T1 %s", links, t1Span.SpanContext().TraceID())
	}
	if links := spans[2].Links(); len(links) != 2 || links[1].SpanContext.TraceID() != t2SC.TraceID() {
		t.Errorf("T3 links = %+v, want links to T1 and T2", links)
	}
}

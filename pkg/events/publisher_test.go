package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

func counterVal(t *testing.T, cv *prometheus.CounterVec, boundary, category string) float64 {
	t.Helper()
	var m dto.Metric
	if err := cv.WithLabelValues(boundary, category).Write(&m); err != nil {
		t.Fatalf("read metric (%s,%s): %v", boundary, category, err)
	}
	return m.GetCounter().GetValue()
}

func TestPublishBoundary2DLPScrubbing(t *testing.T) {
	reg := prometheus.NewRegistry()
	scrubber := telemetry.NewScrubber(telemetry.WithRegistry(reg))
	mock := NewMemoryMock(WithMockScrubber(scrubber))
	defer func() { _ = mock.Close() }()

	ctx := context.Background()

	type sensitiveEvent struct {
		Env          string `json:"env"`
		CommitSHA    string `json:"commit_sha"`
		FencingToken uint64 `json:"fencing_token"`
		APIKey       string `json:"api_key"`
		OwnerEmail   string `json:"owner_email"`
		SSN          string `json:"ssn"`
		Card         string `json:"card"`
		Message      string `json:"message"`
	}

	payload := sensitiveEvent{
		Env:          "stage",
		CommitSHA:    "4bf92f3577b34da6a3ce929d0e0e4736",
		FencingToken: 42,
		APIKey:       "AIzaSyD-1234567890abcdefghijklmnopqrstuvw",
		OwnerEmail:   "oncall@example.com",
		SSN:          "123-45-6789",
		Card:         "4532-0151-1283-0366", // Luhn-valid Visa
		Message:      "Authorization: Bearer supersecrettoken123456 for https://admin:topsecret@gitea.demo.test/repo",
	}

	ack, err := mock.PublishJSON(ctx, DeployEventSubject("stage", "admin", "go-gateway-svc"), payload)
	if err != nil {
		t.Fatalf("PublishJSON failed: %v", err)
	}
	if ack.Stream != StreamEvents || ack.Sequence != 1 {
		t.Fatalf("unexpected ack: %+v", ack)
	}

	msgs := mock.Messages(StreamEvents)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 stored message, got %d", len(msgs))
	}

	raw := string(msgs[0].Data)
	for _, forbidden := range []string{
		"AIzaSyD-1234567890",
		"oncall@example.com",
		"123-45-6789",
		"4532-0151-1283-0366",
		"supersecrettoken123456",
		"topsecret",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("DLP Boundary #2 leaked %q in published payload: %s", forbidden, raw)
		}
	}

	var decoded map[string]any
	if err := json.Unmarshal(msgs[0].Data, &decoded); err != nil {
		t.Fatalf("scrubbed payload must remain valid JSON: %v (%s)", err, raw)
	}
	if decoded["api_key"] != telemetry.TokenRedactedSecret {
		t.Fatalf("api_key = %v, want %s", decoded["api_key"], telemetry.TokenRedactedSecret)
	}
	if decoded["owner_email"] != telemetry.TokenRedactedEmail {
		t.Fatalf("owner_email = %v, want %s", decoded["owner_email"], telemetry.TokenRedactedEmail)
	}
	if decoded["ssn"] != telemetry.TokenRedactedSSN {
		t.Fatalf("ssn = %v, want %s", decoded["ssn"], telemetry.TokenRedactedSSN)
	}
	if decoded["card"] != telemetry.TokenRedactedPAN {
		t.Fatalf("card = %v, want %s", decoded["card"], telemetry.TokenRedactedPAN)
	}
	// Verify benign metadata is preserved untouched.
	if decoded["commit_sha"] != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("commit_sha mutated: %v", decoded["commit_sha"])
	}
	if decoded["fencing_token"] != float64(42) {
		t.Fatalf("fencing_token mutated: %v", decoded["fencing_token"])
	}

	// Verify BoundaryEventBus Prometheus metrics incremented.
	cv := scrubber.RedactionsCounter()
	if got := counterVal(t, cv, telemetry.BoundaryEventBus, telemetry.CategorySecret); got < 2 {
		t.Fatalf("secret redactions for event_bus = %v, want >= 2", got)
	}
	if got := counterVal(t, cv, telemetry.BoundaryEventBus, telemetry.CategoryEmail); got < 1 {
		t.Fatalf("email redactions for event_bus = %v, want >= 1", got)
	}
	if got := counterVal(t, cv, telemetry.BoundaryEventBus, telemetry.CategorySSN); got < 1 {
		t.Fatalf("ssn redactions for event_bus = %v, want >= 1", got)
	}
	if got := counterVal(t, cv, telemetry.BoundaryEventBus, telemetry.CategoryPAN); got < 1 {
		t.Fatalf("pan redactions for event_bus = %v, want >= 1", got)
	}
}

func TestDLPPublisherStandaloneMiddlewareAndTraceparent(t *testing.T) {
	ctx := context.Background()
	_, shutdown, err := telemetry.InitTracer(ctx, telemetry.TracerConfig{
		ServiceName: "pkg-events-test",
		SyncExport:  true,
	})
	if err != nil {
		t.Fatalf("InitTracer: %v", err)
	}
	defer func() { _ = shutdown(ctx) }()

	var capturedSubject string
	var capturedData []byte
	var capturedHeaders map[string]string

	pub := NewDLPPublisher(func(_ context.Context, subject string, data []byte, headers map[string]string) (*PublishAck, error) {
		capturedSubject = subject
		capturedData = data
		capturedHeaders = headers
		return &PublishAck{Stream: StreamIncidents, Sequence: 7}, nil
	}, telemetry.NewScrubber(telemetry.WithRegistry(prometheus.NewRegistry())))

	spanCtx, span := otel.Tracer("events-test").Start(ctx, "publish-incident")
	wantTraceID := span.SpanContext().TraceID()
	ack, err := pub.Publish(spanCtx, IncidentSubject("dev", "admin", "python-ml-risk-svc", "opened"),
		[]byte(`plain text crash with token=ghp_1234567890abcdefghijklmnop and user alice@demo.test`))
	span.End()
	if err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	if ack.Sequence != 7 || capturedSubject != "aiops.incidents.dev.admin.python-ml-risk-svc.opened" {
		t.Fatalf("unexpected publish capture: ack=%+v subject=%s", ack, capturedSubject)
	}

	gotText := string(capturedData)
	if strings.Contains(gotText, "ghp_1234567890") || strings.Contains(gotText, "alice@demo.test") {
		t.Fatalf("standalone DLPPublisher leaked secret/PII: %s", gotText)
	}
	if !strings.Contains(gotText, telemetry.TokenRedactedSecret) || !strings.Contains(gotText, telemetry.TokenRedactedEmail) {
		t.Fatalf("expected canonical redaction tokens in %q", gotText)
	}

	tp := capturedHeaders[HeaderTraceparent]
	if tp == "" {
		t.Fatalf("expected W3C traceparent header to be propagated, headers=%v", capturedHeaders)
	}

	extracted := ExtractTraceContext(context.Background(), capturedHeaders)
	sc := trace.SpanContextFromContext(extracted)
	if !sc.IsValid() || sc.TraceID() != wantTraceID {
		t.Fatalf("extracted traceID=%v, want %v (traceparent=%q)", sc.TraceID(), wantTraceID, tp)
	}

	// Verify explicit caller traceparent overrides context traceparent.
	overrideTP := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	merged := InjectTraceHeaders(spanCtx, map[string]string{HeaderTraceparent: overrideTP})
	if merged[HeaderTraceparent] != overrideTP {
		t.Fatalf("override traceparent = %q, want %q", merged[HeaderTraceparent], overrideTP)
	}
}

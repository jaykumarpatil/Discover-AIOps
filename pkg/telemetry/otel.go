package telemetry

import (
	"context"
	"crypto/tls"
	"fmt"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/credentials"
)

// RedactingSpanExporter wraps any sdktrace.SpanExporter and decorates every
// exported ReadOnlySpan with a redactedSpan that scrubs Attributes(), Events(),
// and Status().Description via dlp.go (BoundaryOTelSpan) without mutating the
// original immutable ReadOnlySpan (B-05).
type RedactingSpanExporter struct {
	downstream sdktrace.SpanExporter
	scrubber   *Scrubber
	boundary   string
}

var _ sdktrace.SpanExporter = (*RedactingSpanExporter)(nil)

// NewRedactingSpanExporter creates a RedactingSpanExporter wrapping downstream.
// If scrubber is nil, a default Scrubber is created.
func NewRedactingSpanExporter(downstream sdktrace.SpanExporter, scrubber *Scrubber) *RedactingSpanExporter {
	if scrubber == nil {
		scrubber = NewScrubber()
	}
	return &RedactingSpanExporter{
		downstream: downstream,
		scrubber:   scrubber,
		boundary:   BoundaryOTelSpan,
	}
}

// ExportSpans wraps each ReadOnlySpan in a non-mutating redactedSpan decorator
// and forwards the wrapped slice to the downstream exporter.
func (e *RedactingSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if e == nil || e.downstream == nil {
		return nil
	}
	wrapped := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, sp := range spans {
		wrapped[i] = &redactedSpan{
			ReadOnlySpan: sp,
			scrubber:     e.scrubber,
			boundary:     e.boundary,
		}
	}
	return e.downstream.ExportSpans(ctx, wrapped)
}

// Shutdown shuts down the downstream SpanExporter.
func (e *RedactingSpanExporter) Shutdown(ctx context.Context) error {
	if e == nil || e.downstream == nil {
		return nil
	}
	return e.downstream.Shutdown(ctx)
}

// NewRedactingSpanProcessor constructs a BatchSpanProcessor backed by a
// RedactingSpanExporter so spans are redacted at export time without mutating
// ReadOnlySpan inside SpanProcessor.OnEnd (B-05).
func NewRedactingSpanProcessor(downstream sdktrace.SpanExporter, scrubber *Scrubber, opts ...sdktrace.BatchSpanProcessorOption) sdktrace.SpanProcessor {
	return sdktrace.NewBatchSpanProcessor(NewRedactingSpanExporter(downstream, scrubber), opts...)
}

// redactedSpan implements sdktrace.ReadOnlySpan as an immutable decorator.
type redactedSpan struct {
	sdktrace.ReadOnlySpan
	scrubber *Scrubber
	boundary string
}

var _ sdktrace.ReadOnlySpan = (*redactedSpan)(nil)

// Attributes returns a freshly allocated, DLP-scrubbed copy of span attributes.
func (r *redactedSpan) Attributes() []attribute.KeyValue {
	return scrubAttributes(r.ReadOnlySpan.Attributes(), r.scrubber, r.boundary)
}

// Events returns a freshly allocated, DLP-scrubbed copy of span events
// (scrubbing event Name and all event Attributes including exception stacktraces).
func (r *redactedSpan) Events() []sdktrace.Event {
	orig := r.ReadOnlySpan.Events()
	if len(orig) == 0 {
		return orig
	}
	out := make([]sdktrace.Event, len(orig))
	for i, ev := range orig {
		out[i] = sdktrace.Event{
			Name:                  r.scrubber.ScrubWithBoundary(r.boundary, ev.Name),
			Attributes:            scrubAttributes(ev.Attributes, r.scrubber, r.boundary),
			DroppedAttributeCount: ev.DroppedAttributeCount,
			Time:                  ev.Time,
		}
	}
	return out
}

// Status returns a copy of span Status with Description scrubbed.
func (r *redactedSpan) Status() sdktrace.Status {
	st := r.ReadOnlySpan.Status()
	st.Description = r.scrubber.ScrubWithBoundary(r.boundary, st.Description)
	return st
}

func scrubAttributes(attrs []attribute.KeyValue, scrubber *Scrubber, boundary string) []attribute.KeyValue {
	if len(attrs) == 0 {
		return attrs
	}
	out := make([]attribute.KeyValue, len(attrs))
	for i, kv := range attrs {
		key := string(kv.Key)
		switch kv.Value.Type() {
		case attribute.STRING:
			raw := kv.Value.AsString()
			if IsSecretKey(key) && raw != "" && !isAlreadyRedacted(raw) {
				scrubber.inc(boundary, CategorySecret)
				out[i] = attribute.String(key, TokenRedactedSecret)
			} else {
				out[i] = attribute.String(key, scrubber.ScrubWithBoundary(boundary, raw))
			}
		case attribute.STRINGSLICE:
			rawSlice := kv.Value.AsStringSlice()
			cleaned := make([]string, len(rawSlice))
			for j, item := range rawSlice {
				if IsSecretKey(key) && item != "" && !isAlreadyRedacted(item) {
					scrubber.inc(boundary, CategorySecret)
					cleaned[j] = TokenRedactedSecret
				} else {
					cleaned[j] = scrubber.ScrubWithBoundary(boundary, item)
				}
			}
			out[i] = attribute.StringSlice(key, cleaned)
		default:
			out[i] = kv
		}
	}
	return out
}

// TracerConfig configures InitTracer.
type TracerConfig struct {
	ServiceName    string
	ServiceVersion string
	Environment    string
	OTLPEndpoint   string
	Insecure       bool
	TLSConfig      *tls.Config
	SampleRatio    float64 // <= 0 defaults to 1.0 (AlwaysSample)
	Scrubber       *Scrubber
	Exporter       sdktrace.SpanExporter // Optional custom exporter (e.g. for tests); wrapped in RedactingSpanExporter
	SyncExport     bool                  // Use SimpleSpanProcessor (useful for deterministic unit tests)
}

// InitTracer initializes a global OpenTelemetry TracerProvider wrapped with
// RedactingSpanExporter and configures the W3C composite propagator
// (TraceContext + Baggage).
func InitTracer(ctx context.Context, cfg TracerConfig) (*sdktrace.TracerProvider, func(context.Context) error, error) {
	if cfg.ServiceName == "" {
		return nil, nil, fmt.Errorf("telemetry: TracerConfig.ServiceName is required")
	}

	exp := cfg.Exporter
	if exp == nil {
		if cfg.OTLPEndpoint != "" {
			opts := []otlptracegrpc.Option{
				otlptracegrpc.WithEndpoint(cfg.OTLPEndpoint),
			}
			if cfg.Insecure {
				opts = append(opts, otlptracegrpc.WithInsecure())
			} else if cfg.TLSConfig != nil {
				opts = append(opts, otlptracegrpc.WithTLSCredentials(credentials.NewTLS(cfg.TLSConfig)))
			}
			var err error
			exp, err = otlptracegrpc.New(ctx, opts...)
			if err != nil {
				return nil, nil, fmt.Errorf("telemetry: create OTLP gRPC exporter: %w", err)
			}
		} else {
			exp = noopSpanExporter{}
		}
	}

	if _, alreadyRedacting := exp.(*RedactingSpanExporter); !alreadyRedacting {
		exp = NewRedactingSpanExporter(exp, cfg.Scrubber)
	}

	attrs := []attribute.KeyValue{
		semconv.ServiceName(cfg.ServiceName),
	}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(cfg.ServiceVersion))
	}
	if cfg.Environment != "" {
		attrs = append(attrs, attribute.String("deployment.environment", cfg.Environment))
	}

	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(semconv.SchemaURL, attrs...),
	)
	if err != nil {
		res = resource.NewWithAttributes(semconv.SchemaURL, attrs...)
	}

	var sampler sdktrace.Sampler
	switch {
	case cfg.SampleRatio <= 0 || cfg.SampleRatio >= 1:
		sampler = sdktrace.AlwaysSample()
	default:
		sampler = sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SampleRatio))
	}

	var proc sdktrace.SpanProcessor
	if cfg.SyncExport {
		proc = sdktrace.NewSimpleSpanProcessor(exp)
	} else {
		proc = sdktrace.NewBatchSpanProcessor(exp)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSpanProcessor(proc),
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sampler),
	)

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return tp, tp.Shutdown, nil
}

// LinkFromSpanContext builds a trace.Link from an upstream SpanContext
// (e.g. Deploy Trace T1 -> Incident Trace T2 -> Rollback Trace T3).
func LinkFromSpanContext(sc trace.SpanContext, attrs ...attribute.KeyValue) trace.Link {
	return trace.Link{
		SpanContext: sc,
		Attributes:  attrs,
	}
}

// StartLinkedSpan starts a new root/child span with a causal trace.WithLinks
// reference to linkedSpanCtx when linkedSpanCtx is valid.
func StartLinkedSpan(
	ctx context.Context,
	tracer trace.Tracer,
	spanName string,
	linkedSpanCtx trace.SpanContext,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	if linkedSpanCtx.IsValid() {
		opts = append(opts, trace.WithLinks(LinkFromSpanContext(linkedSpanCtx)))
	}
	return tracer.Start(ctx, spanName, opts...)
}

// StartLinkedSpanMulti starts a new span linked to multiple valid upstream SpanContexts.
func StartLinkedSpanMulti(
	ctx context.Context,
	tracer trace.Tracer,
	spanName string,
	linked []trace.SpanContext,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	links := make([]trace.Link, 0, len(linked))
	for _, sc := range linked {
		if sc.IsValid() {
			links = append(links, LinkFromSpanContext(sc))
		}
	}
	if len(links) > 0 {
		opts = append(opts, trace.WithLinks(links...))
	}
	return tracer.Start(ctx, spanName, opts...)
}

// InjectTraceContext injects W3C TraceContext and Baggage from ctx into carrier.
func InjectTraceContext(ctx context.Context, carrier propagation.TextMapCarrier) {
	otel.GetTextMapPropagator().Inject(ctx, carrier)
}

// ExtractTraceContext extracts W3C TraceContext and Baggage from carrier into ctx.
func ExtractTraceContext(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

type noopSpanExporter struct{}

func (noopSpanExporter) ExportSpans(context.Context, []sdktrace.ReadOnlySpan) error { return nil }
func (noopSpanExporter) Shutdown(context.Context) error                             { return nil }

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/nats-io/nats.go"
	"go.opentelemetry.io/otel/propagation"
)

// Standard W3C trace propagation header keys transported over NATS message headers.
const (
	HeaderTraceparent = "traceparent"
	HeaderTracestate  = "tracestate"
	HeaderBaggage     = "baggage"
	HeaderContentType = "Content-Type"
)

// MapHeaderCarrier adapts a map[string]string to OpenTelemetry propagation.TextMapCarrier
// with case-insensitive header lookup so W3C traceparent/tracestate/baggage round-trip cleanly.
type MapHeaderCarrier map[string]string

var _ propagation.TextMapCarrier = (MapHeaderCarrier)(nil)

// Get returns the value associated with key (case-insensitive).
func (m MapHeaderCarrier) Get(key string) string {
	if v, ok := m[key]; ok {
		return v
	}
	for k, v := range m {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// Set stores key=value in the header map.
func (m MapHeaderCarrier) Set(key, value string) {
	m[key] = value
}

// Keys lists all keys stored in the carrier.
func (m MapHeaderCarrier) Keys() []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// InjectTraceHeaders merges W3C TraceContext/Baggage extracted from ctx with optional
// caller-supplied headers. Explicit caller headers take precedence over injected headers.
func InjectTraceHeaders(ctx context.Context, headerMaps ...map[string]string) map[string]string {
	out := make(map[string]string)
	if ctx != nil {
		telemetry.InjectTraceContext(ctx, MapHeaderCarrier(out))
	}
	for _, hm := range headerMaps {
		for k, v := range hm {
			if k == "" {
				continue
			}
			// Remove any existing case-variant before overriding.
			for existing := range out {
				if strings.EqualFold(existing, k) && existing != k {
					delete(out, existing)
				}
			}
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExtractTraceContext extracts W3C TraceContext and Baggage from NATS headers into ctx.
func ExtractTraceContext(ctx context.Context, headers map[string]string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(headers) == 0 {
		return ctx
	}
	return telemetry.ExtractTraceContext(ctx, MapHeaderCarrier(headers))
}

// ScrubPublishPayload enforces Boundary #2 DLP scrubbing on every event bus payload
// using telemetry.BoundaryEventBus.
func ScrubPublishPayload(scrubber *telemetry.Scrubber, data []byte) []byte {
	if len(data) == 0 {
		return data
	}
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return scrubber.ScrubJSONWithBoundary(telemetry.BoundaryEventBus, data)
}

// Publish scrubs data through Boundary #2 DLP middleware, injects W3C traceparent
// headers from ctx, and publishes the message to NATS JetStream.
func (c *Client) Publish(ctx context.Context, subject string, data []byte, headers ...map[string]string) (*PublishAck, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	if subject == "" {
		return nil, fmt.Errorf("events: publish subject is required")
	}

	scrubbed := ScrubPublishPayload(c.scrubber, data)
	mergedHeaders := InjectTraceHeaders(ctx, headers...)

	msg := nats.NewMsg(subject)
	msg.Data = scrubbed
	if len(mergedHeaders) > 0 {
		msg.Header = make(nats.Header, len(mergedHeaders))
		for k, v := range mergedHeaders {
			msg.Header.Set(k, v)
		}
	}

	ack, err := c.js.PublishMsg(ctx, msg)
	if err != nil {
		return nil, fmt.Errorf("events: publish %s: %w", subject, err)
	}
	return &PublishAck{
		Stream:   ack.Stream,
		Sequence: ack.Sequence,
	}, nil
}

// PublishJSON marshals v as JSON, scrubs secrets and PII via Boundary #2 DLP middleware,
// propagates W3C trace headers, and publishes to JetStream.
func (c *Client) PublishJSON(ctx context.Context, subject string, v any, headers ...map[string]string) (*PublishAck, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("events: marshal json for %s: %w", subject, err)
	}
	withCT := make([]map[string]string, 0, len(headers)+1)
	withCT = append(withCT, map[string]string{HeaderContentType: "application/json"})
	withCT = append(withCT, headers...)
	return c.Publish(ctx, subject, raw, withCT...)
}

// RawPublishFunc represents a low-level publish transport wrapped by DLPPublisher.
type RawPublishFunc func(ctx context.Context, subject string, data []byte, headers map[string]string) (*PublishAck, error)

// DLPPublisher wraps any raw publish function with mandatory Boundary #2 DLP scrubbing
// and W3C traceparent header propagation.
type DLPPublisher struct {
	raw      RawPublishFunc
	scrubber *telemetry.Scrubber
}

var _ Publisher = (*DLPPublisher)(nil)

// NewDLPPublisher constructs a Boundary #2 DLP-enforcing Publisher middleware.
func NewDLPPublisher(raw RawPublishFunc, scrubber *telemetry.Scrubber) *DLPPublisher {
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return &DLPPublisher{
		raw:      raw,
		scrubber: scrubber,
	}
}

// Publish scrubs data via Boundary #2 DLP, attaches W3C trace headers, and delegates to raw.
func (p *DLPPublisher) Publish(ctx context.Context, subject string, data []byte, headers ...map[string]string) (*PublishAck, error) {
	if p.raw == nil {
		return nil, fmt.Errorf("events: raw publisher is nil")
	}
	if subject == "" {
		return nil, fmt.Errorf("events: publish subject is required")
	}
	scrubbed := ScrubPublishPayload(p.scrubber, data)
	merged := InjectTraceHeaders(ctx, headers...)
	return p.raw(ctx, subject, scrubbed, merged)
}

// PublishJSON marshals v as JSON and publishes it through Boundary #2 DLP middleware.
func (p *DLPPublisher) PublishJSON(ctx context.Context, subject string, v any, headers ...map[string]string) (*PublishAck, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("events: marshal json for %s: %w", subject, err)
	}
	withCT := make([]map[string]string, 0, len(headers)+1)
	withCT = append(withCT, map[string]string{HeaderContentType: "application/json"})
	withCT = append(withCT, headers...)
	return p.Publish(ctx, subject, raw, withCT...)
}

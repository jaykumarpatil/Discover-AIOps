package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"go.opentelemetry.io/otel/trace"
)

// ErrorDetail matches the canonical AIOps structured error envelope (01 §4.12 & 02 §6.2).
type ErrorDetail struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details"`
	Retryable bool           `json:"retryable"`
	TraceID   string         `json:"trace_id"`
}

// ErrorEnvelope wraps ErrorDetail under the canonical "error" key.
type ErrorEnvelope struct {
	Error ErrorDetail `json:"error"`
}

func traceIDFromRequest(r *http.Request) string {
	if r == nil {
		return ""
	}
	if sc := trace.SpanContextFromContext(r.Context()); sc.IsValid() {
		return sc.TraceID().String()
	}
	// Fallback: parse trace-id field from incoming W3C traceparent (00-<32hex>-<16hex>-<2hex>).
	if tp := strings.TrimSpace(r.Header.Get("traceparent")); tp != "" {
		parts := strings.Split(tp, "-")
		if len(parts) >= 2 && len(parts[1]) == 32 {
			return parts[1]
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string, details map[string]any, retryable bool) {
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, status, ErrorEnvelope{
		Error: ErrorDetail{
			Code:      code,
			Message:   message,
			Details:   details,
			Retryable: retryable,
			TraceID:   traceIDFromRequest(r),
		},
	})
}

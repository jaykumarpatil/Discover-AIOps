// Package server implements the HTTP API, A2A coordinator endpoints, Gitea HMAC
// webhooks, Read-Only SRE MCP server, Chaos Layer 1 guard, and 10s heartbeat loop
// for services/adk-orchestrator (01 §4.12, 02 §6.2).
package server

import (
	"context"
	"encoding/json"
	"net/http"

	"go.opentelemetry.io/otel/trace"
)

// Canonical machine-readable UPPER_SNAKE error codes (01 §4.12 & prompt contract).
const (
	ErrCodeChaosForbiddenInProd     = "CHAOS_FORBIDDEN_IN_PROD"
	ErrCodeHITLRequired             = "HITL_REQUIRED"
	ErrCodeApprovalExpired          = "APPROVAL_EXPIRED"
	ErrCodeStaleResourceVersion     = "STALE_RESOURCE_VERSION"
	ErrCodeMigrationConfirmRequired = "MIGRATION_CONFIRM_REQUIRED"
	ErrCodeSyncTrainBlocked         = "SYNC_TRAIN_BLOCKED"
	ErrCodeTimeoutBudgetViolation   = "TIMEOUT_BUDGET_VIOLATION"
	ErrCodeLeaseLocked              = "LEASE_LOCKED"
	ErrCodeRollbackCooldownActive   = "ROLLBACK_COOLDOWN_ACTIVE"
	ErrCodeLLMBudgetCapReached      = "LLM_BUDGET_CAP_REACHED"
	ErrCodeCosignVerificationFailed = "COSIGN_VERIFICATION_FAILED"
	ErrCodeTrivyCriticalBlock       = "TRIVY_CRITICAL_BLOCK"
	ErrCodeMergeConflict            = "MERGE_CONFLICT"
	ErrCodeUnauthorized             = "UNAUTHORIZED"
	ErrCodeBadRequest               = "BAD_REQUEST"
	ErrCodeNotFound                 = "NOT_FOUND"
	ErrCodeInternalError            = "INTERNAL_ERROR"
)

// ErrorBody is the inner payload of the canonical structured error envelope.
type ErrorBody struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Details   map[string]any `json:"details,omitempty"`
	Retryable bool           `json:"retryable"`
	TraceID   string         `json:"trace_id,omitempty"`
}

// ErrorEnvelope is the canonical non-2xx JSON response format across the control plane.
type ErrorEnvelope struct {
	Error ErrorBody `json:"error"`
}

func traceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		return sc.TraceID().String()
	}
	return ""
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string, details map[string]any, retryable bool) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(ErrorEnvelope{
		Error: ErrorBody{
			Code:      code,
			Message:   msg,
			Details:   details,
			Retryable: retryable,
			TraceID:   traceIDFromContext(r.Context()),
		},
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

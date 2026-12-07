// Package notify implements the 100% OSI Generic Signed Webhook notifier
// computing HMAC-SHA256 signatures in `X-AIOps-Signature-256` with bounded
// exponential backoff retries (01 §3.6).
package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	SignatureHeader    = "X-AIOps-Signature-256"
	DefaultMaxAttempts = 3
	DefaultBaseBackoff = 200 * time.Millisecond
)

// AlertEvent is the structured payload sent to the configured Generic Signed Webhook.
type AlertEvent struct {
	EventType string         `json:"event_type"` // "hitl_required" | "budget_cap_reached" | "incident_opened" | "rollback_executed"
	Severity  string         `json:"severity"`   // "info" | "warning" | "critical"
	Env       string         `json:"env,omitempty"`
	Owner     string         `json:"owner,omitempty"`
	Repo      string         `json:"repo,omitempty"`
	Title     string         `json:"title"`
	Message   string         `json:"message"`
	TraceID   string         `json:"trace_id,omitempty"`
	Details   map[string]any `json:"details,omitempty"`
	Timestamp time.Time      `json:"timestamp"`
}

// WebhookNotifier dispatches HMAC-SHA256 signed JSON alerts with exponential backoff.
type WebhookNotifier struct {
	URL         string
	Secret      string
	HTTPClient  *http.Client
	MaxAttempts int
	BaseBackoff time.Duration
}

// NewWebhookNotifier constructs a Generic Signed Webhook notifier.
func NewWebhookNotifier(url, secret string, client *http.Client) *WebhookNotifier {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	return &WebhookNotifier{
		URL:         strings.TrimSpace(url),
		Secret:      secret,
		HTTPClient:  client,
		MaxAttempts: DefaultMaxAttempts,
		BaseBackoff: DefaultBaseBackoff,
	}
}

// ComputeSignature computes `"sha256=<hex>"` HMAC-SHA256 over body using secret.
func ComputeSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// VerifySignature verifies an `X-AIOps-Signature-256` header in constant time.
func VerifySignature(secret, header string, body []byte) bool {
	expected := ComputeSignature(secret, body)
	return hmac.Equal([]byte(strings.TrimSpace(header)), []byte(expected))
}

// Send marshals ev, signs it with X-AIOps-Signature-256, and POSTs with exponential backoff.
func (n *WebhookNotifier) Send(ctx context.Context, ev AlertEvent) error {
	if n == nil || n.URL == "" {
		return nil // no-op when webhook URL is unconfigured
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	body, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("notify: marshal event: %w", err)
	}
	sig := ComputeSignature(n.Secret, body)

	attempts := n.MaxAttempts
	if attempts <= 0 {
		attempts = DefaultMaxAttempts
	}
	backoff := n.BaseBackoff
	if backoff <= 0 {
		backoff = DefaultBaseBackoff
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			wait := backoff * (1 << (attempt - 1))
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(wait):
			}
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, n.URL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(SignatureHeader, sig)

		resp, err := n.HTTPClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("notify: webhook returned HTTP %d", resp.StatusCode)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return lastErr
		}
	}
	if lastErr == nil {
		lastErr = errors.New("notify: webhook delivery failed")
	}
	return lastErr
}

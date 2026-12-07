package notify

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhookNotifierHMACSignatureAndBackoffRetry(t *testing.T) {
	var attempts atomic.Int32
	var lastSig string
	var lastBody []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		lastSig = r.Header.Get(SignatureHeader)
		lastBody, _ = io.ReadAll(r.Body)
		if n < 2 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	notifier := NewWebhookNotifier(srv.URL, "super-hmac-secret", srv.Client())
	notifier.BaseBackoff = 5 * time.Millisecond
	notifier.MaxAttempts = 3

	err := notifier.Send(context.Background(), AlertEvent{
		EventType: "budget_cap_reached",
		Severity:  "critical",
		Env:       "prod",
		Title:     "Daily Gemini USD cap reached",
		Message:   "Escalated to human SRE",
	})
	if err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 2 attempts with backoff retry, got %d", attempts.Load())
	}
	if !VerifySignature("super-hmac-secret", lastSig, lastBody) {
		t.Fatalf("HMAC-SHA256 verification failed for sig=%q", lastSig)
	}
	if VerifySignature("wrong-secret", lastSig, lastBody) {
		t.Fatal("HMAC verification must reject wrong secret")
	}
}

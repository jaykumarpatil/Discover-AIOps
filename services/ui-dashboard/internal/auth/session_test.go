package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionStoreProdCookieDefaultsAndLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)
	store := NewSessionStore(SessionStoreConfig{
		TTL: 1 * time.Hour,
		Validator: StaticTokenValidator{
			ExpectedToken: "op-secret-token-123",
		},
		Clock: func() time.Time { return now },
	})

	if store.CookieName() != CookieNameProd {
		t.Fatalf("expected production cookie name %q, got %q", CookieNameProd, store.CookieName())
	}

	// Wrong token rejected.
	if _, err := store.ValidateAndCreate(context.Background(), "jay", "wrong-token"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}

	// Valid token creates session.
	sess, err := store.ValidateAndCreate(context.Background(), "jay", "op-secret-token-123")
	if err != nil {
		t.Fatalf("ValidateAndCreate failed: %v", err)
	}
	if sess.OperatorID != "jay" || sess.Token != "op-secret-token-123" || sess.ID == "" {
		t.Fatalf("unexpected session: %+v", sess)
	}

	rec := httptest.NewRecorder()
	store.SetSessionCookie(rec, sess)
	setCookie := rec.Header().Get("Set-Cookie")
	for _, want := range []string{
		"__Host-aiops_session=",
		"Path=/",
		"HttpOnly",
		"Secure",
		"SameSite=Lax",
	} {
		if !strings.Contains(setCookie, want) {
			t.Fatalf("expected Set-Cookie %q to contain %q", setCookie, want)
		}
	}
	if strings.Contains(setCookie, "op-secret-token-123") {
		t.Fatalf("Set-Cookie must never expose raw Bearer token")
	}

	// LookupRequest resolves the cookie.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/repos", nil)
	req.AddCookie(&http.Cookie{Name: CookieNameProd, Value: sess.ID})
	req.AddCookie(&http.Cookie{Name: "other_cookie", Value: "keepme"})
	got, ok := store.LookupRequest(req)
	if !ok || got.OperatorID != "jay" || got.Token != "op-secret-token-123" {
		t.Fatalf("LookupRequest failed: ok=%v sess=%+v", ok, got)
	}

	// StripSessionCookies removes BFF cookie while preserving unrelated cookies.
	stripped := StripSessionCookies(req)
	if strings.Contains(stripped, CookieNameProd) || stripped != "other_cookie=keepme" {
		t.Fatalf("unexpected stripped cookie header: %q", stripped)
	}

	// Expiry invalidates session.
	now = now.Add(2 * time.Hour)
	if _, ok := store.Get(sess.ID); ok {
		t.Fatalf("expected expired session to be rejected")
	}
}

func TestSessionStoreInsecureDevFallbackOnlyWhenExplicit(t *testing.T) {
	store := NewSessionStore(SessionStoreConfig{
		AllowInsecureHTTP: true,
		Validator:         StaticTokenValidator{ExpectedToken: "dev-tok"},
	})
	if store.CookieName() != CookieNameDevFallback {
		t.Fatalf("expected dev fallback cookie %q, got %q", CookieNameDevFallback, store.CookieName())
	}

	sess, err := store.ValidateAndCreate(context.Background(), "dev-op", "dev-tok")
	if err != nil {
		t.Fatalf("ValidateAndCreate: %v", err)
	}
	rec := httptest.NewRecorder()
	store.SetSessionCookie(rec, sess)
	setCookie := rec.Header().Get("Set-Cookie")
	if strings.Contains(setCookie, "Secure") {
		t.Fatalf("expected dev insecure fallback to omit Secure, got %q", setCookie)
	}
	if !strings.Contains(setCookie, "HttpOnly") || !strings.Contains(setCookie, "SameSite=Lax") {
		t.Fatalf("expected HttpOnly and SameSite=Lax even in dev fallback, got %q", setCookie)
	}
}

func TestOrchestratorTokenValidator(t *testing.T) {
	var seenAuth, seenOp string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenOp = r.Header.Get("X-Operator-ID")
		if seenAuth == "Bearer valid-orch-tok" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer upstream.Close()

	val := OrchestratorTokenValidator{
		BaseURL:    upstream.URL,
		HTTPClient: upstream.Client(),
	}

	if err := val.Validate(context.Background(), "sre-alice", "valid-orch-tok"); err != nil {
		t.Fatalf("expected valid token to succeed, got %v", err)
	}
	if seenAuth != "Bearer valid-orch-tok" || seenOp != "sre-alice" {
		t.Fatalf("unexpected headers forwarded: auth=%q op=%q", seenAuth, seenOp)
	}

	if err := val.Validate(context.Background(), "sre-alice", "bad-tok"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("expected ErrInvalidCredentials, got %v", err)
	}
}

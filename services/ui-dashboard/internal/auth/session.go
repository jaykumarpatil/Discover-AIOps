package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// CookieNameProd is the hardened __Host- prefixed session cookie enforced by default.
	// Per RFC 6265bis, __Host- cookies require Secure, Path=/, and no Domain attribute.
	CookieNameProd = "__Host-aiops_session"

	// CookieNameDevFallback is ONLY used when AllowInsecureHTTP is explicitly enabled
	// for local non-TLS HTTP development/testing.
	CookieNameDevFallback = "aiops_session"

	DefaultSessionTTL = 12 * time.Hour
)

var (
	ErrInvalidCredentials = errors.New("auth: invalid operator credentials")
	ErrValidatorUnavail   = errors.New("auth: upstream token validator unreachable")
)

// Session holds server-side BFF operator session state.
// Token is never serialized to JSON responses or exposed back to browsers.
type Session struct {
	ID         string    `json:"-"`
	OperatorID string    `json:"operator_id"`
	Token      string    `json:"-"`
	CreatedAt  time.Time `json:"created_at"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// TokenValidator verifies an operator Bearer token before issuing a BFF session cookie.
type TokenValidator interface {
	Validate(ctx context.Context, operatorID, token string) error
}

// TokenValidatorFunc adapts a function to TokenValidator.
type TokenValidatorFunc func(ctx context.Context, operatorID, token string) error

// Validate calls f(ctx, operatorID, token).
func (f TokenValidatorFunc) Validate(ctx context.Context, operatorID, token string) error {
	return f(ctx, operatorID, token)
}

// StaticTokenValidator validates tokens against a configured operator token using
// constant-time comparison.
type StaticTokenValidator struct {
	ExpectedToken string
}

// Validate checks token in constant time.
func (v StaticTokenValidator) Validate(_ context.Context, operatorID, token string) error {
	if strings.TrimSpace(operatorID) == "" || strings.TrimSpace(token) == "" {
		return ErrInvalidCredentials
	}
	if v.ExpectedToken == "" {
		return ErrInvalidCredentials
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(v.ExpectedToken)) != 1 {
		return ErrInvalidCredentials
	}
	return nil
}

// OrchestratorTokenValidator validates an operator Bearer token against adk-orchestrator.
type OrchestratorTokenValidator struct {
	BaseURL    string
	VerifyPath string
	HTTPClient *http.Client
}

// Validate sends an authenticated probe carrying Authorization: Bearer and X-Operator-ID
// to adk-orchestrator and treats 2xx as valid, 401/403 as invalid credentials, and
// network/5xx errors as ErrValidatorUnavail.
func (v OrchestratorTokenValidator) Validate(ctx context.Context, operatorID, token string) error {
	if strings.TrimSpace(operatorID) == "" || strings.TrimSpace(token) == "" {
		return ErrInvalidCredentials
	}
	base := strings.TrimRight(strings.TrimSpace(v.BaseURL), "/")
	if base == "" {
		return ErrValidatorUnavail
	}
	path := v.VerifyPath
	if path == "" {
		path = "/api/v1/repos"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrValidatorUnavail, err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Operator-ID", operatorID)
	req.Header.Set("Accept", "application/json")

	client := v.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrValidatorUnavail, err)
	}
	defer resp.Body.Close()

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return ErrInvalidCredentials
	default:
		return fmt.Errorf("%w: upstream returned HTTP %d", ErrValidatorUnavail, resp.StatusCode)
	}
}

// SessionStoreConfig configures a BFF SessionStore.
type SessionStoreConfig struct {
	TTL               time.Duration
	AllowInsecureHTTP bool
	Validator         TokenValidator
	Clock             func() time.Time
}

// SessionStore manages server-side BFF sessions and hardened HttpOnly cookies.
type SessionStore struct {
	mu                sync.RWMutex
	sessions          map[string]*Session
	ttl               time.Duration
	allowInsecureHTTP bool
	validator         TokenValidator
	nowFn             func() time.Time
}

// NewSessionStore creates a thread-safe BFF SessionStore.
func NewSessionStore(cfg SessionStoreConfig) *SessionStore {
	ttl := cfg.TTL
	if ttl <= 0 {
		ttl = DefaultSessionTTL
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &SessionStore{
		sessions:          make(map[string]*Session),
		ttl:               ttl,
		allowInsecureHTTP: cfg.AllowInsecureHTTP,
		validator:         cfg.Validator,
		nowFn:             nowFn,
	}
}

// CookieName returns __Host-aiops_session in production defaults, and only falls back
// when AllowInsecureHTTP is explicitly enabled for local non-TLS HTTP testing.
func (s *SessionStore) CookieName() string {
	if s.allowInsecureHTTP {
		return CookieNameDevFallback
	}
	return CookieNameProd
}

// ValidateAndCreate verifies operator credentials and creates a new server-side session.
func (s *SessionStore) ValidateAndCreate(ctx context.Context, operatorID, token string) (*Session, error) {
	op := strings.TrimSpace(operatorID)
	tok := strings.TrimSpace(token)
	if op == "" || tok == "" {
		return nil, ErrInvalidCredentials
	}
	if s.validator != nil {
		if err := s.validator.Validate(ctx, op, tok); err != nil {
			return nil, err
		}
	}

	id, err := generateSessionID()
	if err != nil {
		return nil, fmt.Errorf("auth: generate session id: %w", err)
	}

	now := s.nowFn().UTC()
	sess := &Session{
		ID:         id,
		OperatorID: op,
		Token:      tok,
		CreatedAt:  now,
		ExpiresAt:  now.Add(s.ttl),
	}

	s.mu.Lock()
	s.pruneExpiredLocked(now)
	s.sessions[id] = sess
	s.mu.Unlock()

	return cloneSession(sess), nil
}

// Get returns the active session for sessionID if present and unexpired.
func (s *SessionStore) Get(sessionID string) (*Session, bool) {
	if sessionID == "" {
		return nil, false
	}
	now := s.nowFn().UTC()
	s.mu.RLock()
	sess, ok := s.sessions[sessionID]
	s.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if now.After(sess.ExpiresAt) {
		s.mu.Lock()
		delete(s.sessions, sessionID)
		s.mu.Unlock()
		return nil, false
	}
	return cloneSession(sess), true
}

// Delete revokes a session by ID.
func (s *SessionStore) Delete(sessionID string) {
	if sessionID == "" {
		return
	}
	s.mu.Lock()
	delete(s.sessions, sessionID)
	s.mu.Unlock()
}

// LookupRequest extracts and resolves the BFF session cookie from an incoming HTTP request.
func (s *SessionStore) LookupRequest(r *http.Request) (*Session, bool) {
	if r == nil {
		return nil, false
	}
	if c, err := r.Cookie(CookieNameProd); err == nil && c.Value != "" {
		if sess, ok := s.Get(c.Value); ok {
			return sess, true
		}
	}
	if s.allowInsecureHTTP {
		if c, err := r.Cookie(CookieNameDevFallback); err == nil && c.Value != "" {
			if sess, ok := s.Get(c.Value); ok {
				return sess, true
			}
		}
	}
	return nil, false
}

// SetSessionCookie writes the hardened HttpOnly session cookie to w.
// Production defaults strictly emit:
//   Set-Cookie: __Host-aiops_session=<id>; Path=/; HttpOnly; Secure; SameSite=Lax
func (s *SessionStore) SetSessionCookie(w http.ResponseWriter, sess *Session) {
	if sess == nil {
		return
	}
	maxAge := int(time.Until(sess.ExpiresAt).Seconds())
	if s.nowFn != nil {
		maxAge = int(sess.ExpiresAt.Sub(s.nowFn().UTC()).Seconds())
	}
	if maxAge < 1 {
		maxAge = int(s.ttl.Seconds())
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.CookieName(),
		Value:    sess.ID,
		Path:     "/",
		MaxAge:   maxAge,
		Expires:  sess.ExpiresAt,
		HttpOnly: true,
		Secure:   !s.allowInsecureHTTP,
		SameSite: http.SameSiteLaxMode,
	})
}

// ClearSessionCookie expires the session cookie on w.
func (s *SessionStore) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.CookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		HttpOnly: true,
		Secure:   !s.allowInsecureHTTP,
		SameSite: http.SameSiteLaxMode,
	})
}

// StripSessionCookies returns a Cookie header string with BFF session cookies removed
// so internal session IDs are not forwarded upstream to adk-orchestrator.
func StripSessionCookies(r *http.Request) string {
	if r == nil {
		return ""
	}
	cookies := r.Cookies()
	if len(cookies) == 0 {
		return ""
	}
	kept := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c.Name == CookieNameProd || c.Name == CookieNameDevFallback {
			continue
		}
		kept = append(kept, c.Name+"="+c.Value)
	}
	return strings.Join(kept, "; ")
}

func (s *SessionStore) pruneExpiredLocked(now time.Time) {
	for id, sess := range s.sessions {
		if now.After(sess.ExpiresAt) {
			delete(s.sessions, id)
		}
	}
}

func cloneSession(sess *Session) *Session {
	if sess == nil {
		return nil
	}
	cp := *sess
	return &cp
}

func generateSessionID() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

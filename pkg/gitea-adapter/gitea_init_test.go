package giteaadapter_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
)

func TestGiteaInitHelpers(t *testing.T) {
	var (
		mu             sync.Mutex
		orgs           = map[string]map[string]any{}
		tokens         = []map[string]any{}
		nextTokenID    = int64(1)
		deletedTokens  = []string{}
		runnerCalls    = []string{}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := r.URL.Path

		mu.Lock()
		defer mu.Unlock()

		switch {
		case p == "/api/v1/version":
			_, _ = w.Write([]byte(`{"version":"1.22.3"}`))
		case p == "/api/v1/orgs" && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			name, _ := body["username"].(string)
			org := map[string]any{
				"id":          int64(len(orgs) + 1),
				"username":    name,
				"full_name":   body["full_name"],
				"description": body["description"],
				"visibility":  body["visibility"],
			}
			orgs[name] = org
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(org)
		case strings.HasPrefix(p, "/api/v1/orgs/") && r.Method == http.MethodGet && !strings.Contains(p, "/actions/"):
			name := strings.TrimPrefix(p, "/api/v1/orgs/")
			org, ok := orgs[name]
			if !ok {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(org)
		case strings.HasPrefix(p, "/api/v1/users/") && strings.HasSuffix(p, "/tokens") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(tokens)
		case strings.HasPrefix(p, "/api/v1/users/") && strings.HasSuffix(p, "/tokens") && r.Method == http.MethodPost:
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			id := nextTokenID
			nextTokenID++
			raw := "gitea-pat-secret-" + body["name"].(string)
			tok := map[string]any{
				"id":               id,
				"name":             body["name"],
				"sha1":             raw,
				"token_last_eight": raw[len(raw)-8:],
			}
			tokens = append(tokens, tok)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(tok)
		case strings.HasPrefix(p, "/api/v1/users/") && strings.Contains(p, "/tokens/") && r.Method == http.MethodDelete:
			idStr := p[strings.LastIndex(p, "/")+1:]
			deletedTokens = append(deletedTokens, idStr)
			tokens = nil
			w.WriteHeader(http.StatusNoContent)
		case p == "/api/v1/admin/actions/runners/registration-token" && r.Method == http.MethodPost:
			runnerCalls = append(runnerCalls, "admin")
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "runner-reg-admin-xyz"})
		case strings.HasPrefix(p, "/api/v1/orgs/") && strings.HasSuffix(p, "/actions/runners/registration-token") && r.Method == http.MethodPost:
			runnerCalls = append(runnerCalls, "org")
			_ = json.NewEncoder(w).Encode(map[string]any{"token": "runner-reg-org-abc"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	client, err := giteaadapter.NewClient(giteaadapter.Config{
		BaseURL:  srv.URL,
		Username: "admin",
		Password: "super-secret-password",
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// 1. EnsureOrganization — creates aiops-cache on first call, idempotent on second.
	org1, err := giteaadapter.EnsureOrganization(ctx, client, "", "")
	if err != nil || !org1.Created || org1.Name != giteaadapter.DefaultCacheOrg {
		t.Fatalf("EnsureOrganization create: org=%+v err=%v", org1, err)
	}
	org2, err := giteaadapter.EnsureOrganization(ctx, client, "aiops-cache", "")
	if err != nil || org2.Created || org2.Name != "aiops-cache" {
		t.Fatalf("EnsureOrganization idempotent: org=%+v err=%v", org2, err)
	}

	// 2. EnsureAdminToken — creates, then idempotent, then rotates when RecreateIfExists=true.
	tok1, err := giteaadapter.EnsureAdminToken(ctx, client, giteaadapter.AdminTokenOptions{
		TokenName: "aiops-bootstrap",
	})
	if err != nil || tok1.AlreadyExisted || tok1.Token == "" {
		t.Fatalf("EnsureAdminToken create: tok=%+v err=%v", tok1, err)
	}
	tok2, err := giteaadapter.EnsureAdminToken(ctx, client, giteaadapter.AdminTokenOptions{
		TokenName: "aiops-bootstrap",
	})
	if err != nil || !tok2.AlreadyExisted {
		t.Fatalf("EnsureAdminToken idempotent: tok=%+v err=%v", tok2, err)
	}
	tok3, err := giteaadapter.EnsureAdminToken(ctx, client, giteaadapter.AdminTokenOptions{
		TokenName:        "aiops-bootstrap",
		RecreateIfExists: true,
	})
	if err != nil || tok3.AlreadyExisted || tok3.Token == "" || len(deletedTokens) != 1 {
		t.Fatalf("EnsureAdminToken rotate: tok=%+v deleted=%v err=%v", tok3, deletedTokens, err)
	}

	// Token-only client without BasicAuth must return ErrBasicAuthRequired.
	patOnlyClient, err := giteaadapter.NewClient(giteaadapter.Config{BaseURL: srv.URL, Token: "pat"})
	if err != nil {
		t.Fatalf("NewClient pat-only: %v", err)
	}
	if _, err := giteaadapter.EnsureAdminToken(ctx, patOnlyClient, giteaadapter.AdminTokenOptions{TokenName: "x"}); !errors.Is(err, giteaadapter.ErrBasicAuthRequired) {
		t.Fatalf("expected ErrBasicAuthRequired, got %v", err)
	}

	// 3. EnsureRunnerRegistrationToken — both global admin and org-scoped.
	adminRegTok, err := giteaadapter.EnsureRunnerRegistrationToken(ctx, client, "")
	if err != nil || adminRegTok != "runner-reg-admin-xyz" {
		t.Fatalf("EnsureRunnerRegistrationToken(admin): tok=%q err=%v", adminRegTok, err)
	}
	orgRegTok, err := giteaadapter.EnsureRunnerRegistrationToken(ctx, client, "aiops-cache")
	if err != nil || orgRegTok != "runner-reg-org-abc" {
		t.Fatalf("EnsureRunnerRegistrationToken(org): tok=%q err=%v", orgRegTok, err)
	}
	if len(runnerCalls) != 2 {
		t.Fatalf("unexpected runner registration calls: %v", runnerCalls)
	}
}

func TestBuildImagePullSecretDockerConfigJSON(t *testing.T) {
	raw, err := giteaadapter.BuildImagePullSecretDockerConfigJSON("https://gitea.demo.test/", "admin", "tok123", "ops@demo.test")
	if err != nil {
		t.Fatalf("BuildImagePullSecretDockerConfigJSON: %v", err)
	}

	var parsed struct {
		Auths map[string]struct {
			Username string `json:"username"`
			Password string `json:"password"`
			Email    string `json:"email"`
			Auth     string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal dockerconfigjson: %v", err)
	}
	entry, ok := parsed.Auths["gitea.demo.test"]
	if !ok {
		t.Fatalf("expected normalized host key 'gitea.demo.test', got %+v", parsed.Auths)
	}
	expectedAuth := base64.StdEncoding.EncodeToString([]byte("admin:tok123"))
	if entry.Username != "admin" || entry.Password != "tok123" || entry.Email != "ops@demo.test" || entry.Auth != expectedAuth {
		t.Fatalf("unexpected auth entry: %+v", entry)
	}

	if _, err := giteaadapter.BuildImagePullSecretDockerConfigJSON("", "admin", "tok", ""); !errors.Is(err, giteaadapter.ErrInvalidArgument) {
		t.Fatalf("expected ErrInvalidArgument for empty host, got %v", err)
	}
}

func TestVerifyWebhookSignature(t *testing.T) {
	secret := "whsec_aiops_super_secret"
	body := []byte(`{"ref":"refs/heads/main","repository":{"full_name":"admin/go-gateway-svc"}}`)

	sig := giteaadapter.ComputeWebhookSignature(secret, body)
	if !giteaadapter.VerifyWebhookSignature(secret, sig, body) {
		t.Fatalf("expected raw hex X-Gitea-Signature to verify")
	}
	if !giteaadapter.VerifyWebhookSignature(secret, "sha256="+sig, body) {
		t.Fatalf("expected sha256= prefixed X-Hub-Signature-256 to verify")
	}
	if giteaadapter.VerifyWebhookSignature(secret, sig, []byte(`{"tampered":true}`)) {
		t.Fatalf("tampered payload must fail HMAC verification")
	}
	if giteaadapter.VerifyWebhookSignature("wrong-secret", sig, body) {
		t.Fatalf("wrong secret must fail HMAC verification")
	}
	if giteaadapter.VerifyWebhookSignature("", sig, body) || giteaadapter.VerifyWebhookSignature(secret, "", body) || giteaadapter.VerifyWebhookSignature(secret, "not-hex", body) {
		t.Fatalf("empty or malformed inputs must fail HMAC verification")
	}
}

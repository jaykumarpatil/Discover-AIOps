package giteaadapter

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"code.gitea.io/sdk/gitea"
)

// DefaultCacheOrg is the canonical Gitea organization hosting Kaniko OCI layer
// caches and preflight test images (e.g. gitea.<domain>/aiops-cache/kaniko).
const DefaultCacheOrg = "aiops-cache"

// OrgSummary describes a Gitea organization created or verified during bootstrap.
type OrgSummary struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	FullName    string `json:"full_name,omitempty"`
	Description string `json:"description,omitempty"`
	Visibility  string `json:"visibility,omitempty"`
	Created     bool   `json:"created"`
}

// AdminTokenOptions configures EnsureAdminToken.
type AdminTokenOptions struct {
	TokenName        string   `json:"token_name"`
	Scopes           []string `json:"scopes,omitempty"` // defaults to ["all"]
	RecreateIfExists bool     `json:"recreate_if_exists,omitempty"`
}

// AdminTokenResult describes the outcome of EnsureAdminToken.
type AdminTokenResult struct {
	ID             int64  `json:"id"`
	Name           string `json:"name"`
	Token          string `json:"token,omitempty"` // only populated by Gitea on newly created tokens
	TokenLastEight string `json:"token_last_eight,omitempty"`
	AlreadyExisted bool   `json:"already_existed"`
}

// EnsureOrganization idempotently ensures orgName (default "aiops-cache") exists in Gitea.
func EnsureOrganization(ctx context.Context, client *Client, orgName, description string) (*OrgSummary, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: client is required", ErrInvalidArgument)
	}
	return client.EnsureOrganization(ctx, orgName, description)
}

// EnsureOrganization idempotently ensures orgName (default "aiops-cache") exists in Gitea.
func (c *Client) EnsureOrganization(ctx context.Context, orgName, description string) (*OrgSummary, error) {
	orgName = strings.TrimSpace(orgName)
	if orgName == "" {
		orgName = DefaultCacheOrg
	}
	if strings.TrimSpace(description) == "" {
		description = "AIOps platform OCI cache and preflight organization"
	}

	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	existing, resp, err := sdk.GetOrg(orgName)
	if err == nil && existing != nil {
		return &OrgSummary{
			ID:          existing.ID,
			Name:        existing.UserName,
			FullName:    existing.FullName,
			Description: existing.Description,
			Visibility:  existing.Visibility,
			Created:     false,
		}, nil
	}
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return nil, wrapGiteaErr(fmt.Sprintf("get organization %q", orgName), resp, err)
	}

	created, crResp, crErr := sdk.CreateOrg(gitea.CreateOrgOption{
		Name:        orgName,
		FullName:    orgName,
		Description: description,
		Visibility:  gitea.VisibleTypePublic,
	})
	if crErr != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("create organization %q", orgName), crResp, crErr)
	}
	return &OrgSummary{
		ID:          created.ID,
		Name:        created.UserName,
		FullName:    created.FullName,
		Description: created.Description,
		Visibility:  created.Visibility,
		Created:     true,
	}, nil
}

// EnsureAdminToken idempotently ensures a named Gitea API access token exists
// for the configured BasicAuth admin user. Because Gitea returns the raw token
// secret only once on creation, set RecreateIfExists=true during rotation.
func EnsureAdminToken(ctx context.Context, client *Client, opts AdminTokenOptions) (*AdminTokenResult, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: client is required", ErrInvalidArgument)
	}
	return client.EnsureAdminToken(ctx, opts)
}

// EnsureAdminToken idempotently ensures a named Gitea API access token exists.
func (c *Client) EnsureAdminToken(ctx context.Context, opts AdminTokenOptions) (*AdminTokenResult, error) {
	tokenName := strings.TrimSpace(opts.TokenName)
	if tokenName == "" {
		return nil, fmt.Errorf("%w: TokenName is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(c.username) == "" || strings.TrimSpace(c.password) == "" {
		return nil, fmt.Errorf("%w: username and password must be configured for token creation", ErrBasicAuthRequired)
	}

	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return nil, err
	}

	tokens, resp, err := sdk.ListAccessTokens(gitea.ListAccessTokensOptions{
		ListOptions: gitea.ListOptions{Page: 1, PageSize: defaultPageSize},
	})
	if err != nil {
		return nil, wrapGiteaErr("list access tokens", resp, err)
	}

	for _, tok := range tokens {
		if tok != nil && tok.Name == tokenName {
			if !opts.RecreateIfExists {
				return &AdminTokenResult{
					ID:             tok.ID,
					Name:           tok.Name,
					TokenLastEight: tok.TokenLastEight,
					AlreadyExisted: true,
				}, nil
			}
			delResp, delErr := sdk.DeleteAccessToken(tok.ID)
			if delErr != nil {
				return nil, wrapGiteaErr(fmt.Sprintf("delete existing access token %q", tokenName), delResp, delErr)
			}
			break
		}
	}

	scopes := make([]gitea.AccessTokenScope, 0, len(opts.Scopes))
	for _, s := range opts.Scopes {
		s = strings.TrimSpace(s)
		if s != "" {
			scopes = append(scopes, gitea.AccessTokenScope(s))
		}
	}
	if len(scopes) == 0 {
		scopes = []gitea.AccessTokenScope{gitea.AccessTokenScopeAll}
	}

	created, crResp, crErr := sdk.CreateAccessToken(gitea.CreateAccessTokenOption{
		Name:   tokenName,
		Scopes: scopes,
	})
	if crErr != nil {
		return nil, wrapGiteaErr(fmt.Sprintf("create access token %q", tokenName), crResp, crErr)
	}
	return &AdminTokenResult{
		ID:             created.ID,
		Name:           created.Name,
		Token:          created.Token,
		TokenLastEight: created.TokenLastEight,
		AlreadyExisted: false,
	}, nil
}

// EnsureRunnerRegistrationToken fetches a Gitea Actions runner registration token
// (global admin token when org is empty, or org-scoped token when org is specified).
func EnsureRunnerRegistrationToken(ctx context.Context, client *Client, org string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("%w: client is required", ErrInvalidArgument)
	}
	return client.EnsureRunnerRegistrationToken(ctx, org)
}

// EnsureRunnerRegistrationToken fetches a Gitea Actions runner registration token.
func (c *Client) EnsureRunnerRegistrationToken(ctx context.Context, org string) (string, error) {
	sdk, err := c.sdkForContext(ctx)
	if err != nil {
		return "", err
	}

	var (
		reg  *gitea.RegistrationToken
		resp *gitea.Response
	)
	org = strings.TrimSpace(org)
	if org == "" {
		reg, resp, err = sdk.CreateAdminActionRunnerRegistrationToken()
	} else {
		reg, resp, err = sdk.CreateOrgActionRunnerRegistrationToken(org)
	}
	if err != nil {
		return "", wrapGiteaErr("create runner registration token", resp, err)
	}
	if reg == nil || strings.TrimSpace(reg.Token) == "" {
		return "", fmt.Errorf("gitea returned an empty runner registration token")
	}
	return reg.Token, nil
}

type dockerConfigJSON struct {
	Auths map[string]dockerConfigAuth `json:"auths"`
}

type dockerConfigAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Email    string `json:"email,omitempty"`
	Auth     string `json:"auth"`
}

// BuildImagePullSecretDockerConfigJSON builds a standard Kubernetes
// kubernetes.io/dockerconfigjson secret payload for pulling/pushing images
// against the self-hosted Gitea OCI registry (e.g. gitea.<domain>).
func BuildImagePullSecretDockerConfigJSON(registryHost, username, passwordOrToken, email string) ([]byte, error) {
	host := normalizeRegistryHost(registryHost)
	if host == "" {
		return nil, fmt.Errorf("%w: registryHost is required", ErrInvalidArgument)
	}
	if strings.TrimSpace(username) == "" || strings.TrimSpace(passwordOrToken) == "" {
		return nil, fmt.Errorf("%w: username and passwordOrToken are required", ErrInvalidArgument)
	}

	authEncoded := base64.StdEncoding.EncodeToString([]byte(username + ":" + passwordOrToken))
	payload := dockerConfigJSON{
		Auths: map[string]dockerConfigAuth{
			host: {
				Username: username,
				Password: passwordOrToken,
				Email:    strings.TrimSpace(email),
				Auth:     authEncoded,
			},
		},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal dockerconfigjson: %w", err)
	}
	return data, nil
}

func normalizeRegistryHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil && u.Host != "" {
			return u.Host
		}
	}
	return strings.TrimRight(raw, "/")
}

// ComputeWebhookSignature computes the lowercase hex HMAC-SHA256 digest matching
// Gitea's X-Gitea-Signature webhook header.
func ComputeWebhookSignature(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyWebhookSignature performs constant-time HMAC-SHA256 verification of a
// Gitea webhook payload. It accepts both raw hex ("<hex>", X-Gitea-Signature)
// and prefixed ("sha256=<hex>", X-Hub-Signature-256) header formats.
func VerifyWebhookSignature(secret, signatureHeader string, body []byte) bool {
	if secret == "" || strings.TrimSpace(signatureHeader) == "" {
		return false
	}
	sig := strings.TrimSpace(signatureHeader)
	if strings.HasPrefix(strings.ToLower(sig), "sha256=") {
		sig = sig[len("sha256="):]
	}
	provided, err := hex.DecodeString(sig)
	if err != nil || len(provided) != sha256.Size {
		return false
	}

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(provided, expected)
}

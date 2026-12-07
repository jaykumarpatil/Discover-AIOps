// Package auth defines the locked Phase 6 enterprise IAM & Vault seams
// (AuthProvider -> Keycloak OIDC/SSO; VaultProvider -> OpenBao + ESO)
// and their Phase 1-5 static Bearer + write-only Kubernetes Secret adapters (01 §5.2).
package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strings"

	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
)

var (
	ErrUnauthorized = errors.New("auth: missing or invalid bearer credentials")
	ErrForbidden    = errors.New("auth: principal not authorized for action")
)

// Principal represents an authenticated operator or internal service identity.
type Principal struct {
	OperatorID string   `json:"operator_id"`
	Roles      []string `json:"roles,omitempty"`
	IsService  bool     `json:"is_service,omitempty"`
}

// AuthProvider is the locked Phase 6 IAM interface (01 §5.2).
// Phase 1-5 Adapter: Static Bearer Token + X-Operator-ID audit identity.
// Phase 6 Adapter:   Keycloak OIDC/JWT + RBAC group claims.
type AuthProvider interface {
	Authenticate(ctx context.Context, r *http.Request) (*Principal, error)
	Authorize(ctx context.Context, p *Principal, action, env, owner, repo string) error
}

// VaultProvider is the locked Phase 6 write-only secret storage interface (01 §5.2).
// Phase 1-5 Adapter: Write-Only K8s Secrets (app-secrets-<repo>) with SHA-256 fingerprint reads.
// Phase 6 Adapter:   OpenBao (MPL-2.0) + External Secrets Operator.
type VaultProvider interface {
	WriteAppSecrets(ctx context.Context, env, owner, repo string, kv map[string][]byte) ([]k8sdeployer.SecretFingerprint, error)
	ListSecretFingerprints(ctx context.Context, env, owner, repo string) ([]k8sdeployer.SecretFingerprint, error)
}

// StaticBearerAuthProvider implements Phase 1-5 constant-time Bearer + X-Operator-ID auth.
type StaticBearerAuthProvider struct {
	OperatorToken       string
	InternalBearerToken string
}

var _ AuthProvider = (*StaticBearerAuthProvider)(nil)

// Authenticate validates Authorization: Bearer <token> and X-Operator-ID.
func (a *StaticBearerAuthProvider) Authenticate(_ context.Context, r *http.Request) (*Principal, error) {
	if r == nil {
		return nil, ErrUnauthorized
	}
	authz := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(authz, "Bearer ") {
		return nil, ErrUnauthorized
	}
	token := strings.TrimSpace(strings.TrimPrefix(authz, "Bearer "))
	if token == "" {
		return nil, ErrUnauthorized
	}

	operatorID := strings.TrimSpace(r.Header.Get("X-Operator-ID"))

	// Accept operator token (requires non-empty X-Operator-ID for operator actions).
	if a.OperatorToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(a.OperatorToken)) == 1 {
		if operatorID == "" {
			return nil, fmt.Errorf("%w: X-Operator-ID header is required", ErrUnauthorized)
		}
		return &Principal{
			OperatorID: operatorID,
			Roles:      []string{"sre", "operator"},
		}, nil
	}

	// Accept internal service-to-service Bearer token.
	if a.InternalBearerToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(a.InternalBearerToken)) == 1 {
		if operatorID == "" {
			operatorID = "internal-service"
		}
		return &Principal{
			OperatorID: operatorID,
			Roles:      []string{"service"},
			IsService:  true,
		}, nil
	}

	return nil, ErrUnauthorized
}

// Authorize validates whether Principal p is allowed to perform action in env.
func (a *StaticBearerAuthProvider) Authorize(_ context.Context, p *Principal, action, env, _, _ string) error {
	if p == nil || strings.TrimSpace(p.OperatorID) == "" {
		return ErrUnauthorized
	}
	// Internal services cannot self-approve prod HITL actions.
	if env == "prod" && action == "hitl_approve" && p.IsService {
		return fmt.Errorf("%w: service principals cannot approve prod HITL actions", ErrForbidden)
	}
	return nil
}

// K8sVaultProvider implements VaultProvider over k8sdeployer.ClusterMutator.
type K8sVaultProvider struct {
	Mutator   k8sdeployer.ClusterMutator
	UpdatedBy func(ctx context.Context) string
}

var _ VaultProvider = (*K8sVaultProvider)(nil)

// WriteAppSecrets writes secrets directly to app-secrets-<repo> and returns SHA-256 fingerprints only.
func (v *K8sVaultProvider) WriteAppSecrets(ctx context.Context, env, _, repo string, kv map[string][]byte) ([]k8sdeployer.SecretFingerprint, error) {
	if v.Mutator == nil {
		return nil, errors.New("auth: vault mutator not configured")
	}
	actor := "operator"
	if v.UpdatedBy != nil {
		if a := strings.TrimSpace(v.UpdatedBy(ctx)); a != "" {
			actor = a
		}
	}
	return v.Mutator.UpsertAppSecrets(ctx, env, repo, kv, actor)
}

// ListSecretFingerprints returns key names and truncated SHA-256 fingerprints only (never plaintext).
func (v *K8sVaultProvider) ListSecretFingerprints(ctx context.Context, env, _, repo string) ([]k8sdeployer.SecretFingerprint, error) {
	if v.Mutator == nil {
		return nil, errors.New("auth: vault mutator not configured")
	}
	return v.Mutator.ListAppSecretFingerprints(ctx, env, repo)
}

package guardrails

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"github.com/google/go-containerregistry/pkg/name"
)

type mockOCIFetcher struct {
	sigs  map[string][]CosignSignatureArtifact
	trivy map[string]*TrivyAttestationReport
}

func (m *mockOCIFetcher) FetchSignatures(_ context.Context, ref name.Digest) ([]CosignSignatureArtifact, error) {
	return m.sigs[ref.String()], nil
}

func (m *mockOCIFetcher) FetchTrivyAttestation(_ context.Context, ref name.Digest) (*TrivyAttestationReport, error) {
	return m.trivy[ref.String()], nil
}

func TestAuthorizedActionNonForgeableAndHITLInvariants(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)

	// 1. Zero-value AuthorizedAction is NEVER valid.
	var forged AuthorizedAction
	if forged.ValidAt(now) {
		t.Fatal("zero-value AuthorizedAction must never be valid")
	}

	// 2. Autonomous prod rollback is structurally impossible.
	_, err := Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{
			Env:               "prod",
			Owner:             "admin",
			Repo:              "go-gateway-svc",
			K8sCrashLoopCount: 5,
			SLOBurnRate5m:     20.0,
		},
		Now: now,
	})
	if !errors.Is(err, ErrProdRequiresHITL) {
		t.Fatalf("expected ErrProdRequiresHITL for autonomous prod rollback, got %v", err)
	}

	// 3. Autonomous dev/stage rollback requires deterministic non-LLM signal.
	_, err = Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{Env: "stage", Owner: "admin", Repo: "go-gateway-svc"},
		Now:      now,
	})
	if !errors.Is(err, ErrUncorroboratedAction) {
		t.Fatalf("expected ErrUncorroboratedAction without hard signal, got %v", err)
	}

	// 4. Autonomous stage rollback blocked if commit touches DB migrations!
	_, err = Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{
			Env:               "stage",
			Owner:             "admin",
			Repo:              "go-gateway-svc",
			K8sCrashLoopCount: 3,
			TouchesMigrations: true,
		},
		Now: now,
	})
	if !errors.Is(err, ErrMigrationConfirmRequired) {
		t.Fatalf("expected ErrMigrationConfirmRequired on migration commit in stage, got %v", err)
	}

	// 5. Valid corroborated dev/stage rollback mints sealed token.
	act, err := Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{
			Env:           "stage",
			Owner:         "admin",
			Repo:          "go-gateway-svc",
			SLOBurnRate5m: 15.2,
		},
		Now: now,
	})
	if err != nil || !act.ValidAt(now) || act.CorroboratedBy() != "vm_slo_burn" {
		t.Fatalf("expected valid vm_slo_burn action, got act=%+v err=%v", act, err)
	}

	// 6. Prod HITL enforces Bearer + X-Operator-ID, 15m TTL, live resourceVersion, and migration confirm.
	_, err = Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{Env: "prod", Owner: "admin", Repo: "go-gateway-svc", LiveResourceVer: "rv-200"},
		HITL: &HITLApproval{
			ApprovalID:      "APR-1",
			OperatorID:      "jay",
			BearerVerified:  true,
			ApprovedAt:      now,
			ExpiresAt:       now.Add(15 * time.Minute),
			ResourceVersion: "rv-100", // stale!
		},
		Now: now,
	})
	if !errors.Is(err, ErrStaleResourceVersion) {
		t.Fatalf("expected ErrStaleResourceVersion, got %v", err)
	}

	_, err = Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{Env: "prod", Owner: "admin", Repo: "go-gateway-svc", LiveResourceVer: "rv-200"},
		HITL: &HITLApproval{
			ApprovalID:      "APR-2",
			OperatorID:      "jay",
			BearerVerified:  true,
			ApprovedAt:      now.Add(-20 * time.Minute),
			ExpiresAt:       now.Add(-5 * time.Minute), // expired!
			ResourceVersion: "rv-200",
		},
		Now: now,
	})
	if !errors.Is(err, ErrApprovalExpired) {
		t.Fatalf("expected ErrApprovalExpired, got %v", err)
	}

	prodAct, err := Authorize(ctx, AuthorizationRequest{
		Evidence: CorroborationEvidence{
			Env:               "prod",
			Owner:             "admin",
			Repo:              "go-gateway-svc",
			TouchesMigrations: true,
			LiveResourceVer:   "rv-200",
		},
		HITL: &HITLApproval{
			ApprovalID:       "APR-3",
			OperatorID:       "jay",
			BearerVerified:   true,
			ApprovedAt:       now,
			ExpiresAt:        now.Add(15 * time.Minute),
			ResourceVersion:  "rv-200",
			ConfirmMigration: true,
		},
		Now: now,
	})
	if err != nil || !prodAct.ValidAt(now) || prodAct.OperatorID() != "jay" || prodAct.CorroboratedBy() != "hitl_approved" {
		t.Fatalf("expected valid prod HITL action, got %+v err=%v", prodAct, err)
	}
}

func TestDBMigrationLockAndRollbackCooldownOscillation(t *testing.T) {
	if !TouchesMigrationPaths([]string{"cmd/main.go", "migrations/004_add_orders.sql"}, nil) {
		t.Fatal("expected migrations/*.sql to trigger DB migration lock")
	}
	if !TouchesMigrationPaths([]string{"db/migrate/20261207_init.rb"}, nil) {
		t.Fatal("expected db/migrate/* to trigger DB migration lock")
	}
	if TouchesMigrationPaths([]string{"internal/handler.go", "README.md"}, nil) {
		t.Fatal("ordinary code paths must not trigger DB migration lock")
	}

	now := time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC)
	guard := NewRollbackGuard(10*time.Minute, func() time.Time { return now })

	// First rollback succeeds.
	if err := guard.CheckAndRecord("stage", "admin", "go-gateway-svc", "v1"); err != nil {
		t.Fatalf("first rollback should succeed: %v", err)
	}
	// Second rollback 2m later hits 10m cooldown.
	now = now.Add(2 * time.Minute)
	if err := guard.CheckAndRecord("stage", "admin", "go-gateway-svc", "v2"); !errors.Is(err, ErrRollbackCooldownActive) {
		t.Fatalf("expected 10m cooldown error, got %v", err)
	}

	// After cooldown elapses, simulate v2 -> v1 -> v2 -> v1 oscillation breaker.
	now = now.Add(15 * time.Minute)
	guard2 := NewRollbackGuard(10*time.Minute, func() time.Time { return now })
	guard2.RecordDeploymentVersion("stage", "admin", "node-orders-svc", "v2")
	guard2.RecordDeploymentVersion("stage", "admin", "node-orders-svc", "v1")
	guard2.RecordDeploymentVersion("stage", "admin", "node-orders-svc", "v2")
	if err := guard2.CheckAndRecord("stage", "admin", "node-orders-svc", "v1"); !errors.Is(err, ErrRollbackCooldownActive) {
		t.Fatalf("expected oscillation circuit breaker error, got %v", err)
	}
}

func TestCosignVerificationIgnoreTlogDigestPinningAndTrivyGate(t *testing.T) {
	ctx := context.Background()
	kp, err := k8sdeployer.GenerateCosignKeyPair()
	if err != nil {
		t.Fatalf("GenerateCosignKeyPair: %v", err)
	}
	tlsBundle, err := k8sdeployer.GenerateTLSBundle("demo.test", time.Now().UTC())
	if err != nil {
		t.Fatalf("GenerateTLSBundle: %v", err)
	}

	digestStr := "sha256:" + strings.Repeat("a", 64)
	repoRef := "gitea.demo.test/admin/go-gateway-svc"
	pinnedRef := repoRef + "@" + digestStr

	payload, err := SimpleSigningPayload(repoRef, digestStr)
	if err != nil {
		t.Fatalf("SimpleSigningPayload: %v", err)
	}
	sigB64, err := SignPayloadECDSA(kp.PrivateKeyPEM, payload)
	if err != nil {
		t.Fatalf("SignPayloadECDSA: %v", err)
	}

	fetcher := &mockOCIFetcher{
		sigs: map[string][]CosignSignatureArtifact{
			pinnedRef: {{Payload: payload, SignatureBase64: sigB64}},
		},
		trivy: map[string]*TrivyAttestationReport{
			pinnedRef: {ImageDigest: digestStr, CriticalCount: 0, HighCount: 1},
		},
	}

	verifier, err := NewImageVerifier(ImageVerificationOptions{
		PublicKeyPEM:    kp.PublicKeyPEM,
		CACertPEM:       tlsBundle.RootCA.CertPEM,
		IgnoreTlog:      true,
		ArtifactFetcher: fetcher,
	})
	if err != nil {
		t.Fatalf("NewImageVerifier: %v", err)
	}
	if !verifier.IgnoreTlog() {
		t.Fatal("IgnoreTlog MUST be true for self-hosted Gitea registry")
	}

	// 1. Mutable :latest tag MUST be rejected in prod.
	if _, err := verifier.VerifyImage(ctx, "prod", repoRef+":latest"); !errors.Is(err, ErrMutableTagInProd) {
		t.Fatalf("expected ErrMutableTagInProd for :latest, got %v", err)
	}
	if _, err := verifier.VerifyImage(ctx, "prod", repoRef+":main"); !errors.Is(err, ErrMutableTagInProd) {
		t.Fatalf("expected ErrMutableTagInProd for :main, got %v", err)
	}

	// 2. Valid signed digest with Trivy CRITICAL == 0 passes!
	res, err := verifier.VerifyImage(ctx, "prod", pinnedRef)
	if err != nil || !res.SignatureVerified || res.TrivyCriticalCount != 0 || !res.IgnoreTlog {
		t.Fatalf("expected clean Cosign+Trivy pass, got res=%+v err=%v", res, err)
	}

	// 3. Tampered signature fails with ErrCosignVerificationFail.
	fetcher.sigs[pinnedRef] = []CosignSignatureArtifact{{Payload: payload, SignatureBase64: "bm90LWEtdmFsaWQtc2ln"}}
	if _, err := verifier.VerifyImage(ctx, "prod", pinnedRef); !errors.Is(err, ErrCosignVerificationFail) {
		t.Fatalf("expected ErrCosignVerificationFail for tampered sig, got %v", err)
	}

	// 4. Valid signature + Trivy CRITICAL > 0 fails with ErrTrivyCriticalBlock.
	fetcher.sigs[pinnedRef] = []CosignSignatureArtifact{{Payload: payload, SignatureBase64: sigB64}}
	fetcher.trivy[pinnedRef] = &TrivyAttestationReport{ImageDigest: digestStr, CriticalCount: 2}
	if _, err := verifier.VerifyImage(ctx, "prod", pinnedRef); !errors.Is(err, ErrTrivyCriticalBlock) {
		t.Fatalf("expected ErrTrivyCriticalBlock, got %v", err)
	}

	// 5. PolicyEngine evaluates risk_score >= 70 -> [5, 25, 50, 100] and enforces migration lock.
	fetcher.trivy[pinnedRef] = &TrivyAttestationReport{ImageDigest: digestStr, CriticalCount: 0}
	pe := NewInProcessPolicyEngine(verifier)
	verdict, err := pe.EvaluateRelease(ctx, ReleasePolicyRequest{
		Env:          "prod",
		Owner:        "admin",
		Repo:         "go-gateway-svc",
		ImageRef:     pinnedRef,
		ChangedFiles: []string{"migrations/002_index.sql"},
		RiskScore:    75,
	})
	if err != nil {
		t.Fatalf("EvaluateRelease: %v", err)
	}
	if verdict.Allowed || verdict.BlockingCode != "MIGRATION_CONFIRM_REQUIRED" || len(verdict.CanarySteps) != 4 || verdict.CanarySteps[0] != 5 {
		t.Fatalf("unexpected PolicyVerdict: %+v", verdict)
	}
}

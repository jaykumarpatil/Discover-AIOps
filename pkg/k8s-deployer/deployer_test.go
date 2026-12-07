package k8sdeployer

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	gwfake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"
)

func newTestClient(opts ...ClientOption) (*Client, *fake.Clientset, *gwfake.Clientset) {
	kube := fake.NewClientset()
	gw := gwfake.NewSimpleClientset()
	return NewClient(kube, gw, opts...), kube, gw
}

func TestReadOnlyClientCannotTypeAssertToMutator(t *testing.T) {
	kube := fake.NewClientset()
	gw := gwfake.NewSimpleClientset()

	ro := NewReadOnlyClient(kube, gw)
	if _, ok := ro.(ClusterMutator); ok {
		t.Fatal("NewReadOnlyClient MUST NOT be type-assertable to ClusterMutator")
	}

	c := NewClient(kube, gw)
	reg := NewSingleClusterRegistry("local-kind", "https://127.0.0.1:6443", c)

	reader, err := reg.ReaderForEnv(context.Background(), NamespaceProd)
	if err != nil {
		t.Fatalf("ReaderForEnv failed: %v", err)
	}
	if _, ok := reader.(ClusterMutator); ok {
		t.Fatal("ClusterRegistry.ReaderForEnv MUST NOT be type-assertable to ClusterMutator")
	}

	mut, err := reg.MutatorForEnv(context.Background(), NamespaceProd)
	if err != nil {
		t.Fatalf("MutatorForEnv failed: %v", err)
	}
	if mut == nil {
		t.Fatal("expected non-nil ClusterMutator")
	}

	meta, err := reg.ClusterMetadata(NamespaceStage)
	if err != nil {
		t.Fatalf("ClusterMetadata failed: %v", err)
	}
	if meta.Namespace != NamespaceStage || meta.MultiCluster {
		t.Fatalf("unexpected ClusterMetadata: %+v", meta)
	}

	if _, err := reg.ReaderForEnv(context.Background(), "unknown-env"); !errors.Is(err, ErrUnknownEnvironment) {
		t.Fatalf("expected ErrUnknownEnvironment, got %v", err)
	}
}

func TestApplyWorkloadFencingTokenAndProdTelepresenceDisabled(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient(WithBaseDomain("demo.test"))

	// Apply v1 in prod even if caller tries to sneak telepresence enabled annotation.
	specV1 := DesiredWorkloadSpec{
		Namespace: NamespaceProd,
		Owner:     "admin",
		Repo:      "go-gateway-svc",
		Image:     "gitea.demo.test/admin/go-gateway-svc@sha256:1111111111111111",
		Replicas:  2,
		Port:      8080,
		AdminPort: 6060,
		PodAnnotations: map[string]string{
			AnnotationTelepresenceInject: "enabled", // MUST be overwritten to "disabled" in prod!
		},
		Env: map[string]string{
			"APP_ENV": "dev", // MUST be forced to "prod" in prod!
		},
		ExposeRoute: true,
	}

	st1, err := c.ApplyWorkload(ctx, specV1, 10)
	if err != nil {
		t.Fatalf("ApplyWorkload v1 failed: %v", err)
	}
	if !st1.TelepresenceDisabled {
		t.Fatal("expected prod Deployment to have TelepresenceDisabled=true")
	}
	if st1.FencingToken != 10 || st1.Revision != 1 {
		t.Fatalf("unexpected v1 state: fencing=%d rev=%d", st1.FencingToken, st1.Revision)
	}

	dep, err := kube.AppsV1().Deployments(NamespaceProd).Get(ctx, "go-gateway-svc", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get prod deployment: %v", err)
	}
	if dep.Spec.Template.Annotations[AnnotationTelepresenceInject] != TelepresenceInjectDisabled {
		t.Fatalf("prod pod template annotation mismatch: got %q", dep.Spec.Template.Annotations[AnnotationTelepresenceInject])
	}
	// Verify APP_ENV forced to prod and no pending secrets mounted.
	foundAppEnvProd := false
	for _, ev := range dep.Spec.Template.Spec.Containers[0].Env {
		if ev.Name == "APP_ENV" && ev.Value == NamespaceProd {
			foundAppEnvProd = true
		}
	}
	if !foundAppEnvProd {
		t.Fatal("expected APP_ENV=prod on prod Deployment container")
	}
	for _, ef := range dep.Spec.Template.Spec.Containers[0].EnvFrom {
		if ef.SecretRef != nil && strings.Contains(ef.SecretRef.Name, "pending") {
			t.Fatalf("prod Deployment must NEVER mount pending secret: %s", ef.SecretRef.Name)
		}
	}

	// Stale fencing token (9 < 10) MUST be rejected with ErrStaleFencingToken.
	specV2 := specV1
	specV2.Image = "gitea.demo.test/admin/go-gateway-svc@sha256:2222222222222222"
	if _, err := c.ApplyWorkload(ctx, specV2, 9); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("expected ErrStaleFencingToken for token 9 < 10, got %v", err)
	}

	// Higher fencing token (11 >= 10) succeeds and advances to revision 2.
	st2, err := c.ApplyWorkload(ctx, specV2, 11)
	if err != nil {
		t.Fatalf("ApplyWorkload v2 failed: %v", err)
	}
	if st2.Revision != 2 || st2.Image != specV2.Image || st2.FencingToken != 11 {
		t.Fatalf("unexpected v2 state: %+v", st2)
	}

	// ScaleDeployment rejects stale token and accepts >= 11.
	if err := c.ScaleDeployment(ctx, NamespaceProd, "go-gateway-svc", 4, 10); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("expected ErrStaleFencingToken on scale, got %v", err)
	}
	if err := c.ScaleDeployment(ctx, NamespaceProd, "go-gateway-svc", 4, 12); err != nil {
		t.Fatalf("ScaleDeployment failed: %v", err)
	}
	stScaled, _ := c.GetDeploymentState(ctx, NamespaceProd, "go-gateway-svc")
	if stScaled.Replicas != 4 {
		t.Fatalf("expected 4 replicas after scale, got %d", stScaled.Replicas)
	}

	// RollbackDeployment rejects stale token and rolls back cleanly to revision 1 image.
	if err := c.RollbackDeployment(ctx, NamespaceProd, "go-gateway-svc", 1, 11); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("expected ErrStaleFencingToken on rollback, got %v", err)
	}
	if err := c.RollbackDeployment(ctx, NamespaceProd, "go-gateway-svc", 1, 13); err != nil {
		t.Fatalf("RollbackDeployment failed: %v", err)
	}
	stRolled, _ := c.GetDeploymentState(ctx, NamespaceProd, "go-gateway-svc")
	if stRolled.Image != specV1.Image || !stRolled.TelepresenceDisabled {
		t.Fatalf("expected rollback to restore v1 image with prod telepresence disabled: %+v", stRolled)
	}

	// DeleteRepoWorkloads cleans up deployment, services, and route.
	if err := c.DeleteRepoWorkloads(ctx, NamespaceProd, "go-gateway-svc"); err != nil {
		t.Fatalf("DeleteRepoWorkloads failed: %v", err)
	}
	if _, err := c.GetDeploymentState(ctx, NamespaceProd, "go-gateway-svc"); !errors.Is(err, ErrDeploymentNotFound) {
		t.Fatalf("expected ErrDeploymentNotFound after delete, got %v", err)
	}
}

func TestCanaryWeightsAndAbortWithFencingToken(t *testing.T) {
	ctx := context.Background()
	c, _, _ := newTestClient(WithBaseDomain("acme.test"))

	// Create canary deployment so AbortCanary can scale it to 0.
	_, err := c.ApplyWorkload(ctx, DesiredWorkloadSpec{
		Namespace: NamespaceStage,
		Owner:     "admin",
		Repo:      "node-orders-svc",
		Track:     "canary",
		Image:     "gitea.acme.test/admin/node-orders-svc@sha256:aaaa",
		Replicas:  2,
		Port:      3001,
	}, 1)
	if err != nil {
		t.Fatalf("apply canary deployment: %v", err)
	}

	// Reject invalid weights.
	if err := c.SetCanaryWeights(ctx, NamespaceStage, "node-orders-svc", 80, 10, 5); !errors.Is(err, ErrInvalidWeights) {
		t.Fatalf("expected ErrInvalidWeights, got %v", err)
	}

	// Initial 90/10 split with fencing token 5.
	if err := c.SetCanaryWeights(ctx, NamespaceStage, "node-orders-svc", 90, 10, 5); err != nil {
		t.Fatalf("SetCanaryWeights 90/10 failed: %v", err)
	}

	rt, err := c.GetHTTPRoute(ctx, NamespaceStage, RouteName("node-orders-svc"))
	if err != nil {
		t.Fatalf("GetHTTPRoute failed: %v", err)
	}
	if rt.PathPrefix != "/node-orders-svc" || rt.RewritePrefix != "/" {
		t.Fatalf("unexpected path/rewrite: %+v", rt)
	}
	if len(rt.Hostnames) != 1 || rt.Hostnames[0] != "stage.acme.test" {
		t.Fatalf("unexpected hostnames: %v", rt.Hostnames)
	}
	if len(rt.Backends) != 2 || rt.Backends[0].Weight != 90 || rt.Backends[1].Weight != 10 {
		t.Fatalf("unexpected canary backends: %+v", rt.Backends)
	}

	// Stale fencing token (4 < 5) MUST be rejected!
	if err := c.SetCanaryWeights(ctx, NamespaceStage, "node-orders-svc", 50, 50, 4); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("expected ErrStaleFencingToken for canary update 4 < 5, got %v", err)
	}

	// AbortCanary shifts 100/0 and scales canary deployment to 0.
	if err := c.AbortCanary(ctx, NamespaceStage, "node-orders-svc", 6); err != nil {
		t.Fatalf("AbortCanary failed: %v", err)
	}
	rtAfter, _ := c.GetHTTPRoute(ctx, NamespaceStage, RouteName("node-orders-svc"))
	if len(rtAfter.Backends) != 1 || rtAfter.Backends[0].ServiceName != "node-orders-svc-stable" || rtAfter.Backends[0].Weight != 100 {
		t.Fatalf("expected 100%% stable backend after abort: %+v", rtAfter.Backends)
	}
	canaryState, _ := c.GetDeploymentState(ctx, NamespaceStage, "node-orders-svc-canary")
	if canaryState.Replicas != 0 {
		t.Fatalf("expected canary deployment scaled to 0 after abort, got %d", canaryState.Replicas)
	}
}

func TestWriteOnlyAppSecretsAndStatelessHAProdStagingAndGC(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	c, kube, _ := newTestClient(WithClock(clock))

	secretPlain := "super-secret-stripe-live-key-999999"

	// 1. Upsert in stage: returns fingerprints ONLY, NEVER plaintext!
	fps, err := c.UpsertAppSecrets(ctx, NamespaceStage, "node-orders-svc", map[string][]byte{
		"STRIPE_WEBHOOK_SECRET": []byte(secretPlain),
		"DB_URL":                []byte("postgres://user:pass@postgres:5432/orders"),
	}, "jay")
	if err != nil {
		t.Fatalf("UpsertAppSecrets failed: %v", err)
	}
	if len(fps) != 2 {
		t.Fatalf("expected 2 fingerprints, got %d", len(fps))
	}
	rawJSON, _ := json.Marshal(fps)
	if strings.Contains(string(rawJSON), secretPlain) || strings.Contains(string(rawJSON), "postgres://") {
		t.Fatalf("SECURITY VIOLATION: secret plaintext leaked in fingerprint output: %s", string(rawJSON))
	}
	for _, fp := range fps {
		if !strings.HasPrefix(fp.SHA256Prefix, "sha256:") || len(fp.SHA256Prefix) != len("sha256:")+8 {
			t.Fatalf("invalid sha256_prefix format: %+v", fp)
		}
		if fp.UpdatedBy != "jay" {
			t.Fatalf("expected updated_by=jay, got %q", fp.UpdatedBy)
		}
	}

	// ListAppSecretFingerprints returns same metadata without plaintext.
	listed, err := c.ListAppSecretFingerprints(ctx, NamespaceStage, "node-orders-svc")
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListAppSecretFingerprints failed: len=%d err=%v", len(listed), err)
	}

	// DeleteAppSecret deletes single key.
	if err := c.DeleteAppSecret(ctx, NamespaceStage, "node-orders-svc", "DB_URL"); err != nil {
		t.Fatalf("DeleteAppSecret failed: %v", err)
	}
	listed2, _ := c.ListAppSecretFingerprints(ctx, NamespaceStage, "node-orders-svc")
	if len(listed2) != 1 || listed2[0].Key != "STRIPE_WEBHOOK_SECRET" {
		t.Fatalf("expected 1 key remaining, got %+v", listed2)
	}

	// 2. Stateless-HA prod HITL secret staging -> commit -> staging secret immediately deleted.
	prodSecretVal := "prod-only-signing-secret-xyz"
	stagedFPs, err := c.StagePendingProdSecret(ctx, "node-orders-svc", "appr-42", map[string][]byte{
		"PAYMENT_KEY": []byte(prodSecretVal),
	}, "alice", now.Add(15*time.Minute))
	if err != nil {
		t.Fatalf("StagePendingProdSecret failed: %v", err)
	}
	stagedJSON, _ := json.Marshal(stagedFPs)
	if strings.Contains(string(stagedJSON), prodSecretVal) {
		t.Fatalf("SECURITY VIOLATION: staged prod secret plaintext leaked: %s", string(stagedJSON))
	}

	// Verify staging secret exists in prod with unmounted label and prod/app-secrets-<repo> not yet populated.
	pendingName := PendingProdSecretName("node-orders-svc", "appr-42")
	pendingSec, err := kube.CoreV1().Secrets(NamespaceProd).Get(ctx, pendingName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected staged secret %s in prod: %v", pendingName, err)
	}
	if pendingSec.Labels[LabelUnmountedSecret] != "true" || pendingSec.Annotations[AnnotationExpiresAt] == "" {
		t.Fatalf("staging secret missing unmounted label or expiry annotation: %+v", pendingSec.ObjectMeta)
	}
	beforeCommit, _ := c.ListAppSecretFingerprints(ctx, NamespaceProd, "node-orders-svc")
	if len(beforeCommit) != 0 {
		t.Fatalf("expected live prod secret to remain empty before HITL commit, got %+v", beforeCommit)
	}

	// CommitPendingProdSecret merges into prod/app-secrets-<repo> AND deletes pending secret immediately.
	committedFPs, err := c.CommitPendingProdSecret(ctx, "node-orders-svc", "appr-42", "bob-sre")
	if err != nil {
		t.Fatalf("CommitPendingProdSecret failed: %v", err)
	}
	if len(committedFPs) != 1 || committedFPs[0].Key != "PAYMENT_KEY" || committedFPs[0].UpdatedBy != "bob-sre" {
		t.Fatalf("unexpected committed fingerprints: %+v", committedFPs)
	}
	if _, err := kube.CoreV1().Secrets(NamespaceProd).Get(ctx, pendingName, metav1.GetOptions{}); err == nil {
		t.Fatalf("pending staging secret %s MUST be deleted immediately after commit", pendingName)
	}

	// 3. Expired pending prod secret commit rejection & GCExpiredPendingProdSecrets.
	_, err = c.StagePendingProdSecret(ctx, "node-orders-svc", "appr-exp", map[string][]byte{
		"OLD_KEY": []byte("expired-val"),
	}, "alice", now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("stage expired secret: %v", err)
	}
	_, err = c.StagePendingProdSecret(ctx, "node-orders-svc", "appr-fresh", map[string][]byte{
		"FRESH_KEY": []byte("fresh-val"),
	}, "alice", now.Add(30*time.Minute))
	if err != nil {
		t.Fatalf("stage fresh secret: %v", err)
	}

	// Advance clock by 10m -> appr-exp is expired, appr-fresh is still valid.
	now = now.Add(10 * time.Minute)
	deleted, err := c.GCExpiredPendingProdSecrets(ctx, now)
	if err != nil {
		t.Fatalf("GCExpiredPendingProdSecrets failed: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 expired secret GC'd, got %d", deleted)
	}
	if _, err := kube.CoreV1().Secrets(NamespaceProd).Get(ctx, PendingProdSecretName("node-orders-svc", "appr-fresh"), metav1.GetOptions{}); err != nil {
		t.Fatalf("fresh pending secret should NOT be deleted by GC: %v", err)
	}

	// Direct commit of expired pending secret must fail with ErrPendingSecretExpired and delete it.
	_, _ = c.StagePendingProdSecret(ctx, "node-orders-svc", "appr-late", map[string][]byte{"K": []byte("V")}, "alice", now.Add(-1*time.Minute))
	if _, err := c.CommitPendingProdSecret(ctx, "node-orders-svc", "appr-late", "bob"); !errors.Is(err, ErrPendingSecretExpired) {
		t.Fatalf("expected ErrPendingSecretExpired, got %v", err)
	}

	// AppConfig Upsert & Get.
	if err := c.UpsertAppConfig(ctx, NamespaceStage, "node-orders-svc", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("UpsertAppConfig failed: %v", err)
	}
	cfg, err := c.GetAppConfig(ctx, NamespaceStage, "node-orders-svc")
	if err != nil || cfg["LOG_LEVEL"] != "debug" {
		t.Fatalf("GetAppConfig mismatch: %+v err=%v", cfg, err)
	}
}

func TestClusterReaderPodsEventsAndPreviousCrashLogsWithDLP(t *testing.T) {
	ctx := context.Background()
	var capturedOpts PodLogOptions
	scrubber := telemetry.NewScrubber()

	c, kube, _ := newTestClient(
		WithScrubber(scrubber),
		WithLogStreamFunc(func(_ context.Context, opts PodLogOptions) (io.ReadCloser, error) {
			capturedOpts = opts
			raw := "ERROR crash: user=alice@example.com Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.secretpayload.sig\n"
			return io.NopCloser(strings.NewReader(raw)), nil
		}),
	)

	_, _ = kube.CoreV1().Pods(NamespaceDev).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "node-orders-svc-abc",
			Namespace: NamespaceDev,
			Labels:    map[string]string{LabelRepo: "node-orders-svc"},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "node-orders-svc", Image: "img:1"}},
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			ContainerStatuses: []corev1.ContainerStatus{
				{
					Name:         "node-orders-svc",
					Ready:        false,
					RestartCount: 3,
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
					},
				},
			},
		},
	}, metav1.CreateOptions{})

	_, _ = kube.CoreV1().Events(NamespaceDev).Create(ctx, &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "ev-1", Namespace: NamespaceDev},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "node-orders-svc-abc"},
		Type:           "Warning",
		Reason:         "BackOff",
		Message:        "Back-off restarting failed container",
		Count:          3,
	}, metav1.CreateOptions{})

	pods, err := c.ListPods(ctx, NamespaceDev, LabelRepo+"=node-orders-svc")
	if err != nil || len(pods) != 1 || !pods[0].CrashLooping || pods[0].Restarts != 3 {
		t.Fatalf("unexpected ListPods output: %+v err=%v", pods, err)
	}

	evs, err := c.ListEvents(ctx, NamespaceDev, "node-orders-svc-abc")
	if err != nil || len(evs) != 1 || evs[0].Reason != "BackOff" {
		t.Fatalf("unexpected ListEvents output: %+v err=%v", evs, err)
	}

	rc, err := c.StreamPodLogs(ctx, PodLogOptions{
		Namespace: NamespaceDev,
		PodName:   "node-orders-svc-abc",
		Previous:  true,
		ScrubDLP:  true,
	})
	if err != nil {
		t.Fatalf("StreamPodLogs failed: %v", err)
	}
	defer rc.Close()

	if !capturedOpts.Previous {
		t.Fatal("expected Previous=true to be propagated for crash-log inspection")
	}
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read scrubbed log stream: %v", err)
	}
	out := string(body)
	if strings.Contains(out, "secretpayload") || strings.Contains(out, "alice@example.com") {
		t.Fatalf("Boundary #1 DLP failed to scrub log stream: %q", out)
	}
	if !strings.Contains(out, telemetry.TokenRedactedSecret) || !strings.Contains(out, telemetry.TokenRedactedEmail) {
		t.Fatalf("expected canonical DLP tokens in scrubbed log stream: %q", out)
	}
}

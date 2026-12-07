package k8sdeployer

import (
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
	"github.com/discover-aiops/aiops/pkg/telemetry"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

func TestTLSCAAndMultiSANLeafAndRotationAndCoreDNSAndHostsTOML(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	c, kube, _ := newTestClient(WithClock(func() time.Time { return now }))
	domain := "acme.internal"

	bundle, err := GenerateTLSBundle(domain, now)
	if err != nil {
		t.Fatalf("GenerateTLSBundle failed: %v", err)
	}

	// Verify 10y Root CA & 365d Leaf validity and chain verification for every required host.
	caDays, err := CertExpiryDays(bundle.RootCA.CertPEM, now)
	if err != nil || caDays < 3650 {
		t.Fatalf("expected >= 10y Root CA validity, got %.1f days (err=%v)", caDays, err)
	}
	leafDays, err := CertExpiryDays(bundle.Leaf.CertPEM, now)
	if err != nil || leafDays < 364 || leafDays > 366 {
		t.Fatalf("expected ~365d leaf validity, got %.1f days (err=%v)", leafDays, err)
	}

	for _, host := range []string{
		"gitea." + domain,
		"ui." + domain,
		"code." + domain,
		"grafana." + domain,
		"dev." + domain,
		"stage." + domain,
		"prod." + domain,
		"sub.prod." + domain,
	} {
		if err := VerifyCertChain(bundle.RootCA.CertPEM, bundle.Leaf.CertPEM, host, now); err != nil {
			t.Fatalf("cert chain verification failed for %s: %v", host, err)
		}
	}

	// ApplyTLSBundle mirrors aiops-root-ca-pub across all 6 namespaces and stores wildcard TLS in traefik.
	if err := c.ApplyTLSBundle(ctx, bundle); err != nil {
		t.Fatalf("ApplyTLSBundle failed: %v", err)
	}
	for _, ns := range RootCAPubMirrorNamespaces() {
		cm, err := kube.CoreV1().ConfigMaps(ns).Get(ctx, ConfigMapRootCAPub, metav1.GetOptions{})
		if err != nil || cm.Data["ca.crt"] == "" {
			t.Fatalf("missing mirrored aiops-root-ca-pub in %s: %v", ns, err)
		}
	}

	// RotateLeafCert re-issues leaf under same Root CA.
	rotatedLeaf, err := c.RotateLeafCert(ctx, domain)
	if err != nil {
		t.Fatalf("RotateLeafCert failed: %v", err)
	}
	if rotatedLeaf.SHA256 == bundle.Leaf.SHA256 {
		t.Fatal("expected RotateLeafCert to produce a new leaf certificate")
	}
	if err := VerifyCertChain(bundle.RootCA.CertPEM, rotatedLeaf.CertPEM, "gitea."+domain, now); err != nil {
		t.Fatalf("rotated leaf failed verification against original root CA: %v", err)
	}

	// RotateRootCA replaces CA & leaf.
	newBundle, err := c.RotateRootCA(ctx, domain)
	if err != nil {
		t.Fatalf("RotateRootCA failed: %v", err)
	}
	if newBundle.RootCA.SHA256 == bundle.RootCA.SHA256 {
		t.Fatal("expected RotateRootCA to generate a new Root CA")
	}

	// CoreDNS Corefile idempotent rewrite + domain change.
	origCorefile := `.:53 {
    errors
    health
    kubernetes cluster.local in-addr.arpa ip6.arpa
    prometheus :9153
    reload
}
`
	_, _ = kube.CoreV1().ConfigMaps(CoreDNSNamespace).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: CoreDNSConfigMap, Namespace: CoreDNSNamespace},
		Data:       map[string]string{"Corefile": origCorefile},
	}, metav1.CreateOptions{})

	if err := c.PatchCoreDNS(ctx, "demo.test"); err != nil {
		t.Fatalf("PatchCoreDNS first call failed: %v", err)
	}
	cm1, _ := kube.CoreV1().ConfigMaps(CoreDNSNamespace).Get(ctx, CoreDNSConfigMap, metav1.GetOptions{})
	if !strings.Contains(cm1.Data["Corefile"], CoreDNSBeginMarker) || !strings.Contains(cm1.Data["Corefile"], `demo\.test traefik.traefik.svc.cluster.local`) {
		t.Fatalf("Corefile missing expected rewrite block:\n%s", cm1.Data["Corefile"])
	}
	// Idempotent second call with same domain must produce identical output.
	if err := c.PatchCoreDNS(ctx, "demo.test"); err != nil {
		t.Fatalf("PatchCoreDNS second call failed: %v", err)
	}
	cm2, _ := kube.CoreV1().ConfigMaps(CoreDNSNamespace).Get(ctx, CoreDNSConfigMap, metav1.GetOptions{})
	if cm1.Data["Corefile"] != cm2.Data["Corefile"] {
		t.Fatal("PatchCoreDNS is not idempotent")
	}
	// Updating domain replaces existing block cleanly with zero duplicate markers.
	if err := c.PatchCoreDNS(ctx, domain); err != nil {
		t.Fatalf("PatchCoreDNS domain switch failed: %v", err)
	}
	cm3, _ := kube.CoreV1().ConfigMaps(CoreDNSNamespace).Get(ctx, CoreDNSConfigMap, metav1.GetOptions{})
	if strings.Count(cm3.Data["Corefile"], CoreDNSBeginMarker) != 1 || !strings.Contains(cm3.Data["Corefile"], `acme\.internal`) {
		t.Fatalf("Corefile domain switch produced invalid block:\n%s", cm3.Data["Corefile"])
	}

	// Kind containerd hosts.toml (B-07).
	toml := GenerateContainerdHostsTOML(domain, "https://172.18.0.2:443")
	if !strings.Contains(toml, `server = "https://gitea.acme.internal"`) ||
		!strings.Contains(toml, `ca = "/etc/containerd/certs.d/gitea.acme.internal/ca.crt"`) ||
		!strings.Contains(toml, `[host."https://172.18.0.2:443"]`) {
		t.Fatalf("unexpected hosts.toml:\n%s", toml)
	}

	// Registry Pull Preflight Probe (B-07): test ImagePullBackOff detection & remediation.
	preflightCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	go func() {
		time.Sleep(30 * time.Millisecond)
		pod, err := kube.CoreV1().Pods(NamespaceAIOps).Get(context.Background(), "aiops-registry-preflight", metav1.GetOptions{})
		if err == nil {
			pod.Status.ContainerStatuses = []corev1.ContainerStatus{
				{
					Name: "preflight",
					State: corev1.ContainerState{
						Waiting: &corev1.ContainerStateWaiting{
							Reason:  "ImagePullBackOff",
							Message: "x509: certificate signed by unknown authority",
						},
					},
				},
			}
			_, _ = kube.CoreV1().Pods(NamespaceAIOps).Update(context.Background(), pod, metav1.UpdateOptions{})
		}
	}()
	pfRes, err := c.RunRegistryPullPreflight(preflightCtx, NamespaceAIOps, domain, "", 20*time.Millisecond)
	if err != nil {
		t.Fatalf("RunRegistryPullPreflight returned unexpected err: %v", err)
	}
	if pfRes.Success || !strings.Contains(pfRes.FailureCause, "ImagePullBackOff") || !strings.Contains(pfRes.Remediation, "make trust-registry") {
		t.Fatalf("unexpected preflight failure result: %+v", pfRes)
	}
}

func TestRBACFivePlusTwoLeastPrivilegeInvariants(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient()

	bundle, err := c.ApplyPlatformRBAC(ctx)
	if err != nil {
		t.Fatalf("ApplyPlatformRBAC failed: %v", err)
	}

	// Must create all 7 (5+2) ServiceAccounts and ZERO ClusterRoles/ClusterRoleBindings.
	if len(bundle.ServiceAccounts) != 7 {
		t.Fatalf("expected 7 (5+2) ServiceAccounts, got %d", len(bundle.ServiceAccounts))
	}
	crs, _ := kube.RbacV1().ClusterRoles().List(ctx, metav1.ListOptions{})
	crbs, _ := kube.RbacV1().ClusterRoleBindings().List(ctx, metav1.ListOptions{})
	if len(crs.Items) != 0 || len(crbs.Items) != 0 {
		t.Fatalf("SECURITY VIOLATION: ZERO ClusterRoles/ClusterRoleBindings allowed, found %d/%d", len(crs.Items), len(crbs.Items))
	}

	// Zero-RBAC ServiceAccounts MUST have automountServiceAccountToken=false and ZERO bindings!
	zeroRBACSAs := map[string]bool{
		SAA2ASync:     true,
		SAUIDashboard: true,
		SACode:        true,
	}
	for _, sa := range bundle.ServiceAccounts {
		if zeroRBACSAs[sa.Name] {
			if sa.AutomountServiceAccountToken == nil || *sa.AutomountServiceAccountToken != false {
				t.Fatalf("SECURITY VIOLATION: %s MUST have automountServiceAccountToken=false", sa.Name)
			}
		}
	}

	writeVerbs := map[string]bool{"create": true, "update": true, "patch": true, "delete": true, "deletecollection": true, "*": true}
	roleByNSName := map[string]int{}
	for idx, r := range bundle.Roles {
		roleByNSName[r.Namespace+"/"+r.Name] = idx
	}

	orchSawCronJobsInAIOps := false
	for _, rb := range bundle.RoleBindings {
		for _, subj := range rb.Subjects {
			if zeroRBACSAs[subj.Name] {
				t.Fatalf("SECURITY VIOLATION: zero-RBAC SA %s bound to role %s/%s", subj.Name, rb.Namespace, rb.RoleRef.Name)
			}
			roleIdx, ok := roleByNSName[rb.Namespace+"/"+rb.RoleRef.Name]
			if !ok {
				t.Fatalf("RoleBinding references unknown Role %s/%s", rb.Namespace, rb.RoleRef.Name)
			}
			role := bundle.Roles[roleIdx]

			switch subj.Name {
			case SAOrchestrator:
				if rb.Namespace == NamespaceGitea || rb.Namespace == CoreDNSNamespace {
					t.Fatalf("SECURITY VIOLATION: aiops-orchestrator-sa MUST NOT have RBAC in %s", rb.Namespace)
				}
				if rb.Namespace == NamespaceAIOps {
					for _, rule := range role.Rules {
						for _, res := range rule.Resources {
							if res == "cronjobs" {
								orchSawCronJobsInAIOps = true
							}
						}
					}
				}
			case SAIncidentEngine:
				for _, rule := range role.Rules {
					for _, v := range rule.Verbs {
						if writeVerbs[v] {
							t.Fatalf("SECURITY VIOLATION: aiops-incident-engine-sa has write verb %q in %s", v, rb.Namespace)
						}
					}
					for _, res := range rule.Resources {
						if res == "secrets" || res == "*" {
							t.Fatalf("SECURITY VIOLATION: aiops-incident-engine-sa MUST NOT access %q in %s", res, rb.Namespace)
						}
					}
				}
			case SAActRunner:
				if rb.Namespace != NamespaceGitea {
					t.Fatalf("SECURITY VIOLATION: act-runner-builder-sa MUST only have RBAC in gitea ns, found %s", rb.Namespace)
				}
				for _, rule := range role.Rules {
					for _, res := range rule.Resources {
						if res == "secrets" {
							if len(rule.ResourceNames) != 1 || rule.ResourceNames[0] != SecretCosignPrivKey {
								t.Fatalf("act-runner-builder-sa secrets rule must be scoped to cosign-priv-key only: %+v", rule.ResourceNames)
							}
						}
					}
				}
			case SATelepresence:
				if rb.Namespace == NamespaceProd {
					t.Fatalf("SECURITY VIOLATION: telepresence-traffic-manager-sa MUST HAVE ZERO RBAC in prod!")
				}
			}
		}
	}
	if !orchSawCronJobsInAIOps {
		t.Fatal("expected aiops-orchestrator-sa to have batch/v1 cronjobs permission in aiops namespace")
	}
}

func TestNetworkPolicyProdDefaultDenyAndContractSynthesis(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient()

	edges := []ContractDependencyEdge{
		{FromService: "go-gateway-svc", ToService: "node-orders-svc", ToPort: 3001, ToAdminPort: 3002},
		{FromService: "go-gateway-svc", ToService: "java-inventory-svc", ToPort: 8081, ToAdminPort: 8082},
		{FromService: "node-orders-svc", ToService: "java-inventory-svc", ToPort: 8081, ToAdminPort: 8082},
		{FromService: "node-orders-svc", ToService: "python-ml-risk-svc", ToPort: 8000, ToAdminPort: 8001},
	}

	if err := c.SyncContractNetworkPolicy(ctx, NamespaceProd, edges); err != nil {
		t.Fatalf("SyncContractNetworkPolicy failed: %v", err)
	}

	// Default-deny policy must exist in prod with empty ingress list.
	deny, err := kube.NetworkingV1().NetworkPolicies(NamespaceProd).Get(ctx, ProdDefaultDenyPolicyName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("missing prod default-deny NetworkPolicy: %v", err)
	}
	if len(deny.Spec.Ingress) != 0 {
		t.Fatalf("prod default-deny policy must have 0 ingress rules, got %d", len(deny.Spec.Ingress))
	}

	// Verify java-inventory-svc allows Traefik, Observability, incident-engine on 8082, and go-gateway-svc + node-orders-svc (intra-prod only).
	javaNP, err := kube.NetworkingV1().NetworkPolicies(NamespaceProd).Get(ctx, "contract-allow-java-inventory-svc", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("missing contract-allow-java-inventory-svc NetworkPolicy: %v", err)
	}
	var sawTraefik, sawObs, sawIncidentEngine, sawGoCaller, sawNodeCaller bool
	for _, rule := range javaNP.Spec.Ingress {
		for _, peer := range rule.From {
			if peer.NamespaceSelector != nil {
				ns := peer.NamespaceSelector.MatchLabels[LabelNamespaceMetadata]
				if ns == NamespaceDev || ns == NamespaceStage {
					t.Fatalf("SECURITY VIOLATION: cross-ns ingress from %s into prod MUST NEVER be allowed", ns)
				}
				switch ns {
				case NamespaceTraefik:
					sawTraefik = true
				case NamespaceObservability:
					sawObs = true
				case NamespaceAIOps:
					if peer.PodSelector != nil && peer.PodSelector.MatchLabels[LabelAppName] == "incident-engine" {
						sawIncidentEngine = true
					}
				}
			} else if peer.PodSelector != nil {
				switch peer.PodSelector.MatchLabels[LabelAppName] {
				case "go-gateway-svc":
					sawGoCaller = true
				case "node-orders-svc":
					sawNodeCaller = true
				}
			}
		}
	}
	if !sawTraefik || !sawObs || !sawIncidentEngine || !sawGoCaller || !sawNodeCaller {
		t.Fatalf("incomplete NetworkPolicy rules for java-inventory-svc: traefik=%v obs=%v inc=%v go=%v node=%v",
			sawTraefik, sawObs, sawIncidentEngine, sawGoCaller, sawNodeCaller)
	}
}

func TestGatewayAPIPlatformAndInfiniteRepoHTTPRoute(t *testing.T) {
	ctx := context.Background()
	c, _, gwClient := newTestClient(WithBaseDomain("demo.test"))

	gw := BuildPlatformGateway("demo.test")
	if err := c.ApplyGatewayClass(ctx, BuildTraefikGatewayClass()); err != nil {
		t.Fatalf("ApplyGatewayClass failed: %v", err)
	}
	if err := c.ApplyGateway(ctx, gw); err != nil {
		t.Fatalf("ApplyGateway failed: %v", err)
	}

	savedGW, err := gwClient.GatewayV1().Gateways(NamespaceTraefik).Get(ctx, PlatformGatewayName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get saved gateway: %v", err)
	}
	httpsListener := savedGW.Spec.Listeners[0]
	if httpsListener.TLS == nil || len(httpsListener.TLS.CertificateRefs) != 1 || string(httpsListener.TLS.CertificateRefs[0].Name) != SecretWildcardTLS {
		t.Fatalf("gateway must reference traefik/%s TLS secret", SecretWildcardTLS)
	}
	if httpsListener.AllowedRoutes == nil || *httpsListener.AllowedRoutes.Namespaces.From != gatewayv1.NamespacesFromAll {
		t.Fatal("gateway listener must set allowedRoutes.namespaces.from: All")
	}

	route := BuildRepoHTTPRoute(HTTPRouteSpec{
		Namespace:    NamespaceProd,
		Owner:        "admin",
		Repo:         "go-gateway-svc",
		BaseDomain:   "demo.test",
		StableWeight: 90,
		CanaryWeight: 10,
		FencingToken: 7,
	})
	// Gateway API rule: URLRewrite and RequestRedirect must NEVER coexist in the same rule.
	for _, f := range route.Spec.Rules[0].Filters {
		if f.Type == gatewayv1.HTTPRouteFilterRequestRedirect {
			t.Fatal("URLRewrite and RequestRedirect must not coexist in the same HTTPRouteRule")
		}
	}
	if err := c.ApplyHTTPRoute(ctx, route); err != nil {
		t.Fatalf("ApplyHTTPRoute failed: %v", err)
	}
}

func TestPlatformStackPureGoAndCosignKeySplit(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient()

	report, err := c.ApplyPlatformStack(ctx, PlatformStackConfig{
		BaseDomain:         "platform.test",
		Profile:            ProfileHA,
		EnableTelepresence: true,
	})
	if err != nil {
		t.Fatalf("ApplyPlatformStack failed: %v", err)
	}
	if report.Domain != "platform.test" || len(report.CosignPublicKeyPEM) == 0 || report.RootCASHA256 == "" {
		t.Fatalf("unexpected platform report: %+v", report)
	}

	// Verify Cosign keypair secret split: private key ONLY in gitea, public key ONLY in aiops!
	privSec, err := kube.CoreV1().Secrets(NamespaceGitea).Get(ctx, SecretCosignPrivKey, metav1.GetOptions{})
	if err != nil || len(privSec.Data["cosign.key"]) == 0 {
		t.Fatalf("expected gitea/cosign-priv-key with private key: %v", err)
	}
	pubSec, err := kube.CoreV1().Secrets(NamespaceAIOps).Get(ctx, SecretCosignPubKey, metav1.GetOptions{})
	if err != nil || len(pubSec.Data["cosign.pub"]) == 0 {
		t.Fatalf("expected aiops/cosign-pub-key with public key: %v", err)
	}
	if _, leaked := pubSec.Data["cosign.key"]; leaked {
		t.Fatal("SECURITY VIOLATION: cosign private key MUST NEVER exist in aiops namespace")
	}

	// Verify openvscode-server + workspace-sync sidecar under aiops-code-sa with automount=false & aiops.events.repos.>.
	codeDep, err := kube.AppsV1().Deployments(NamespaceAIOps).Get(ctx, "openvscode-server", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("missing openvscode-server deployment: %v", err)
	}
	if codeDep.Spec.Template.Spec.ServiceAccountName != SACode ||
		codeDep.Spec.Template.Spec.AutomountServiceAccountToken == nil ||
		*codeDep.Spec.Template.Spec.AutomountServiceAccountToken != false {
		t.Fatal("openvscode-server must run under aiops-code-sa with automountServiceAccountToken=false")
	}
	foundSyncFilter := false
	for _, ctr := range codeDep.Spec.Template.Spec.Containers {
		if ctr.Name == "workspace-sync" {
			for _, ev := range ctr.Env {
				if ev.Name == "NATS_SUBJECT_FILTER" && ev.Value == events.WorkspaceSyncFilter {
					foundSyncFilter = true
				}
			}
		}
	}
	if !foundSyncFilter {
		t.Fatalf("workspace-sync sidecar must subscribe to %s", events.WorkspaceSyncFilter)
	}

	// Verify Gitea INSTALL_LOCK=true and Telepresence excludes prod.
	giteaDep, _ := kube.AppsV1().Deployments(NamespaceGitea).Get(ctx, "gitea", metav1.GetOptions{})
	foundInstallLock := false
	for _, ev := range giteaDep.Spec.Template.Spec.Containers[0].Env {
		if ev.Name == "GITEA__security__INSTALL_LOCK" && ev.Value == "true" {
			foundInstallLock = true
		}
	}
	if !foundInstallLock {
		t.Fatal("gitea deployment must set GITEA__security__INSTALL_LOCK=true")
	}

	tpDep, _ := kube.AppsV1().Deployments(NamespaceAmbassador).Get(ctx, "traffic-manager", metav1.GetOptions{})
	for _, ev := range tpDep.Spec.Template.Spec.Containers[0].Env {
		if ev.Name == "MANAGED_NAMESPACES" && strings.Contains(ev.Value, NamespaceProd) {
			t.Fatalf("SECURITY VIOLATION: Telepresence traffic-manager MUST NEVER manage prod: %s", ev.Value)
		}
	}
}

func TestScalingHPAPDBTopologyPriorityQuotaLimitRange(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient()

	if err := c.ApplyProfileScaling(ctx, ProfileHA); err != nil {
		t.Fatalf("ApplyProfileScaling(ha) failed: %v", err)
	}

	incHPA, err := kube.AutoscalingV2().HorizontalPodAutoscalers(NamespaceAIOps).Get(ctx, "incident-engine-hpa", metav1.GetOptions{})
	if err != nil || *incHPA.Spec.MinReplicas != 2 || incHPA.Spec.MaxReplicas != 20 {
		t.Fatalf("expected incident-engine HPA 2..20, got %+v err=%v", incHPA, err)
	}
	orchHPA, err := kube.AutoscalingV2().HorizontalPodAutoscalers(NamespaceAIOps).Get(ctx, "adk-orchestrator-hpa", metav1.GetOptions{})
	if err != nil || *orchHPA.Spec.MinReplicas != 2 || orchHPA.Spec.MaxReplicas != 10 {
		t.Fatalf("expected adk-orchestrator HPA 2..10, got %+v err=%v", orchHPA, err)
	}
	pdb, err := kube.PolicyV1().PodDisruptionBudgets(NamespaceAIOps).Get(ctx, "adk-orchestrator-pdb", metav1.GetOptions{})
	if err != nil || pdb.Spec.MinAvailable.IntVal != 1 {
		t.Fatalf("expected PDB minAvailable=1, got %+v err=%v", pdb, err)
	}
	pcs, _ := kube.SchedulingV1().PriorityClasses().List(ctx, metav1.ListOptions{})
	if len(pcs.Items) != 3 {
		t.Fatalf("expected 3 PriorityClasses, got %d", len(pcs.Items))
	}
	tscs := BuildTopologySpreadConstraints(map[string]string{LabelAppName: "adk-orchestrator"})
	if len(tscs) != 2 || tscs[0].TopologyKey != "kubernetes.io/hostname" {
		t.Fatalf("unexpected TopologySpreadConstraints: %+v", tscs)
	}
	rq, err := kube.CoreV1().ResourceQuotas(NamespaceProd).Get(ctx, "aiops-quota-prod", metav1.GetOptions{})
	if err != nil || len(rq.Spec.Hard) == 0 {
		t.Fatalf("expected prod ResourceQuota, got %v", err)
	}
	lr, err := kube.CoreV1().LimitRanges(NamespaceProd).Get(ctx, "aiops-limits-prod", metav1.GetOptions{})
	if err != nil || len(lr.Spec.Limits) == 0 {
		t.Fatalf("expected prod LimitRange, got %v", err)
	}
}

type mockLokiSink struct {
	mu      sync.Mutex
	entries []LokiLogEntry
}

func (m *mockLokiSink) Push(_ context.Context, entry LokiLogEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries = append(m.entries, entry)
	return nil
}

func TestInformerWatcherDLPBoundary1DriftAndInterceptSync(t *testing.T) {
	ctx := context.Background()
	c, kube, _ := newTestClient()
	mockBus := events.NewMemoryMock()
	if err := mockBus.EnsureTopology(ctx); err != nil {
		t.Fatalf("EnsureTopology failed: %v", err)
	}

	// 1. Boundary #1 LogIngestor: scrubs secrets/PII once and fans out to Loki (low-cardinality labels) + AIOPS_LOGS.
	loki := &mockLokiSink{}
	scrubber := telemetry.NewScrubber()
	ingestor := NewLogIngestor(scrubber, loki, mockBus)

	rawLogs := "ERROR request failed trace_id=4bf92f3577b34da6a3ce929d0e0e4736 api_key=AIzaSyDaGmWKa4JsXZ-HjGw7ISLn_3namBGewQe email=sre@acme.test\nINFO healthy check ok\n"
	n, err := ingestor.IngestStream(ctx, LogStreamMetadata{
		Env:       NamespaceDev,
		Owner:     "admin",
		Repo:      "go-gateway-svc",
		Pod:       "go-gateway-svc-1",
		Container: "go-gateway-svc",
	}, strings.NewReader(rawLogs))
	if err != nil || n != 2 {
		t.Fatalf("IngestStream failed: count=%d err=%v", n, err)
	}
	if len(loki.entries) != 2 {
		t.Fatalf("expected 2 Loki entries, got %d", len(loki.entries))
	}
	// Verify ZERO plaintext secrets/PII and ZERO trace_id label in Loki!
	if strings.Contains(loki.entries[0].Line, "AIzaSyDa") || strings.Contains(loki.entries[0].Line, "sre@acme.test") {
		t.Fatalf("Boundary #1 DLP leak in Loki entry: %s", loki.entries[0].Line)
	}
	if _, hasTraceLabel := loki.entries[0].Labels["trace_id"]; hasTraceLabel {
		t.Fatal("CARDINALITY VIOLATION: trace_id MUST NEVER be a Loki stream label")
	}
	if loki.entries[0].Labels["level"] != "error" || len(loki.entries[0].Labels) != 6 {
		t.Fatalf("unexpected Loki labels: %+v", loki.entries[0].Labels)
	}
	// Verify JetStream AIOPS_LOGS received scrubbed messages.
	msgs, err := mockBus.TailLogs(ctx, events.LogFilterSubject(NamespaceDev, "admin", "go-gateway-svc"), 10)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("expected 2 messages in AIOPS_LOGS, got %d err=%v", len(msgs), err)
	}
	if strings.Contains(string(msgs[0].Data), "AIzaSyDa") || strings.Contains(string(msgs[0].Data), "sre@acme.test") {
		t.Fatalf("Boundary #1/#2 DLP leak in AIOPS_LOGS: %s", string(msgs[0].Data))
	}

	// 2. Drift Detector MUST ignore Telepresence traffic-agent sidecar & annotations in dev/stage!
	desired := DesiredWorkloadSpec{
		Namespace: NamespaceDev,
		Owner:     "admin",
		Repo:      "go-gateway-svc",
		Image:     "gitea.demo.test/admin/go-gateway-svc:v1",
		Replicas:  1,
		Port:      8080,
	}
	if _, err := c.ApplyWorkload(ctx, desired, 1); err != nil {
		t.Fatalf("ApplyWorkload dev failed: %v", err)
	}

	// Mutate live dev Deployment as Telepresence does (add traffic-agent sidecar, tel- volume, annotations).
	dep, _ := kube.AppsV1().Deployments(NamespaceDev).Get(ctx, "go-gateway-svc", metav1.GetOptions{})
	dep.Spec.Template.Annotations[AnnotationTelepresencePrefix+"injected-at"] = "2026-12-07T20:00:00Z"
	dep.Spec.Template.Spec.Containers = append(dep.Spec.Template.Spec.Containers, corev1.Container{
		Name:  TrafficAgentContainerName,
		Image: "ghcr.io/telepresenceio/tel2:2.21.1",
	})
	dep.Spec.Template.Spec.Volumes = append(dep.Spec.Template.Spec.Volumes, corev1.Volume{Name: "traffic-annotations"})
	_, _ = kube.AppsV1().Deployments(NamespaceDev).Update(ctx, dep, metav1.UpdateOptions{})

	driftReport, err := c.DetectDrift(ctx, NamespaceDev, "go-gateway-svc", desired)
	if err != nil {
		t.Fatalf("DetectDrift failed: %v", err)
	}
	if driftReport.Drifted {
		t.Fatalf("Telepresence traffic-agent MUST NOT cause false Drift alarm in dev: %+v", driftReport.Items)
	}
	if !driftReport.TelepresenceActive || !driftReport.TelepresenceIgnored {
		t.Fatalf("expected TelepresenceActive & TelepresenceIgnored to be true: %+v", driftReport)
	}

	// Out-of-band kubectl scale to 3 replicas MUST trigger real Drift!
	if err := c.ScaleDeployment(ctx, NamespaceDev, "go-gateway-svc", 3, 2); err != nil {
		t.Fatalf("scale out-of-band failed: %v", err)
	}
	driftReal, err := c.DetectDrift(ctx, NamespaceDev, "go-gateway-svc", desired)
	if err != nil || !driftReal.Drifted {
		t.Fatalf("expected real replica drift to be detected: %+v err=%v", driftReal, err)
	}
	if err := PublishDriftReport(ctx, mockBus, "admin", driftReal); err != nil {
		t.Fatalf("PublishDriftReport failed: %v", err)
	}

	// 3. SyncActiveIntercepts -> aiops_intercepts KV + stale cleanup.
	_, _ = kube.CoreV1().Pods(NamespaceDev).Create(ctx, &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "go-gateway-svc-pod-1",
			Namespace: NamespaceDev,
			Labels:    map[string]string{LabelOwner: "admin", LabelRepo: "go-gateway-svc"},
			Annotations: map[string]string{
				AnnotationTelepresencePrefix + "intercept-id":   "ic-99",
				AnnotationTelepresencePrefix + "intercepted-by": "jay-macbook",
			},
		},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "go-gateway-svc", Image: "img"},
				{Name: TrafficAgentContainerName, Image: "tel2"},
			},
		},
	}, metav1.CreateOptions{})

	// Pre-populate a stale intercept entry that should be cleaned up.
	_, _ = mockBus.Put(ctx, events.BucketIntercepts, "stage.admin.stale-svc", []byte(`{}`))

	ics, err := SyncActiveIntercepts(ctx, c, mockBus, []string{NamespaceDev, NamespaceStage})
	if err != nil || len(ics) != 1 || ics[0].InterceptID != "ic-99" {
		t.Fatalf("unexpected SyncActiveIntercepts result: %+v err=%v", ics, err)
	}
	keys, _ := mockBus.Keys(ctx, events.BucketIntercepts)
	if len(keys) != 1 || keys[0] != "dev.admin.go-gateway-svc" {
		t.Fatalf("expected only active intercept key in aiops_intercepts, got %v", keys)
	}
}

func TestBackupCronJobLiteAndHAAndStatusPublish(t *testing.T) {
	ctx := context.Background()
	c, _, _ := newTestClient()
	mockBus := events.NewMemoryMock()
	_ = mockBus.EnsureTopology(ctx)

	liteCJ, err := c.ApplyBackupCronJob(ctx, BackupCronJobSpec{Profile: ProfileLite})
	if err != nil {
		t.Fatalf("ApplyBackupCronJob(lite) failed: %v", err)
	}
	liteCmd := strings.Join(liteCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command, " ")
	if !strings.Contains(liteCmd, "VACUUM INTO") || !strings.Contains(liteCmd, "sha256sum") {
		t.Fatalf("lite backup CronJob must run SQLite VACUUM INTO + Root CA sha256sum: %s", liteCmd)
	}

	haCJ, err := c.ApplyBackupCronJob(ctx, BackupCronJobSpec{Profile: ProfileHA})
	if err != nil {
		t.Fatalf("ApplyBackupCronJob(ha) failed: %v", err)
	}
	haCmd := strings.Join(haCJ.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Command, " ")
	if !strings.Contains(haCmd, "pg_dump") || !strings.Contains(haCmd, "sha256sum") {
		t.Fatalf("ha backup CronJob must run pg_dump + Root CA sha256sum: %s", haCmd)
	}

	status := BackupStatus{
		Profile:      ProfileHA,
		Status:       "ok",
		CompletedAt:  time.Now().UTC(),
		ArchivePath:  "/backup/20261207T200000Z/postgres.dump",
		RootCASHA256: "abcdef123456",
		SizeBytes:    4096,
		DurationMS:   850,
	}
	if err := PublishBackupStatus(ctx, mockBus, status); err != nil {
		t.Fatalf("PublishBackupStatus failed: %v", err)
	}
	entry, err := mockBus.Get(ctx, events.BucketHealth, events.HealthKeyBackupStatus)
	if err != nil {
		t.Fatalf("missing aiops_health/backup_status: %v", err)
	}
	var decoded BackupStatus
	if err := json.Unmarshal(entry.Value, &decoded); err != nil || decoded.Status != "ok" || decoded.RootCASHA256 != "abcdef123456" {
		t.Fatalf("unexpected decoded backup status: %+v err=%v", decoded, err)
	}
}

func TestASTZeroHelmAndZeroOSExec(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir failed: %v", err)
	}
	fset := token.NewFileSet()
	checkedFiles := 0

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		path := filepath.Clean(e.Name())
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		checkedFiles++
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if importPath == "os/exec" {
				t.Fatalf("AST ISOLATION VIOLATION: %s imports forbidden package os/exec", path)
			}
			if strings.Contains(strings.ToLower(importPath), "helm") {
				t.Fatalf("AST ISOLATION VIOLATION: %s imports forbidden helm package %q", path, importPath)
			}
		}

		fullAST, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatalf("full parse %s: %v", path, err)
		}
		ast.Inspect(fullAST, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			ident, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			if ident.Name == "exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
				t.Fatalf("AST ISOLATION VIOLATION: %s invokes exec.%s", path, sel.Sel.Name)
			}
			return true
		})
	}
	if checkedFiles < 11 {
		t.Fatalf("expected at least 11 Go source files inspected by AST check, got %d", checkedFiles)
	}
}

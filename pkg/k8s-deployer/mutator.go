package k8sdeployer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// SecretFingerprint exposes ONLY non-secret metadata for a Kubernetes Secret entry.
// Plaintext secret values are structurally absent and never returned by ClusterMutator.
type SecretFingerprint struct {
	Key          string    `json:"key"`
	SHA256Prefix string    `json:"sha256_prefix"`
	UpdatedAt    time.Time `json:"updated_at"`
	UpdatedBy    string    `json:"updated_by"`
}

type secretKeyMeta struct {
	UpdatedAt time.Time `json:"updated_at"`
	UpdatedBy string    `json:"updated_by"`
}

// ContractDependencyEdge describes a verified .aiops.yaml service-to-service dependency
// used to synthesize least-privilege NetworkPolicies.
type ContractDependencyEdge struct {
	FromService   string `json:"from_service"`
	ToService     string `json:"to_service"`
	ToPort        int32  `json:"to_port"`
	ToAdminPort   int32  `json:"to_admin_port,omitempty"`
	ToMetricsPort int32  `json:"to_metrics_port,omitempty"`
}

// ClusterMutator embeds ClusterReader and holds all Kubernetes write/mutation capabilities.
// ONLY services/adk-orchestrator (and one-time cmd/bootstrap) may import ClusterMutator.
type ClusterMutator interface {
	ClusterReader

	ApplyWorkload(ctx context.Context, spec DesiredWorkloadSpec, fencingToken uint64) (*DeploymentState, error)
	SetCanaryWeights(ctx context.Context, namespace, repo string, stableWeight, canaryWeight int32, fencingToken uint64) error
	AbortCanary(ctx context.Context, namespace, repo string, fencingToken uint64) error
	RollbackDeployment(ctx context.Context, namespace, name string, targetRevision int64, fencingToken uint64) error
	ScaleDeployment(ctx context.Context, namespace, name string, replicas int32, fencingToken uint64) error
	ReconcileDrift(ctx context.Context, namespace, repo string, desired DesiredWorkloadSpec, fencingToken uint64) error

	// Write-Only App Secrets & Stateless-HA prod HITL Staging.
	UpsertAppSecrets(ctx context.Context, namespace, repo string, secrets map[string][]byte, updatedBy string) ([]SecretFingerprint, error)
	DeleteAppSecret(ctx context.Context, namespace, repo, key string) error
	StagePendingProdSecret(ctx context.Context, repo, approvalID string, secrets map[string][]byte, updatedBy string, expiresAt time.Time) ([]SecretFingerprint, error)
	CommitPendingProdSecret(ctx context.Context, repo, approvalID, approvedBy string) ([]SecretFingerprint, error)
	CleanupPendingProdSecret(ctx context.Context, repo, approvalID string) error
	GCExpiredPendingProdSecrets(ctx context.Context, now time.Time) (int, error)
	ListAppSecretFingerprints(ctx context.Context, namespace, repo string) ([]SecretFingerprint, error)

	// Per-Env App ConfigMap.
	UpsertAppConfig(ctx context.Context, namespace, repo string, data map[string]string) error
	GetAppConfig(ctx context.Context, namespace, repo string) (map[string]string, error)

	// Contract-Synthesized NetworkPolicy & Teardown.
	SyncContractNetworkPolicy(ctx context.Context, namespace string, edges []ContractDependencyEdge) error
	DeleteRepoWorkloads(ctx context.Context, namespace, repo string) error
}

// Compile-time assertion that *Client implements ClusterMutator.
var _ ClusterMutator = (*Client)(nil)

// AppSecretName returns the canonical write-only app Secret name (`app-secrets-<repo>`).
func AppSecretName(repo string) string {
	return "app-secrets-" + sanitizeK8sName(repo)
}

// PendingProdSecretName returns the canonical unmounted HITL staging Secret name
// (`app-secrets-<repo>-pending-<approval_id>`).
func PendingProdSecretName(repo, approvalID string) string {
	return fmt.Sprintf("app-secrets-%s-pending-%s", sanitizeK8sName(repo), sanitizeK8sName(approvalID))
}

// AppConfigName returns the canonical per-env ConfigMap name (`app-config-<repo>`).
func AppConfigName(repo string) string {
	return "app-config-" + sanitizeK8sName(repo)
}

// RouteName returns the canonical Gateway API HTTPRoute name (`route-<repo>`).
func RouteName(repo string) string {
	return "route-" + sanitizeK8sName(repo)
}

// ComputeSecretSHA256Prefix returns the canonical fingerprint format `"sha256:<8-hex>"`.
func ComputeSecretSHA256Prefix(value []byte) string {
	sum := sha256.Sum256(value)
	return "sha256:" + hex.EncodeToString(sum[:4])
}

// ApplyWorkload idempotently creates or updates a workload Deployment + Service (and optional
// HTTPRoute). It enforces monotonic aiops.io/fencing-token checks and unconditionally stamps
// telepresence.getambassador.io/inject-traffic-agent: "disabled" on every prod pod template.
func (c *Client) ApplyWorkload(ctx context.Context, spec DesiredWorkloadSpec, fencingToken uint64) (*DeploymentState, error) {
	if strings.TrimSpace(spec.Namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if strings.TrimSpace(spec.Repo) == "" {
		return nil, fmt.Errorf("%w: repo is required", ErrInvalidSpec)
	}
	if strings.TrimSpace(spec.Image) == "" {
		return nil, fmt.Errorf("%w: image is required", ErrInvalidSpec)
	}
	if spec.Replicas <= 0 {
		spec.Replicas = 1
	}
	if spec.Port <= 0 {
		spec.Port = 8080
	}
	if spec.Track == "" {
		spec.Track = "stable"
	}

	depName := spec.EffectiveDeploymentName()
	existing, err := c.kube.AppsV1().Deployments(spec.Namespace).Get(ctx, depName, metav1.GetOptions{})
	exists := true
	if err != nil {
		if apierrors.IsNotFound(err) {
			exists = false
		} else {
			return nil, fmt.Errorf("k8s-deployer: get deployment %s/%s: %w", spec.Namespace, depName, err)
		}
	}

	var nextRev int64 = 1
	if exists {
		if err := checkFencingToken(existing.Annotations, fencingToken); err != nil {
			return nil, err
		}
		if spec.ExpectedResourceVersion != "" && existing.ResourceVersion != spec.ExpectedResourceVersion {
			return nil, fmt.Errorf("%w: expected=%s live=%s", ErrResourceVersionConflict, spec.ExpectedResourceVersion, existing.ResourceVersion)
		}
		if prevRev, parseErr := strconv.ParseInt(existing.Annotations[AnnotationRevision], 10, 64); parseErr == nil && prevRev > 0 {
			nextRev = prevRev + 1
		}
	}

	dep := buildWorkloadDeployment(spec, depName, fencingToken, nextRev)
	var saved *appsv1.Deployment
	if exists {
		dep.ResourceVersion = existing.ResourceVersion
		saved, err = c.kube.AppsV1().Deployments(spec.Namespace).Update(ctx, dep, metav1.UpdateOptions{})
	} else {
		saved, err = c.kube.AppsV1().Deployments(spec.Namespace).Create(ctx, dep, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: apply deployment %s/%s: %w", spec.Namespace, depName, err)
	}

	// Record a ReplicaSet snapshot for this revision so RollbackDeployment works reliably
	// in both live clusters and unit tests backed by client-go/kubernetes/fake.
	if err := c.recordRevisionSnapshot(ctx, saved, nextRev); err != nil {
		return nil, err
	}

	// Ensure backing Kubernetes Service exists.
	if err := c.ensureWorkloadService(ctx, spec, depName); err != nil {
		return nil, err
	}

	// Optionally ensure Gateway API HTTPRoute.
	if spec.ExposeRoute && c.gw != nil {
		domain := spec.BaseDomain
		if domain == "" {
			domain = c.baseDomain
		}
		route := BuildRepoHTTPRoute(HTTPRouteSpec{
			Namespace:    spec.Namespace,
			Owner:        spec.Owner,
			Repo:         spec.Repo,
			BaseDomain:   domain,
			ServicePort:  80,
			StableWeight: 100,
			CanaryWeight: 0,
			FencingToken: fencingToken,
		})
		if err := c.ApplyHTTPRoute(ctx, route); err != nil {
			return nil, err
		}
	}

	return deploymentToState(saved), nil
}

func buildWorkloadDeployment(spec DesiredWorkloadSpec, depName string, fencingToken uint64, revision int64) *appsv1.Deployment {
	selectorLabels := map[string]string{
		LabelAppName: sanitizeK8sName(spec.Repo),
		LabelRepo:    sanitizeK8sName(spec.Repo),
		LabelEnv:     spec.Namespace,
		LabelTrack:   spec.Track,
	}
	if spec.Owner != "" {
		selectorLabels[LabelOwner] = sanitizeK8sName(spec.Owner)
	}

	metaLabels := cloneStringMap(spec.Labels)
	if metaLabels == nil {
		metaLabels = map[string]string{}
	}
	for k, v := range selectorLabels {
		metaLabels[k] = v
	}
	metaLabels[LabelManagedBy] = ManagedByValue

	depAnnotations := cloneStringMap(spec.Annotations)
	if depAnnotations == nil {
		depAnnotations = map[string]string{}
	}
	depAnnotations[AnnotationRevision] = strconv.FormatInt(revision, 10)
	if fencingToken > 0 {
		depAnnotations[AnnotationFencingToken] = strconv.FormatUint(fencingToken, 10)
	}
	if spec.CommitSHA != "" {
		depAnnotations[AnnotationCommitSHA] = spec.CommitSHA
	}

	podAnnotations := cloneStringMap(spec.PodAnnotations)
	if podAnnotations == nil {
		podAnnotations = map[string]string{}
	}
	// CRITICAL: Unconditional prod Telepresence wall (01 §4.9).
	if spec.Namespace == NamespaceProd {
		podAnnotations[AnnotationTelepresenceInject] = TelepresenceInjectDisabled
	}

	ports := []corev1.ContainerPort{
		{Name: "http", ContainerPort: spec.Port, Protocol: corev1.ProtocolTCP},
	}
	if spec.AdminPort > 0 {
		ports = append(ports, corev1.ContainerPort{
			Name:          "admin",
			ContainerPort: spec.AdminPort,
			Protocol:      corev1.ProtocolTCP,
		})
	}

	envMap := cloneStringMap(spec.Env)
	if envMap == nil {
		envMap = map[string]string{}
	}
	if spec.Namespace == NamespaceProd {
		// Layer 2 chaos exclusion guarantee: APP_ENV is always "prod" in prod namespace.
		envMap["APP_ENV"] = NamespaceProd
	} else if _, ok := envMap["APP_ENV"]; !ok {
		envMap["APP_ENV"] = spec.Namespace
	}

	envKeys := make([]string, 0, len(envMap))
	for k := range envMap {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	envVars := make([]corev1.EnvVar, 0, len(envKeys))
	for _, k := range envKeys {
		envVars = append(envVars, corev1.EnvVar{Name: k, Value: envMap[k]})
	}

	optionalTrue := true
	envFrom := []corev1.EnvFromSource{
		{
			ConfigMapRef: &corev1.ConfigMapEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: AppConfigName(spec.Repo)},
				Optional:             &optionalTrue,
			},
		},
		{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: AppSecretName(spec.Repo)},
				Optional:             &optionalTrue,
			},
		},
	}

	container := corev1.Container{
		Name:            sanitizeK8sName(spec.Repo),
		Image:           spec.Image,
		ImagePullPolicy: corev1.PullIfNotPresent,
		Ports:           ports,
		Env:             envVars,
		EnvFrom:         envFrom,
		Resources:       spec.Resources,
	}
	if spec.HealthPath != "" {
		container.LivenessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: spec.HealthPath,
					Port: intstr.FromInt32(spec.Port),
				},
			},
			InitialDelaySeconds: 5,
			PeriodSeconds:       10,
		}
	}
	if spec.ReadyPath != "" {
		container.ReadinessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: spec.ReadyPath,
					Port: intstr.FromInt32(spec.Port),
				},
			},
			InitialDelaySeconds: 3,
			PeriodSeconds:       5,
		}
	}

	pullSecrets := make([]corev1.LocalObjectReference, 0, len(spec.ImagePullSecrets))
	for _, ps := range spec.ImagePullSecrets {
		if ps != "" {
			pullSecrets = append(pullSecrets, corev1.LocalObjectReference{Name: ps})
		}
	}

	replicas := spec.Replicas
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        depName,
			Namespace:   spec.Namespace,
			Labels:      metaLabels,
			Annotations: depAnnotations,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selectorLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      cloneStringMap(metaLabels),
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: spec.ServiceAccountName,
					ImagePullSecrets:   pullSecrets,
					Containers:         []corev1.Container{container},
				},
			},
		},
	}
}

func (c *Client) recordRevisionSnapshot(ctx context.Context, dep *appsv1.Deployment, rev int64) error {
	rsName := fmt.Sprintf("%s-rev-%d", dep.Name, rev)
	isController := true
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      rsName,
			Namespace: dep.Namespace,
			Labels:    cloneStringMap(dep.Labels),
			Annotations: map[string]string{
				AnnotationRevision: strconv.FormatInt(rev, 10),
			},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion: "apps/v1",
					Kind:       "Deployment",
					Name:       dep.Name,
					UID:        dep.UID,
					Controller: &isController,
				},
			},
		},
		Spec: appsv1.ReplicaSetSpec{
			Replicas: dep.Spec.Replicas,
			Selector: dep.Spec.Selector.DeepCopy(),
			Template: *dep.Spec.Template.DeepCopy(),
		},
	}
	existing, err := c.kube.AppsV1().ReplicaSets(dep.Namespace).Get(ctx, rsName, metav1.GetOptions{})
	if err == nil {
		rs.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.AppsV1().ReplicaSets(dep.Namespace).Update(ctx, rs, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.AppsV1().ReplicaSets(dep.Namespace).Create(ctx, rs, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: record replicaset snapshot %s/%s: %w", dep.Namespace, rsName, err)
	}
	return nil
}

func (c *Client) ensureWorkloadService(ctx context.Context, spec DesiredWorkloadSpec, depName string) error {
	svcName := depName
	if spec.Track == "stable" {
		// Create both canonical `<repo>` and `<repo>-stable` services for seamless canary routing.
		if err := c.upsertService(ctx, spec, sanitizeK8sName(spec.Repo)); err != nil {
			return err
		}
		if err := c.upsertService(ctx, spec, sanitizeK8sName(spec.Repo)+"-stable"); err != nil {
			return err
		}
		return nil
	}
	return c.upsertService(ctx, spec, svcName)
}

func (c *Client) upsertService(ctx context.Context, spec DesiredWorkloadSpec, svcName string) error {
	selector := map[string]string{
		LabelAppName: sanitizeK8sName(spec.Repo),
		LabelRepo:    sanitizeK8sName(spec.Repo),
		LabelEnv:     spec.Namespace,
		LabelTrack:   spec.Track,
	}
	ports := []corev1.ServicePort{
		{
			Name:       "http",
			Port:       80,
			TargetPort: intstr.FromInt32(spec.Port),
			Protocol:   corev1.ProtocolTCP,
		},
	}
	if spec.AdminPort > 0 {
		ports = append(ports, corev1.ServicePort{
			Name:       "admin",
			Port:       spec.AdminPort,
			TargetPort: intstr.FromInt32(spec.AdminPort),
			Protocol:   corev1.ProtocolTCP,
		})
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      svcName,
			Namespace: spec.Namespace,
			Labels: map[string]string{
				LabelAppName:   sanitizeK8sName(spec.Repo),
				LabelRepo:      sanitizeK8sName(spec.Repo),
				LabelEnv:       spec.Namespace,
				LabelTrack:     spec.Track,
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: selector,
			Ports:    ports,
			Type:     corev1.ServiceTypeClusterIP,
		},
	}
	existing, err := c.kube.CoreV1().Services(spec.Namespace).Get(ctx, svcName, metav1.GetOptions{})
	if err == nil {
		svc.ResourceVersion = existing.ResourceVersion
		svc.Spec.ClusterIP = existing.Spec.ClusterIP
		_, err = c.kube.CoreV1().Services(spec.Namespace).Update(ctx, svc, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().Services(spec.Namespace).Create(ctx, svc, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: upsert service %s/%s: %w", spec.Namespace, svcName, err)
	}
	return nil
}

// SetCanaryWeights updates the Gateway API HTTPRoute backend weights for `<repo>-stable`
// and `<repo>-canary`, enforcing monotonic aiops.io/fencing-token checks.
func (c *Client) SetCanaryWeights(ctx context.Context, namespace, repo string, stableWeight, canaryWeight int32, fencingToken uint64) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%w: repo is required", ErrInvalidSpec)
	}
	if stableWeight < 0 || canaryWeight < 0 || stableWeight+canaryWeight != 100 {
		return fmt.Errorf("%w: stable(%d) + canary(%d) must equal 100 and be non-negative", ErrInvalidWeights, stableWeight, canaryWeight)
	}
	if c.gw == nil {
		return ErrGatewayClientUnavailable
	}

	routeName := RouteName(repo)
	existing, err := c.gw.GatewayV1().HTTPRoutes(namespace).Get(ctx, routeName, metav1.GetOptions{})
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return fmt.Errorf("k8s-deployer: get httproute %s/%s: %w", namespace, routeName, err)
		}
		route := BuildRepoHTTPRoute(HTTPRouteSpec{
			Namespace:    namespace,
			Repo:         repo,
			BaseDomain:   c.baseDomain,
			ServicePort:  80,
			StableWeight: stableWeight,
			CanaryWeight: canaryWeight,
			FencingToken: fencingToken,
		})
		_, createErr := c.gw.GatewayV1().HTTPRoutes(namespace).Create(ctx, route, metav1.CreateOptions{})
		if createErr != nil {
			return fmt.Errorf("k8s-deployer: create canary httproute %s/%s: %w", namespace, routeName, createErr)
		}
		return nil
	}

	if err := checkFencingToken(existing.Annotations, fencingToken); err != nil {
		return err
	}

	updated := existing.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	if fencingToken > 0 {
		updated.Annotations[AnnotationFencingToken] = strconv.FormatUint(fencingToken, 10)
	}

	stableSvc := sanitizeK8sName(repo) + "-stable"
	canarySvc := sanitizeK8sName(repo) + "-canary"
	setHTTPRouteWeights(updated, stableSvc, canarySvc, 80, stableWeight, canaryWeight)

	if _, err := c.gw.GatewayV1().HTTPRoutes(namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("k8s-deployer: update canary weights %s/%s: %w", namespace, routeName, err)
	}
	return nil
}

// AbortCanary immediately shifts 100% traffic back to stable (with fencing check) and
// scales the `<repo>-canary` Deployment down to 0 if present.
func (c *Client) AbortCanary(ctx context.Context, namespace, repo string, fencingToken uint64) error {
	if err := c.SetCanaryWeights(ctx, namespace, repo, 100, 0, fencingToken); err != nil {
		return err
	}
	canaryDepName := sanitizeK8sName(repo) + "-canary"
	if err := c.ScaleDeployment(ctx, namespace, canaryDepName, 0, fencingToken); err != nil {
		if !errors.Is(err, ErrDeploymentNotFound) {
			return err
		}
	}
	return nil
}

// RollbackDeployment restores a Deployment's pod template to a prior revision's ReplicaSet
// snapshot while enforcing monotonic fencing token checks and preserving prod invariants.
func (c *Client) RollbackDeployment(ctx context.Context, namespace, name string, targetRevision int64, fencingToken uint64) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	dep, err := c.kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: %s/%s", ErrDeploymentNotFound, namespace, name)
		}
		return fmt.Errorf("k8s-deployer: get deployment %s/%s: %w", namespace, name, err)
	}
	if err := checkFencingToken(dep.Annotations, fencingToken); err != nil {
		return err
	}

	currentRev, _ := strconv.ParseInt(dep.Annotations[AnnotationRevision], 10, 64)
	rsList, err := c.kube.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("k8s-deployer: list replicasets in %s: %w", namespace, err)
	}

	var targetRS *appsv1.ReplicaSet
	var bestPrevRev int64 = -1
	for i := range rsList.Items {
		rs := &rsList.Items[i]
		if !isOwnedByDeployment(rs, dep.Name) {
			continue
		}
		rev, parseErr := strconv.ParseInt(rs.Annotations[AnnotationRevision], 10, 64)
		if parseErr != nil || rev <= 0 {
			continue
		}
		if targetRevision > 0 {
			if rev == targetRevision {
				targetRS = rs
				break
			}
		} else if rev < currentRev && rev > bestPrevRev {
			bestPrevRev = rev
			targetRS = rs
		}
	}
	if targetRS == nil {
		return fmt.Errorf("%w: deployment=%s targetRevision=%d", ErrRevisionNotFound, name, targetRevision)
	}

	updated := dep.DeepCopy()
	updated.Spec.Template = *targetRS.Spec.Template.DeepCopy()
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	nextRev := currentRev + 1
	if nextRev <= 0 {
		nextRev = 1
	}
	updated.Annotations[AnnotationRevision] = strconv.FormatInt(nextRev, 10)
	if fencingToken > 0 {
		updated.Annotations[AnnotationFencingToken] = strconv.FormatUint(fencingToken, 10)
	}
	if namespace == NamespaceProd {
		if updated.Spec.Template.Annotations == nil {
			updated.Spec.Template.Annotations = map[string]string{}
		}
		updated.Spec.Template.Annotations[AnnotationTelepresenceInject] = TelepresenceInjectDisabled
	}

	saved, err := c.kube.AppsV1().Deployments(namespace).Update(ctx, updated, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("k8s-deployer: rollback deployment %s/%s: %w", namespace, name, err)
	}
	return c.recordRevisionSnapshot(ctx, saved, nextRev)
}

func isOwnedByDeployment(rs *appsv1.ReplicaSet, depName string) bool {
	for _, ref := range rs.OwnerReferences {
		if ref.Kind == "Deployment" && ref.Name == depName {
			return true
		}
	}
	return strings.HasPrefix(rs.Name, depName+"-rev-")
}

// ScaleDeployment updates a Deployment's replica count while enforcing fencing tokens.
func (c *Client) ScaleDeployment(ctx context.Context, namespace, name string, replicas int32, fencingToken uint64) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if replicas < 0 {
		return fmt.Errorf("%w: replicas must be >= 0", ErrInvalidSpec)
	}
	dep, err := c.kube.AppsV1().Deployments(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: %s/%s", ErrDeploymentNotFound, namespace, name)
		}
		return fmt.Errorf("k8s-deployer: get deployment %s/%s: %w", namespace, name, err)
	}
	if err := checkFencingToken(dep.Annotations, fencingToken); err != nil {
		return err
	}

	updated := dep.DeepCopy()
	updated.Spec.Replicas = &replicas
	if updated.Annotations == nil {
		updated.Annotations = map[string]string{}
	}
	if fencingToken > 0 {
		updated.Annotations[AnnotationFencingToken] = strconv.FormatUint(fencingToken, 10)
	}
	if _, err := c.kube.AppsV1().Deployments(namespace).Update(ctx, updated, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("k8s-deployer: scale deployment %s/%s: %w", namespace, name, err)
	}
	return nil
}

// ReconcileDrift reconciles a drifted workload back to its desired GitOps specification.
func (c *Client) ReconcileDrift(ctx context.Context, namespace, repo string, desired DesiredWorkloadSpec, fencingToken uint64) error {
	if desired.Namespace == "" {
		desired.Namespace = namespace
	}
	if desired.Repo == "" {
		desired.Repo = repo
	}
	_, err := c.ApplyWorkload(ctx, desired, fencingToken)
	return err
}

// UpsertAppSecrets merges write-only secrets into `<namespace>/app-secrets-<repo>` and
// returns ONLY key names, SHA-256 prefixes, and audit metadata — NEVER plaintext values.
func (c *Client) UpsertAppSecrets(ctx context.Context, namespace, repo string, secrets map[string][]byte, updatedBy string) ([]SecretFingerprint, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if strings.TrimSpace(repo) == "" {
		return nil, fmt.Errorf("%w: repo is required", ErrInvalidSpec)
	}
	secretName := AppSecretName(repo)
	now := c.now()

	existing, err := c.kube.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	exists := true
	if err != nil {
		if apierrors.IsNotFound(err) {
			exists = false
			existing = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      secretName,
					Namespace: namespace,
					Labels: map[string]string{
						LabelRepo:      sanitizeK8sName(repo),
						LabelEnv:       namespace,
						LabelManagedBy: ManagedByValue,
					},
					Annotations: map[string]string{},
				},
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{},
			}
		} else {
			return nil, fmt.Errorf("k8s-deployer: get secret %s/%s: %w", namespace, secretName, err)
		}
	}

	sec := existing.DeepCopy()
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	meta := parseSecretMetadata(sec.Annotations)
	for k, v := range secrets {
		if strings.TrimSpace(k) == "" {
			continue
		}
		cp := make([]byte, len(v))
		copy(cp, v)
		sec.Data[k] = cp
		meta[k] = secretKeyMeta{UpdatedAt: now, UpdatedBy: updatedBy}
	}
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	writeSecretMetadata(sec.Annotations, meta)

	var saved *corev1.Secret
	if exists {
		saved, err = c.kube.CoreV1().Secrets(namespace).Update(ctx, sec, metav1.UpdateOptions{})
	} else {
		saved, err = c.kube.CoreV1().Secrets(namespace).Create(ctx, sec, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: upsert app secrets %s/%s: %w", namespace, secretName, err)
	}
	return buildSecretFingerprints(saved), nil
}

// DeleteAppSecret removes a single key from `<namespace>/app-secrets-<repo>`.
func (c *Client) DeleteAppSecret(ctx context.Context, namespace, repo, key string) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	secretName := AppSecretName(repo)
	existing, err := c.kube.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: %s/%s[%s]", ErrSecretKeyNotFound, namespace, secretName, key)
		}
		return fmt.Errorf("k8s-deployer: get secret %s/%s: %w", namespace, secretName, err)
	}
	if _, ok := existing.Data[key]; !ok {
		return fmt.Errorf("%w: %s/%s[%s]", ErrSecretKeyNotFound, namespace, secretName, key)
	}
	sec := existing.DeepCopy()
	delete(sec.Data, key)
	meta := parseSecretMetadata(sec.Annotations)
	delete(meta, key)
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	writeSecretMetadata(sec.Annotations, meta)

	if _, err := c.kube.CoreV1().Secrets(namespace).Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("k8s-deployer: delete app secret key %s/%s[%s]: %w", namespace, secretName, key, err)
	}
	return nil
}

// StagePendingProdSecret stages write-only secret values for a stateless-HA prod HITL approval
// in an unmounted Kubernetes Secret `prod/app-secrets-<repo>-pending-<approval_id>` stamped with
// expiry metadata. Returns ONLY fingerprints, NEVER plaintext.
func (c *Client) StagePendingProdSecret(ctx context.Context, repo, approvalID string, secrets map[string][]byte, updatedBy string, expiresAt time.Time) ([]SecretFingerprint, error) {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(approvalID) == "" {
		return nil, fmt.Errorf("%w: repo and approvalID are required", ErrInvalidSpec)
	}
	if len(secrets) == 0 {
		return nil, fmt.Errorf("%w: at least one secret key is required", ErrInvalidSpec)
	}
	now := c.now()
	if expiresAt.IsZero() {
		expiresAt = now.Add(15 * time.Minute)
	}
	secretName := PendingProdSecretName(repo, approvalID)
	data := make(map[string][]byte, len(secrets))
	meta := make(map[string]secretKeyMeta, len(secrets))
	for k, v := range secrets {
		if strings.TrimSpace(k) == "" {
			continue
		}
		cp := make([]byte, len(v))
		copy(cp, v)
		data[k] = cp
		meta[k] = secretKeyMeta{UpdatedAt: now, UpdatedBy: updatedBy}
	}

	annotations := map[string]string{
		AnnotationExpiresAt: expiresAt.UTC().Format(time.RFC3339),
	}
	writeSecretMetadata(annotations, meta)

	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: NamespaceProd,
			Labels: map[string]string{
				LabelRepo:            sanitizeK8sName(repo),
				LabelEnv:             NamespaceProd,
				LabelPendingApproval: sanitizeK8sName(approvalID),
				LabelUnmountedSecret: "true",
				LabelManagedBy:       ManagedByValue,
			},
			Annotations: annotations,
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}

	existing, err := c.kube.CoreV1().Secrets(NamespaceProd).Get(ctx, secretName, metav1.GetOptions{})
	var saved *corev1.Secret
	if err == nil {
		sec.ResourceVersion = existing.ResourceVersion
		saved, err = c.kube.CoreV1().Secrets(NamespaceProd).Update(ctx, sec, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		saved, err = c.kube.CoreV1().Secrets(NamespaceProd).Create(ctx, sec, metav1.CreateOptions{})
	}
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: stage pending prod secret %s: %w", secretName, err)
	}
	return buildSecretFingerprints(saved), nil
}

// CommitPendingProdSecret atomically merges staged secret keys from
// `prod/app-secrets-<repo>-pending-<approval_id>` into `prod/app-secrets-<repo>` and
// immediately deletes the staging secret. Returns ONLY fingerprints, NEVER plaintext.
func (c *Client) CommitPendingProdSecret(ctx context.Context, repo, approvalID, approvedBy string) ([]SecretFingerprint, error) {
	if strings.TrimSpace(repo) == "" || strings.TrimSpace(approvalID) == "" {
		return nil, fmt.Errorf("%w: repo and approvalID are required", ErrInvalidSpec)
	}
	pendingName := PendingProdSecretName(repo, approvalID)
	pending, err := c.kube.CoreV1().Secrets(NamespaceProd).Get(ctx, pendingName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s", ErrPendingSecretNotFound, pendingName)
		}
		return nil, fmt.Errorf("k8s-deployer: get pending prod secret %s: %w", pendingName, err)
	}

	// Enforce expiry TTL before committing.
	if rawExp := pending.Annotations[AnnotationExpiresAt]; rawExp != "" {
		if expTime, parseErr := time.Parse(time.RFC3339, rawExp); parseErr == nil {
			if !c.now().Before(expTime) {
				_ = c.kube.CoreV1().Secrets(NamespaceProd).Delete(ctx, pendingName, metav1.DeleteOptions{})
				return nil, fmt.Errorf("%w: %s expired at %s", ErrPendingSecretExpired, pendingName, rawExp)
			}
		}
	}

	fps, err := c.UpsertAppSecrets(ctx, NamespaceProd, repo, pending.Data, approvedBy)
	if err != nil {
		return nil, err
	}
	if delErr := c.kube.CoreV1().Secrets(NamespaceProd).Delete(ctx, pendingName, metav1.DeleteOptions{}); delErr != nil && !apierrors.IsNotFound(delErr) {
		return nil, fmt.Errorf("k8s-deployer: delete committed pending secret %s: %w", pendingName, delErr)
	}
	return fps, nil
}

// CleanupPendingProdSecret deletes an unmounted pending prod staging secret (idempotent).
func (c *Client) CleanupPendingProdSecret(ctx context.Context, repo, approvalID string) error {
	pendingName := PendingProdSecretName(repo, approvalID)
	err := c.kube.CoreV1().Secrets(NamespaceProd).Delete(ctx, pendingName, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("k8s-deployer: cleanup pending prod secret %s: %w", pendingName, err)
	}
	return nil
}

// GCExpiredPendingProdSecrets garbage-collects all expired unmounted staging secrets
// (`app-secrets-*-pending-*`) in the prod namespace and returns the count deleted.
func (c *Client) GCExpiredPendingProdSecrets(ctx context.Context, now time.Time) (int, error) {
	if now.IsZero() {
		now = c.now()
	}
	list, err := c.kube.CoreV1().Secrets(NamespaceProd).List(ctx, metav1.ListOptions{
		LabelSelector: LabelPendingApproval,
	})
	if err != nil {
		return 0, fmt.Errorf("k8s-deployer: list pending prod secrets: %w", err)
	}
	deleted := 0
	for i := range list.Items {
		sec := &list.Items[i]
		if sec.Labels[LabelPendingApproval] == "" {
			continue
		}
		rawExp := sec.Annotations[AnnotationExpiresAt]
		if rawExp == "" {
			continue
		}
		expTime, parseErr := time.Parse(time.RFC3339, rawExp)
		if parseErr != nil {
			continue
		}
		if !now.Before(expTime) {
			if err := c.kube.CoreV1().Secrets(NamespaceProd).Delete(ctx, sec.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
				return deleted, fmt.Errorf("k8s-deployer: gc expired secret %s: %w", sec.Name, err)
			}
			deleted++
		}
	}
	return deleted, nil
}

// ListAppSecretFingerprints returns ONLY key names, SHA-256 prefixes, and audit metadata
// for `<namespace>/app-secrets-<repo>` — NEVER plaintext secret values.
func (c *Client) ListAppSecretFingerprints(ctx context.Context, namespace, repo string) ([]SecretFingerprint, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	secretName := AppSecretName(repo)
	sec, err := c.kube.CoreV1().Secrets(namespace).Get(ctx, secretName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("k8s-deployer: list secret fingerprints %s/%s: %w", namespace, secretName, err)
	}
	return buildSecretFingerprints(sec), nil
}

func buildSecretFingerprints(sec *corev1.Secret) []SecretFingerprint {
	meta := parseSecretMetadata(sec.Annotations)
	keys := make([]string, 0, len(sec.Data))
	for k := range sec.Data {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fps := make([]SecretFingerprint, 0, len(keys))
	for _, k := range keys {
		m := meta[k]
		fps = append(fps, SecretFingerprint{
			Key:          k,
			SHA256Prefix: ComputeSecretSHA256Prefix(sec.Data[k]),
			UpdatedAt:    m.UpdatedAt,
			UpdatedBy:    m.UpdatedBy,
		})
	}
	return fps
}

func parseSecretMetadata(annotations map[string]string) map[string]secretKeyMeta {
	out := map[string]secretKeyMeta{}
	if annotations == nil {
		return out
	}
	raw := annotations[AnnotationSecretMetadata]
	if raw == "" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	return out
}

func writeSecretMetadata(annotations map[string]string, meta map[string]secretKeyMeta) {
	if len(meta) == 0 {
		delete(annotations, AnnotationSecretMetadata)
		return
	}
	b, err := json.Marshal(meta)
	if err == nil {
		annotations[AnnotationSecretMetadata] = string(b)
	}
}

// UpsertAppConfig creates or updates non-secret runtime configuration in
// `<namespace>/app-config-<repo>`.
func (c *Client) UpsertAppConfig(ctx context.Context, namespace, repo string, data map[string]string) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	if strings.TrimSpace(repo) == "" {
		return fmt.Errorf("%w: repo is required", ErrInvalidSpec)
	}
	cmName := AppConfigName(repo)
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: namespace,
			Labels: map[string]string{
				LabelRepo:      sanitizeK8sName(repo),
				LabelEnv:       namespace,
				LabelManagedBy: ManagedByValue,
			},
		},
		Data: cloneStringMap(data),
	}
	existing, err := c.kube.CoreV1().ConfigMaps(namespace).Get(ctx, cmName, metav1.GetOptions{})
	if err == nil {
		cm.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.CoreV1().ConfigMaps(namespace).Update(ctx, cm, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().ConfigMaps(namespace).Create(ctx, cm, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: upsert app config %s/%s: %w", namespace, cmName, err)
	}
	return nil
}

// GetAppConfig reads non-secret runtime configuration from `<namespace>/app-config-<repo>`.
func (c *Client) GetAppConfig(ctx context.Context, namespace, repo string) (map[string]string, error) {
	if strings.TrimSpace(namespace) == "" {
		return nil, fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	cmName := AppConfigName(repo)
	cm, err := c.kube.CoreV1().ConfigMaps(namespace).Get(ctx, cmName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return map[string]string{}, nil
		}
		return nil, fmt.Errorf("k8s-deployer: get app config %s/%s: %w", namespace, cmName, err)
	}
	if cm.Data == nil {
		return map[string]string{}, nil
	}
	return cloneStringMap(cm.Data), nil
}

// DeleteRepoWorkloads deletes Deployments, Services, HTTPRoute, AppConfig, and AppSecrets
// associated with repo in namespace.
func (c *Client) DeleteRepoWorkloads(ctx context.Context, namespace, repo string) error {
	if strings.TrimSpace(namespace) == "" {
		return fmt.Errorf("%w: namespace is required", ErrInvalidNamespace)
	}
	base := sanitizeK8sName(repo)
	if base == "" {
		return fmt.Errorf("%w: repo is required", ErrInvalidSpec)
	}

	for _, depName := range []string{base, base + "-canary"} {
		if err := c.kube.AppsV1().Deployments(namespace).Delete(ctx, depName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("k8s-deployer: delete deployment %s/%s: %w", namespace, depName, err)
		}
	}
	for _, svcName := range []string{base, base + "-stable", base + "-canary"} {
		if err := c.kube.CoreV1().Services(namespace).Delete(ctx, svcName, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("k8s-deployer: delete service %s/%s: %w", namespace, svcName, err)
		}
	}
	if c.gw != nil {
		if err := c.gw.GatewayV1().HTTPRoutes(namespace).Delete(ctx, RouteName(repo), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("k8s-deployer: delete httproute %s/%s: %w", namespace, RouteName(repo), err)
		}
	}
	if err := c.kube.CoreV1().ConfigMaps(namespace).Delete(ctx, AppConfigName(repo), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("k8s-deployer: delete configmap %s/%s: %w", namespace, AppConfigName(repo), err)
	}
	if err := c.kube.CoreV1().Secrets(namespace).Delete(ctx, AppSecretName(repo), metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("k8s-deployer: delete secret %s/%s: %w", namespace, AppSecretName(repo), err)
	}
	return nil
}

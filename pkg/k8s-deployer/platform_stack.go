package k8sdeployer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"strings"

	"github.com/discover-aiops/aiops/pkg/events"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

// PlatformProfile distinguishes single-replica SQLite/1-node NATS (--profile=lite)
// from HA multi-replica PostgreSQL+pgvector/3-node NATS (--profile=ha).
type PlatformProfile string

const (
	ProfileLite PlatformProfile = "lite"
	ProfileHA   PlatformProfile = "ha"
)

// Default pinned multi-arch OCI images for platform infrastructure (zero Helm).
const (
	DefaultTraefikImage       = "traefik:v3.3"
	DefaultGiteaImage         = "gitea/gitea:1.23"
	DefaultActRunnerImage     = "gitea/act_runner:0.2.11"
	DefaultOpenVSCodeImage    = "gitpod/openvscode-server:1.96.2"
	DefaultWorkspaceSyncImage = "alpine/git:2.47.2"
	DefaultTelepresenceImage  = "ghcr.io/telepresenceio/tel2:2.21.1"
)

// PlatformStackConfig parameterizes pure-Go bootstrap of the entire platform stack.
type PlatformStackConfig struct {
	BaseDomain         string          `json:"base_domain"`
	Profile            PlatformProfile `json:"profile"`
	StorageClass       string          `json:"storage_class,omitempty"`
	TraefikImage       string          `json:"traefik_image,omitempty"`
	GiteaImage         string          `json:"gitea_image,omitempty"`
	ActRunnerImage     string          `json:"act_runner_image,omitempty"`
	OpenVSCodeImage    string          `json:"openvscode_image,omitempty"`
	WorkspaceSyncImage string          `json:"workspace_sync_image,omitempty"`
	TelepresenceImage  string          `json:"telepresence_image,omitempty"`
	NATSURL            string          `json:"nats_url,omitempty"`
	EnableTelepresence bool            `json:"enable_telepresence"`
}

func (cfg PlatformStackConfig) withDefaults() PlatformStackConfig {
	out := cfg
	out.BaseDomain = normalizeDomain(out.BaseDomain)
	if out.Profile == "" {
		out.Profile = ProfileLite
	}
	if out.TraefikImage == "" {
		out.TraefikImage = DefaultTraefikImage
	}
	if out.GiteaImage == "" {
		out.GiteaImage = DefaultGiteaImage
	}
	if out.ActRunnerImage == "" {
		out.ActRunnerImage = DefaultActRunnerImage
	}
	if out.OpenVSCodeImage == "" {
		out.OpenVSCodeImage = DefaultOpenVSCodeImage
	}
	if out.WorkspaceSyncImage == "" {
		out.WorkspaceSyncImage = DefaultWorkspaceSyncImage
	}
	if out.TelepresenceImage == "" {
		out.TelepresenceImage = DefaultTelepresenceImage
	}
	if out.NATSURL == "" {
		out.NATSURL = "nats://nats.messaging.svc.cluster.local:4222"
	}
	return out
}

// CosignKeyPair holds a pure-Go ECDSA P-256 signing keypair for the Gitea/AIOps secret split.
type CosignKeyPair struct {
	PrivateKeyPEM []byte
	PublicKeyPEM  []byte
}

// PlatformStackReport summarizes resources created/reconciled by ApplyPlatformStack.
type PlatformStackReport struct {
	Domain             string   `json:"domain"`
	Profile            string   `json:"profile"`
	Namespaces         []string `json:"namespaces"`
	CosignPublicKeyPEM []byte   `json:"-"`
	RootCASHA256       string   `json:"root_ca_sha256"`
}

// PlatformNamespaces returns all canonical namespaces required by the AIOps platform.
func PlatformNamespaces() []string {
	return []string{
		NamespaceAIOps,
		NamespaceDev,
		NamespaceStage,
		NamespaceProd,
		NamespaceGitea,
		NamespaceTraefik,
		NamespaceObservability,
		NamespaceMessaging,
		NamespaceStorage,
		NamespaceAmbassador,
	}
}

// BuildNamespace builds a labeled Kubernetes Namespace object.
func BuildNamespace(name string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				LabelNamespaceMetadata: name,
				LabelManagedBy:         ManagedByValue,
			},
		},
	}
}

// GenerateCosignKeyPair generates a pure-Go ECDSA P-256 keypair for Cosign signing
// (private key stored ONLY in gitea/cosign-priv-key, public key ONLY in aiops/cosign-pub-key).
func GenerateCosignKeyPair() (*CosignKeyPair, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: generate cosign keypair: %w", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: marshal cosign private key: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: marshal cosign public key: %w", err)
	}
	return &CosignKeyPair{
		PrivateKeyPEM: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER}),
		PublicKeyPEM:  pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}),
	}, nil
}

// BuildCosignPrivKeySecret builds `gitea/cosign-priv-key` (strictly isolated to gitea ns).
func BuildCosignPrivKeySecret(kp *CosignKeyPair) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretCosignPrivKey,
			Namespace: NamespaceGitea,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"cosign.key": append([]byte(nil), kp.PrivateKeyPEM...),
			"cosign.pub": append([]byte(nil), kp.PublicKeyPEM...),
		},
	}
}

// BuildCosignPubKeySecret builds `aiops/cosign-pub-key` (public key ONLY — NEVER private key!).
func BuildCosignPubKeySecret(kp *CosignKeyPair) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretCosignPubKey,
			Namespace: NamespaceAIOps,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"cosign.pub": append([]byte(nil), kp.PublicKeyPEM...),
		},
	}
}

// BuildTraefikDeployment builds the Traefik v3 Gateway API controller Deployment (zero Helm).
func BuildTraefikDeployment(cfg PlatformStackConfig) *appsv1.Deployment {
	cfg = cfg.withDefaults()
	replicas := int32(1)
	if cfg.Profile == ProfileHA {
		replicas = 2
	}
	labels := map[string]string{
		LabelAppName:   "traefik",
		LabelManagedBy: ManagedByValue,
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "traefik",
			Namespace: NamespaceTraefik,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{LabelAppName: "traefik"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "traefik",
							Image: cfg.TraefikImage,
							Args: []string{
								"--providers.kubernetesgateway=true",
								"--providers.kubernetesgateway.experimentalchannel=false",
								"--entrypoints.web.address=:80",
								"--entrypoints.websecure.address=:443",
								"--metrics.prometheus=true",
								"--metrics.prometheus.addrouterslabels=true",
							},
							Ports: []corev1.ContainerPort{
								{Name: "web", ContainerPort: 80},
								{Name: "websecure", ContainerPort: 443},
								{Name: "metrics", ContainerPort: 8082},
							},
						},
					},
				},
			},
		},
	}
}

// BuildTraefikService builds the LoadBalancer Service for Traefik v3.
func BuildTraefikService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "traefik",
			Namespace: NamespaceTraefik,
			Labels: map[string]string{
				LabelAppName:   "traefik",
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeLoadBalancer,
			Selector: map[string]string{LabelAppName: "traefik"},
			Ports: []corev1.ServicePort{
				{Name: "web", Port: 80, TargetPort: intstr.FromInt32(80)},
				{Name: "websecure", Port: 443, TargetPort: intstr.FromInt32(443)},
			},
		},
	}
}

// BuildGiteaPVC builds the Day-1 sized 10Gi RWO PVC for Gitea (B-04 local-path AllowVolumeExpansion=false).
func BuildGiteaPVC(storageClass string) *corev1.PersistentVolumeClaim {
	return buildRWOPVC("gitea-data", NamespaceGitea, "10Gi", storageClass)
}

// BuildGiteaDeployment builds Gitea with INSTALL_LOCK=true, OCI package registry enabled,
// dynamic AIOPS_BASE_DOMAIN, and mounted aiops-root-ca-pub.
func BuildGiteaDeployment(cfg PlatformStackConfig) *appsv1.Deployment {
	cfg = cfg.withDefaults()
	replicas := int32(1)
	labels := map[string]string{
		LabelAppName:   "gitea",
		LabelManagedBy: ManagedByValue,
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gitea",
			Namespace: NamespaceGitea,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{LabelAppName: "gitea"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "gitea",
							Image: cfg.GiteaImage,
							Ports: []corev1.ContainerPort{
								{Name: "http", ContainerPort: 3000},
							},
							Env: []corev1.EnvVar{
								{Name: "AIOPS_BASE_DOMAIN", Value: cfg.BaseDomain},
								{Name: "GITEA__security__INSTALL_LOCK", Value: "true"},
								{Name: "GITEA__server__DOMAIN", Value: "gitea." + cfg.BaseDomain},
								{Name: "GITEA__server__ROOT_URL", Value: "https://gitea." + cfg.BaseDomain + "/"},
								{Name: "GITEA__packages__ENABLED", Value: "true"},
								{Name: "GITEA__actions__ENABLED", Value: "true"},
								{Name: "SSL_CERT_FILE", Value: "/etc/ssl/aiops/ca.crt"},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "data", MountPath: "/data"},
								{Name: "root-ca", MountPath: "/etc/ssl/aiops", ReadOnly: true},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "data",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "gitea-data"},
							},
						},
						rootCAVolume(),
					},
				},
			},
		},
	}
}

// BuildGiteaService builds the ClusterIP Service for Gitea.
func BuildGiteaService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gitea",
			Namespace: NamespaceGitea,
			Labels: map[string]string{
				LabelAppName:   "gitea",
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{LabelAppName: "gitea"},
			Ports: []corev1.ServicePort{
				{Name: "http", Port: 3000, TargetPort: intstr.FromInt32(3000)},
			},
		},
	}
}

// BuildActRunnerDeployment builds the host-mode act_runner Deployment in gitea ns under
// act-runner-builder-sa (spawns ephemeral Kaniko jobs — zero Docker socket / zero DinD!).
func BuildActRunnerDeployment(cfg PlatformStackConfig) *appsv1.Deployment {
	cfg = cfg.withDefaults()
	replicas := int32(1)
	labels := map[string]string{
		LabelAppName:   "act-runner",
		LabelManagedBy: ManagedByValue,
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "act-runner",
			Namespace: NamespaceGitea,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{LabelAppName: "act-runner"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName: SAActRunner,
					Containers: []corev1.Container{
						{
							Name:  "act-runner",
							Image: cfg.ActRunnerImage,
							Env: []corev1.EnvVar{
								{Name: "GITEA_INSTANCE_URL", Value: "https://gitea." + cfg.BaseDomain},
								{Name: "GITEA_RUNNER_LABELS", Value: "ubuntu-latest:host,aiops-kaniko:host"},
								{Name: "AIOPS_KANIKO_CACHE_REPO", Value: fmt.Sprintf("gitea.%s/aiops-cache/kaniko", cfg.BaseDomain)},
								{Name: "SSL_CERT_FILE", Value: "/etc/ssl/aiops/ca.crt"},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "root-ca", MountPath: "/etc/ssl/aiops", ReadOnly: true},
							},
						},
					},
					Volumes: []corev1.Volume{rootCAVolume()},
				},
			},
		},
	}
}

// BuildOpenVSCodePVC builds the shared /home/workspace PVC for openvscode-server & workspace-sync.
func BuildOpenVSCodePVC(storageClass string) *corev1.PersistentVolumeClaim {
	return buildRWOPVC("openvscode-workspace", NamespaceAIOps, "5Gi", storageClass)
}

// BuildOpenVSCodeDeployment builds Dark Mode openvscode-server paired with the workspace-sync
// sidecar (subscribing to `aiops.events.repos.>` on `AIOPS_EVENTS`). Runs under `aiops-code-sa`
// with `automountServiceAccountToken: false` (ZERO K8s RBAC!).
func BuildOpenVSCodeDeployment(cfg PlatformStackConfig) *appsv1.Deployment {
	cfg = cfg.withDefaults()
	replicas := int32(1)
	automountFalse := false
	labels := map[string]string{
		LabelAppName:   "openvscode-server",
		LabelManagedBy: ManagedByValue,
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "openvscode-server",
			Namespace: NamespaceAIOps,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{LabelAppName: "openvscode-server"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
					Annotations: map[string]string{
						"aiops.io/csp-frame-ancestors": fmt.Sprintf("frame-ancestors 'self' https://ui.%s", cfg.BaseDomain),
					},
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:           SACode,
					AutomountServiceAccountToken: &automountFalse,
					Containers: []corev1.Container{
						{
							Name:  "openvscode-server",
							Image: cfg.OpenVSCodeImage,
							Args:  []string{"--without-connection-token", "--host=0.0.0.0", "--port=3000"},
							Ports: []corev1.ContainerPort{
								{Name: "http", ContainerPort: 3000},
							},
							Env: []corev1.EnvVar{
								{Name: "AIOPS_BASE_DOMAIN", Value: cfg.BaseDomain},
								{Name: "OPENVSCODE_SERVER_THEME", Value: "Default Dark Modern"},
								{Name: "GIT_SSL_CAINFO", Value: "/etc/ssl/aiops/ca.crt"},
								{Name: "NODE_EXTRA_CA_CERTS", Value: "/etc/ssl/aiops/ca.crt"},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "workspace", MountPath: "/home/workspace"},
								{Name: "root-ca", MountPath: "/etc/ssl/aiops", ReadOnly: true},
							},
						},
						{
							Name:  "workspace-sync",
							Image: cfg.WorkspaceSyncImage,
							Env: []corev1.EnvVar{
								{Name: "NATS_URL", Value: cfg.NATSURL},
								{Name: "NATS_STREAM", Value: events.StreamEvents},
								{Name: "NATS_SUBJECT_FILTER", Value: events.WorkspaceSyncFilter},
								{Name: "NATS_KV_BUCKET", Value: events.BucketWorkspaceSync},
								{Name: "GITEA_BASE_URL", Value: "https://gitea." + cfg.BaseDomain},
								{Name: "WORKSPACE_DIR", Value: "/home/workspace"},
								{Name: "GIT_SSL_CAINFO", Value: "/etc/ssl/aiops/ca.crt"},
								{Name: "DIRTY_TREE_SAFE", Value: "true"},
							},
							VolumeMounts: []corev1.VolumeMount{
								{Name: "workspace", MountPath: "/home/workspace"},
								{Name: "root-ca", MountPath: "/etc/ssl/aiops", ReadOnly: true},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "workspace",
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "openvscode-workspace"},
							},
						},
						rootCAVolume(),
					},
				},
			},
		},
	}
}

// BuildOpenVSCodeService builds the ClusterIP Service for openvscode-server.
func BuildOpenVSCodeService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "openvscode-server",
			Namespace: NamespaceAIOps,
			Labels: map[string]string{
				LabelAppName:   "openvscode-server",
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{LabelAppName: "openvscode-server"},
			Ports: []corev1.ServicePort{
				{Name: "http", Port: 3000, TargetPort: intstr.FromInt32(3000)},
			},
		},
	}
}

// BuildTelepresenceTrafficManagerDeployment builds the OSS Telepresence Traffic Manager
// strictly scoped to non-prod namespaces (`dev,stage,aiops` — NEVER `prod`!).
func BuildTelepresenceTrafficManagerDeployment(cfg PlatformStackConfig) *appsv1.Deployment {
	cfg = cfg.withDefaults()
	replicas := int32(1)
	labels := map[string]string{
		LabelAppName:   "traffic-manager",
		LabelManagedBy: ManagedByValue,
	}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "traffic-manager",
			Namespace: NamespaceAmbassador,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{LabelAppName: "traffic-manager"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName: SATelepresence,
					Containers: []corev1.Container{
						{
							Name:  "traffic-manager",
							Image: cfg.TelepresenceImage,
							Ports: []corev1.ContainerPort{
								{Name: "api", ContainerPort: 8081},
								{Name: "agent", ContainerPort: 8443},
							},
							Env: []corev1.EnvVar{
								{Name: "MANAGED_NAMESPACES", Value: strings.Join([]string{NamespaceDev, NamespaceStage, NamespaceAIOps}, ",")},
								{Name: "EXCLUDED_NAMESPACES", Value: NamespaceProd},
							},
						},
					},
				},
			},
		},
	}
}

// BuildTelepresenceTrafficManagerService builds the ClusterIP Service for Traffic Manager.
func BuildTelepresenceTrafficManagerService() *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "traffic-manager",
			Namespace: NamespaceAmbassador,
			Labels: map[string]string{
				LabelAppName:   "traffic-manager",
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: map[string]string{LabelAppName: "traffic-manager"},
			Ports: []corev1.ServicePort{
				{Name: "api", Port: 8081, TargetPort: intstr.FromInt32(8081)},
				{Name: "agent", Port: 8443, TargetPort: intstr.FromInt32(8443)},
			},
		},
	}
}

// ApplyPlatformStack performs a pure-Go idempotent apply of the entire platform stack
// (ZERO Helm, ZERO os/exec): namespaces, 5+2 RBAC, TLS CA + Multi-SAN cert, Cosign split
// secrets, Traefik v3 + Gateway API, Gitea, host-mode act_runner, Dark Mode openvscode-server
// + workspace-sync, OSS Telepresence (non-prod only), and platform host HTTPRoutes.
func (c *Client) ApplyPlatformStack(ctx context.Context, cfg PlatformStackConfig) (*PlatformStackReport, error) {
	cfg = cfg.withDefaults()

	// 1. Namespaces
	namespaces := PlatformNamespaces()
	for _, nsName := range namespaces {
		ns := BuildNamespace(nsName)
		if _, err := c.kube.CoreV1().Namespaces().Get(ctx, nsName, metav1.GetOptions{}); err != nil {
			if apierrors.IsNotFound(err) {
				if _, err := c.kube.CoreV1().Namespaces().Create(ctx, ns, metav1.CreateOptions{}); err != nil {
					return nil, fmt.Errorf("k8s-deployer: create namespace %s: %w", nsName, err)
				}
			} else {
				return nil, fmt.Errorf("k8s-deployer: get namespace %s: %w", nsName, err)
			}
		}
	}

	// 2. 5+2 Least-Privilege RBAC
	if _, err := c.ApplyPlatformRBAC(ctx); err != nil {
		return nil, err
	}

	// 3. TLS CA + Multi-SAN wildcard cert
	tlsBundle, err := GenerateTLSBundle(cfg.BaseDomain, c.now())
	if err != nil {
		return nil, err
	}
	if err := c.ApplyTLSBundle(ctx, tlsBundle); err != nil {
		return nil, err
	}

	// 4. Cosign Keypair Secret Split (gitea/cosign-priv-key vs aiops/cosign-pub-key)
	cosignKP, err := GenerateCosignKeyPair()
	if err != nil {
		return nil, err
	}
	if err := c.upsertSecret(ctx, BuildCosignPrivKeySecret(cosignKP)); err != nil {
		return nil, err
	}
	if err := c.upsertSecret(ctx, BuildCosignPubKeySecret(cosignKP)); err != nil {
		return nil, err
	}

	// 5. Traefik v3 + Gateway API
	if err := c.upsertDeployment(ctx, BuildTraefikDeployment(cfg)); err != nil {
		return nil, err
	}
	if err := c.upsertRawService(ctx, BuildTraefikService()); err != nil {
		return nil, err
	}
	if c.gw != nil {
		if err := c.ApplyGatewayClass(ctx, BuildTraefikGatewayClass()); err != nil {
			return nil, err
		}
		if err := c.ApplyGateway(ctx, BuildPlatformGateway(cfg.BaseDomain)); err != nil {
			return nil, err
		}
	}

	// 6. Gitea + host-mode act_runner
	if err := c.ensurePVC(ctx, BuildGiteaPVC(cfg.StorageClass)); err != nil {
		return nil, err
	}
	if err := c.upsertDeployment(ctx, BuildGiteaDeployment(cfg)); err != nil {
		return nil, err
	}
	if err := c.upsertRawService(ctx, BuildGiteaService()); err != nil {
		return nil, err
	}
	if err := c.upsertDeployment(ctx, BuildActRunnerDeployment(cfg)); err != nil {
		return nil, err
	}

	// 7. Dark Mode openvscode-server + workspace-sync sidecar
	if err := c.ensurePVC(ctx, BuildOpenVSCodePVC(cfg.StorageClass)); err != nil {
		return nil, err
	}
	if err := c.upsertDeployment(ctx, BuildOpenVSCodeDeployment(cfg)); err != nil {
		return nil, err
	}
	if err := c.upsertRawService(ctx, BuildOpenVSCodeService()); err != nil {
		return nil, err
	}

	// 8. OSS Telepresence (non-prod only)
	if cfg.EnableTelepresence {
		if err := c.upsertDeployment(ctx, BuildTelepresenceTrafficManagerDeployment(cfg)); err != nil {
			return nil, err
		}
		if err := c.upsertRawService(ctx, BuildTelepresenceTrafficManagerService()); err != nil {
			return nil, err
		}
	}

	// 9. Platform Host HTTPRoutes (gitea, ui, code, grafana)
	if c.gw != nil {
		platformRoutes := []*struct {
			name, ns, host, svc string
			port                int32
		}{
			{"route-gitea", NamespaceGitea, "gitea." + cfg.BaseDomain, "gitea", 3000},
			{"route-ui-dashboard", NamespaceAIOps, "ui." + cfg.BaseDomain, "ui-dashboard", 8084},
			{"route-openvscode", NamespaceAIOps, "code." + cfg.BaseDomain, "openvscode-server", 3000},
			{"route-grafana", NamespaceObservability, "grafana." + cfg.BaseDomain, "grafana", 3000},
		}
		for _, r := range platformRoutes {
			if err := c.ApplyHTTPRoute(ctx, BuildPlatformHostHTTPRoute(r.name, r.ns, r.host, r.svc, r.port)); err != nil {
				return nil, err
			}
		}
	}

	return &PlatformStackReport{
		Domain:             cfg.BaseDomain,
		Profile:            string(cfg.Profile),
		Namespaces:         namespaces,
		CosignPublicKeyPEM: cosignKP.PublicKeyPEM,
		RootCASHA256:       tlsBundle.RootCA.SHA256,
	}, nil
}

func buildRWOPVC(name, namespace, size, storageClass string) *corev1.PersistentVolumeClaim {
	spec := corev1.PersistentVolumeClaimSpec{
		AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
		Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceStorage: resource.MustParse(size),
			},
		},
	}
	if strings.TrimSpace(storageClass) != "" {
		sc := strings.TrimSpace(storageClass)
		spec.StorageClassName = &sc
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: spec,
	}
}

func rootCAVolume() corev1.Volume {
	return corev1.Volume{
		Name: "root-ca",
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: ConfigMapRootCAPub},
			},
		},
	}
}

func (c *Client) upsertDeployment(ctx context.Context, dep *appsv1.Deployment) error {
	existing, err := c.kube.AppsV1().Deployments(dep.Namespace).Get(ctx, dep.Name, metav1.GetOptions{})
	if err == nil {
		dep.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.AppsV1().Deployments(dep.Namespace).Update(ctx, dep, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.AppsV1().Deployments(dep.Namespace).Create(ctx, dep, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply deployment %s/%s: %w", dep.Namespace, dep.Name, err)
	}
	return nil
}

func (c *Client) upsertRawService(ctx context.Context, svc *corev1.Service) error {
	existing, err := c.kube.CoreV1().Services(svc.Namespace).Get(ctx, svc.Name, metav1.GetOptions{})
	if err == nil {
		svc.ResourceVersion = existing.ResourceVersion
		svc.Spec.ClusterIP = existing.Spec.ClusterIP
		_, err = c.kube.CoreV1().Services(svc.Namespace).Update(ctx, svc, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().Services(svc.Namespace).Create(ctx, svc, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: apply service %s/%s: %w", svc.Namespace, svc.Name, err)
	}
	return nil
}

func (c *Client) ensurePVC(ctx context.Context, pvc *corev1.PersistentVolumeClaim) error {
	_, err := c.kube.CoreV1().PersistentVolumeClaims(pvc.Namespace).Get(ctx, pvc.Name, metav1.GetOptions{})
	if err == nil {
		return nil // PVCs are immutable in size on local-path (AllowVolumeExpansion=false)
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("k8s-deployer: get pvc %s/%s: %w", pvc.Namespace, pvc.Name, err)
	}
	if _, err := c.kube.CoreV1().PersistentVolumeClaims(pvc.Namespace).Create(ctx, pvc, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("k8s-deployer: create pvc %s/%s: %w", pvc.Namespace, pvc.Name, err)
	}
	return nil
}

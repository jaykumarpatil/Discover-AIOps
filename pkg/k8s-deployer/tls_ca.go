package k8sdeployer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Canonical TLS secret/configmap names and CoreDNS markers.
const (
	SecretRootCA       = "aiops-root-ca"
	ConfigMapRootCAPub = "aiops-root-ca-pub"
	SecretWildcardTLS  = "aiops-wildcard-tls"
	CoreDNSNamespace   = "kube-system"
	CoreDNSConfigMap   = "coredns"
	CoreDNSBeginMarker = "# BEGIN AIOPS-DOMAIN"
	CoreDNSEndMarker   = "# END AIOPS-DOMAIN"

	RootCAValidityYears = 10
	LeafCertValidityDay = 365
)

// TLSKeyPair holds PEM-encoded X.509 certificate and ECDSA P-256 private key bytes.
type TLSKeyPair struct {
	CertPEM   []byte    `json:"-"`
	KeyPEM    []byte    `json:"-"`
	NotBefore time.Time `json:"not_before"`
	NotAfter  time.Time `json:"not_after"`
	DNSNames  []string  `json:"dns_names,omitempty"`
	SHA256    string    `json:"sha256"`
}

// TLSBundle bundles the Root CA and Multi-SAN leaf certificate for a domain.
type TLSBundle struct {
	Domain string      `json:"domain"`
	RootCA *TLSKeyPair `json:"root_ca"`
	Leaf   *TLSKeyPair `json:"leaf"`
}

// RegistryPreflightResult reports the outcome of the B-07 Kind containerd image pull probe.
type RegistryPreflightResult struct {
	Domain       string `json:"domain"`
	Image        string `json:"image"`
	PodName      string `json:"pod_name"`
	Namespace    string `json:"namespace"`
	Success      bool   `json:"success"`
	FailureCause string `json:"failure_cause,omitempty"`
	Remediation  string `json:"remediation,omitempty"`
}

// MultiSANDNSNames returns the exact dynamic SAN list required for --domain=<domain> (01 §3.3).
func MultiSANDNSNames(domain string) []string {
	d := normalizeDomain(domain)
	return []string{
		"*." + d,
		"gitea." + d,
		"ui." + d,
		"code." + d,
		"grafana." + d,
		"dev." + d,
		"stage." + d,
		"prod." + d,
		"*.dev." + d,
		"*.stage." + d,
		"*.prod." + d,
	}
}

func normalizeDomain(domain string) string {
	d := strings.TrimSpace(strings.TrimSuffix(strings.ToLower(domain), "."))
	if d == "" {
		return DefaultBaseDomain
	}
	return d
}

// GenerateRootCA creates a pure-Go self-signed ECDSA P-256 10-year Root CA certificate.
func GenerateRootCA(domain string, now time.Time) (*TLSKeyPair, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	d := normalizeDomain(domain)

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: generate root CA key: %w", err)
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}

	notBefore := now.Add(-5 * time.Minute).UTC()
	notAfter := now.AddDate(RootCAValidityYears, 0, 0).UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "AIOps Platform Root CA (" + d + ")",
			Organization: []string{"Discover AIOps Platform"},
		},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: create root CA cert: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: marshal root CA key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	return &TLSKeyPair{
		CertPEM:   certPEM,
		KeyPEM:    keyPEM,
		NotBefore: notBefore,
		NotAfter:  notAfter,
		SHA256:    CertSHA256(certPEM),
	}, nil
}

// GenerateLeafCert creates a pure-Go ECDSA P-256 365-day Multi-SAN leaf certificate signed by ca.
func GenerateLeafCert(ca *TLSKeyPair, domain string, now time.Time) (*TLSKeyPair, error) {
	if ca == nil || len(ca.CertPEM) == 0 || len(ca.KeyPEM) == 0 {
		return nil, fmt.Errorf("%w: root CA keypair is required", ErrInvalidSpec)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	d := normalizeDomain(domain)

	caCert, caKey, err := parseKeyPair(ca.CertPEM, ca.KeyPEM)
	if err != nil {
		return nil, err
	}

	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: generate leaf key: %w", err)
	}
	serial, err := randomSerialNumber()
	if err != nil {
		return nil, err
	}

	sans := MultiSANDNSNames(d)
	notBefore := now.Add(-5 * time.Minute).UTC()
	notAfter := now.AddDate(0, 0, LeafCertValidityDay).UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "*." + d,
			Organization: []string{"Discover AIOps Platform"},
		},
		DNSNames:              sans,
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &leafKey.PublicKey, caKey)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: create leaf cert: %w", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyDER, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: marshal leaf key: %w", err)
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	return &TLSKeyPair{
		CertPEM:   certPEM,
		KeyPEM:    keyPEM,
		NotBefore: notBefore,
		NotAfter:  notAfter,
		DNSNames:  sans,
		SHA256:    CertSHA256(certPEM),
	}, nil
}

// GenerateTLSBundle generates both the 10-year Root CA and 365-day Multi-SAN leaf cert.
func GenerateTLSBundle(domain string, now time.Time) (*TLSBundle, error) {
	d := normalizeDomain(domain)
	ca, err := GenerateRootCA(d, now)
	if err != nil {
		return nil, err
	}
	leaf, err := GenerateLeafCert(ca, d, now)
	if err != nil {
		return nil, err
	}
	return &TLSBundle{Domain: d, RootCA: ca, Leaf: leaf}, nil
}

// VerifyCertChain validates leafCertPEM against caCertPEM for dnsName at time at.
func VerifyCertChain(caCertPEM, leafCertPEM []byte, dnsName string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caCertPEM) {
		return errors.New("k8s-deployer: invalid CA certificate PEM")
	}
	leafCert, err := parseCertPEM(leafCertPEM)
	if err != nil {
		return err
	}
	_, err = leafCert.Verify(x509.VerifyOptions{
		DNSName:     dnsName,
		Roots:       roots,
		CurrentTime: at,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	})
	if err != nil {
		return fmt.Errorf("k8s-deployer: verify cert chain for %s: %w", dnsName, err)
	}
	return nil
}

// CertExpiryDays returns remaining days until certificate expiration relative to now.
func CertExpiryDays(certPEM []byte, now time.Time) (float64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return 0, err
	}
	return cert.NotAfter.Sub(now).Hours() / 24.0, nil
}

// CertSHA256 returns the hex-encoded SHA-256 checksum of certPEM.
func CertSHA256(certPEM []byte) string {
	sum := sha256.Sum256(certPEM)
	return hex.EncodeToString(sum[:])
}

// BuildRootCASecret builds the `aiops/aiops-root-ca` Secret holding the Root CA cert & key.
func BuildRootCASecret(ca *TLSKeyPair) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretRootCA,
			Namespace: NamespaceAIOps,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
			Annotations: map[string]string{
				"aiops.io/cert-sha256": ca.SHA256,
			},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       append([]byte(nil), ca.CertPEM...),
			corev1.TLSPrivateKeyKey: append([]byte(nil), ca.KeyPEM...),
			"ca.crt":                append([]byte(nil), ca.CertPEM...),
		},
	}
}

// BuildRootCAPubConfigMap builds a public-cert-only `aiops-root-ca-pub` ConfigMap for namespace.
func BuildRootCAPubConfigMap(namespace string, caCertPEM []byte) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      ConfigMapRootCAPub,
			Namespace: namespace,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
			Annotations: map[string]string{
				"aiops.io/cert-sha256": CertSHA256(caCertPEM),
			},
		},
		Data: map[string]string{
			"ca.crt": string(caCertPEM),
		},
	}
}

// BuildWildcardTLSSecret builds `traefik/aiops-wildcard-tls` (Gateway API TLS Secret in traefik ns).
func BuildWildcardTLSSecret(leaf *TLSKeyPair) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      SecretWildcardTLS,
			Namespace: NamespaceTraefik,
			Labels: map[string]string{
				LabelManagedBy: ManagedByValue,
			},
			Annotations: map[string]string{
				"aiops.io/cert-sha256": leaf.SHA256,
			},
		},
		Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       append([]byte(nil), leaf.CertPEM...),
			corev1.TLSPrivateKeyKey: append([]byte(nil), leaf.KeyPEM...),
		},
	}
}

// RootCAPubMirrorNamespaces are the namespaces that receive the public-cert-only aiops-root-ca-pub ConfigMap.
func RootCAPubMirrorNamespaces() []string {
	return []string{
		NamespaceAIOps,
		NamespaceGitea,
		NamespaceDev,
		NamespaceStage,
		NamespaceProd,
		NamespaceObservability,
	}
}

// ApplyTLSBundle persists the Root CA Secret in aiops, mirrors aiops-root-ca-pub across all
// platform namespaces, and writes traefik/aiops-wildcard-tls.
func (c *Client) ApplyTLSBundle(ctx context.Context, bundle *TLSBundle) error {
	if bundle == nil || bundle.RootCA == nil || bundle.Leaf == nil {
		return fmt.Errorf("%w: incomplete TLSBundle", ErrInvalidSpec)
	}
	if err := c.upsertSecret(ctx, BuildRootCASecret(bundle.RootCA)); err != nil {
		return err
	}
	for _, ns := range RootCAPubMirrorNamespaces() {
		if err := c.upsertConfigMap(ctx, BuildRootCAPubConfigMap(ns, bundle.RootCA.CertPEM)); err != nil {
			return err
		}
	}
	return c.upsertSecret(ctx, BuildWildcardTLSSecret(bundle.Leaf))
}

// RotateLeafCert re-issues the 365-day Multi-SAN leaf cert using the existing Root CA in
// `aiops/aiops-root-ca` and updates `traefik/aiops-wildcard-tls` (supports `--rotate-certs`).
func (c *Client) RotateLeafCert(ctx context.Context, domain string) (*TLSKeyPair, error) {
	caSec, err := c.kube.CoreV1().Secrets(NamespaceAIOps).Get(ctx, SecretRootCA, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: load existing root CA %s/%s: %w", NamespaceAIOps, SecretRootCA, err)
	}
	ca := &TLSKeyPair{
		CertPEM: caSec.Data[corev1.TLSCertKey],
		KeyPEM:  caSec.Data[corev1.TLSPrivateKeyKey],
	}
	leaf, err := GenerateLeafCert(ca, domain, c.now())
	if err != nil {
		return nil, err
	}
	if err := c.upsertSecret(ctx, BuildWildcardTLSSecret(leaf)); err != nil {
		return nil, err
	}
	return leaf, nil
}

// RotateRootCA generates a brand-new 10-year Root CA + 365-day Multi-SAN leaf cert and updates
// all Secrets and mirrored `aiops-root-ca-pub` ConfigMaps (supports `--rotate-ca`).
func (c *Client) RotateRootCA(ctx context.Context, domain string) (*TLSBundle, error) {
	bundle, err := GenerateTLSBundle(domain, c.now())
	if err != nil {
		return nil, err
	}
	if err := c.ApplyTLSBundle(ctx, bundle); err != nil {
		return nil, err
	}
	return bundle, nil
}

var reCoreDNSBlock = regexp.MustCompile(`(?s)[ \t]*` + regexp.QuoteMeta(CoreDNSBeginMarker) + `.*?` + regexp.QuoteMeta(CoreDNSEndMarker) + `\n?`)

// RewriteCorefile idempotently inserts or updates the `# BEGIN AIOPS-DOMAIN` ... `# END AIOPS-DOMAIN`
// rewrite rule inside a CoreDNS Corefile so in-cluster pods & Kaniko resolve `*.<domain>` to Traefik.
func RewriteCorefile(corefile, domain string) (string, error) {
	d := normalizeDomain(domain)
	escaped := strings.ReplaceAll(d, ".", `\.`)
	block := fmt.Sprintf("    %s\n    rewrite name regex (gitea|ui|code|grafana|dev|stage|prod)\\.%s traefik.traefik.svc.cluster.local\n    %s\n",
		CoreDNSBeginMarker, escaped, CoreDNSEndMarker)

	if reCoreDNSBlock.MatchString(corefile) {
		return reCoreDNSBlock.ReplaceAllString(corefile, block), nil
	}

	idx := strings.Index(corefile, ".:53")
	if idx < 0 {
		return "", fmt.Errorf("%w: Corefile missing .:53 server block", ErrInvalidSpec)
	}
	braceIdx := strings.Index(corefile[idx:], "{")
	if braceIdx < 0 {
		return "", fmt.Errorf("%w: Corefile missing opening brace after .:53", ErrInvalidSpec)
	}
	insertPos := idx + braceIdx + 1
	if insertPos < len(corefile) && corefile[insertPos] == '\n' {
		insertPos++
	} else {
		block = "\n" + block
	}
	return corefile[:insertPos] + block + corefile[insertPos:], nil
}

// PatchCoreDNS reads `kube-system/coredns`, idempotently rewrites the Corefile for domain,
// and updates the ConfigMap.
func (c *Client) PatchCoreDNS(ctx context.Context, domain string) error {
	cm, err := c.kube.CoreV1().ConfigMaps(CoreDNSNamespace).Get(ctx, CoreDNSConfigMap, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("k8s-deployer: get coredns configmap: %w", err)
	}
	corefile, ok := cm.Data["Corefile"]
	if !ok {
		return fmt.Errorf("%w: coredns ConfigMap missing Corefile key", ErrInvalidSpec)
	}
	updatedCorefile, err := RewriteCorefile(corefile, domain)
	if err != nil {
		return err
	}
	if updatedCorefile == corefile {
		return nil
	}
	cp := cm.DeepCopy()
	cp.Data["Corefile"] = updatedCorefile
	if _, err := c.kube.CoreV1().ConfigMaps(CoreDNSNamespace).Update(ctx, cp, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("k8s-deployer: update coredns configmap: %w", err)
	}
	return nil
}

// GenerateContainerdHostsTOML generates `/etc/containerd/certs.d/gitea.<domain>/hosts.toml`
// for Kind/k3s/Linux containerd worker nodes (B-07).
func GenerateContainerdHostsTOML(domain, traefikEndpoint string) string {
	d := normalizeDomain(domain)
	ep := strings.TrimSpace(traefikEndpoint)
	if ep == "" {
		ep = fmt.Sprintf("https://gitea.%s", d)
	}
	return fmt.Sprintf(`server = "https://gitea.%s"

[host."%s"]
  capabilities = ["pull", "resolve", "push"]
  ca = "/etc/containerd/certs.d/gitea.%s/ca.crt"
  override_path = false
`, d, ep, d)
}

// RenderTrustRegistryInstructions renders actionable remediation commands when the
// B-07 Kind containerd Registry Pull Preflight Probe detects untrusted node TLS/DNS.
func RenderTrustRegistryInstructions(domain string) string {
	d := normalizeDomain(domain)
	return fmt.Sprintf(`Registry pull preflight failed on node containerd for gitea.%s (B-07).
Install hosts.toml + ca.crt into /etc/containerd/certs.d/gitea.%s/ on each Kind/worker node,
or run: make trust-registry AIOPS_BASE_DOMAIN=%s
Verify host /etc/hosts contains:
  127.0.0.1 gitea.%s ui.%s code.%s grafana.%s dev.%s stage.%s prod.%s
and Docker cert is exported to:
  ~/.docker/certs.d/gitea.%s/ca.crt`, d, d, d, d, d, d, d, d, d, d, d)
}

// BuildRegistryPreflightPod constructs a minimal pod manifest to test node containerd
// image pulling from `gitea.<domain>` (B-07).
func BuildRegistryPreflightPod(namespace, domain, image string) *corev1.Pod {
	d := normalizeDomain(domain)
	if namespace == "" {
		namespace = NamespaceAIOps
	}
	if image == "" {
		image = fmt.Sprintf("gitea.%s/aiops-cache/preflight:latest", d)
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "aiops-registry-preflight",
			Namespace: namespace,
			Labels: map[string]string{
				LabelAppName:   "aiops-registry-preflight",
				LabelManagedBy: ManagedByValue,
			},
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyNever,
			ImagePullSecrets: []corev1.LocalObjectReference{
				{Name: "gitea-regcred"},
			},
			Containers: []corev1.Container{
				{
					Name:            "preflight",
					Image:           image,
					ImagePullPolicy: corev1.PullAlways,
				},
			},
		},
	}
}

// RunRegistryPullPreflight schedules the B-07 Registry Pull Preflight Probe pod, inspects
// its status for successful start/completion vs ImagePullBackOff/ErrImagePull, and cleans up.
func (c *Client) RunRegistryPullPreflight(ctx context.Context, namespace, domain, image string, pollInterval time.Duration) (*RegistryPreflightResult, error) {
	if namespace == "" {
		namespace = NamespaceAIOps
	}
	d := normalizeDomain(domain)
	pod := BuildRegistryPreflightPod(namespace, d, image)
	res := &RegistryPreflightResult{
		Domain:    d,
		Image:     pod.Spec.Containers[0].Image,
		PodName:   pod.Name,
		Namespace: namespace,
	}

	_ = c.kube.CoreV1().Pods(namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{})
	if _, err := c.kube.CoreV1().Pods(namespace).Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		return nil, fmt.Errorf("k8s-deployer: create registry preflight pod: %w", err)
	}
	defer func() {
		_ = c.kube.CoreV1().Pods(namespace).Delete(context.Background(), pod.Name, metav1.DeleteOptions{})
	}()

	if pollInterval <= 0 {
		pollInterval = 200 * time.Millisecond
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		cur, err := c.kube.CoreV1().Pods(namespace).Get(ctx, pod.Name, metav1.GetOptions{})
		if err != nil {
			return nil, fmt.Errorf("k8s-deployer: poll registry preflight pod: %w", err)
		}
		if cur.Status.Phase == corev1.PodSucceeded || cur.Status.Phase == corev1.PodRunning {
			res.Success = true
			return res, nil
		}
		for _, cs := range cur.Status.ContainerStatuses {
			if cs.State.Waiting != nil {
				reason := cs.State.Waiting.Reason
				if reason == "ImagePullBackOff" || reason == "ErrImagePull" || reason == "InvalidImageName" {
					res.Success = false
					res.FailureCause = fmt.Sprintf("%s: %s", reason, cs.State.Waiting.Message)
					res.Remediation = RenderTrustRegistryInstructions(d)
					return res, nil
				}
			}
		}
		if cur.Status.Phase == corev1.PodFailed {
			res.Success = false
			res.FailureCause = "preflight pod failed: " + cur.Status.Message
			res.Remediation = RenderTrustRegistryInstructions(d)
			return res, nil
		}
		select {
		case <-ctx.Done():
			res.Success = false
			res.FailureCause = "preflight timed out waiting for image pull: " + ctx.Err().Error()
			res.Remediation = RenderTrustRegistryInstructions(d)
			return res, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *Client) upsertSecret(ctx context.Context, sec *corev1.Secret) error {
	existing, err := c.kube.CoreV1().Secrets(sec.Namespace).Get(ctx, sec.Name, metav1.GetOptions{})
	if err == nil {
		sec.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.CoreV1().Secrets(sec.Namespace).Update(ctx, sec, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().Secrets(sec.Namespace).Create(ctx, sec, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: upsert secret %s/%s: %w", sec.Namespace, sec.Name, err)
	}
	return nil
}

func (c *Client) upsertConfigMap(ctx context.Context, cm *corev1.ConfigMap) error {
	existing, err := c.kube.CoreV1().ConfigMaps(cm.Namespace).Get(ctx, cm.Name, metav1.GetOptions{})
	if err == nil {
		cm.ResourceVersion = existing.ResourceVersion
		_, err = c.kube.CoreV1().ConfigMaps(cm.Namespace).Update(ctx, cm, metav1.UpdateOptions{})
	} else if apierrors.IsNotFound(err) {
		_, err = c.kube.CoreV1().ConfigMaps(cm.Namespace).Create(ctx, cm, metav1.CreateOptions{})
	}
	if err != nil {
		return fmt.Errorf("k8s-deployer: upsert configmap %s/%s: %w", cm.Namespace, cm.Name, err)
	}
	return nil
}

func randomSerialNumber() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	n, err := rand.Int(rand.Reader, limit)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: generate cert serial: %w", err)
	}
	return n, nil
}

func parseCertPEM(certPEM []byte) (*x509.Certificate, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil {
		return nil, errors.New("k8s-deployer: failed to decode certificate PEM")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("k8s-deployer: parse x509 certificate: %w", err)
	}
	return cert, nil
}

func parseKeyPair(certPEM, keyPEM []byte) (*x509.Certificate, *ecdsa.PrivateKey, error) {
	cert, err := parseCertPEM(certPEM)
	if err != nil {
		return nil, nil, err
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return nil, nil, errors.New("k8s-deployer: failed to decode private key PEM")
	}
	key, err := x509.ParseECPrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("k8s-deployer: parse EC private key: %w", err)
	}
	return cert, key, nil
}

// Command bootstrap is the 100% pure-Go (ZERO Helm, ZERO os/exec) platform bootstrapper
// for the Next-Gen Distributed AIOps Platform (01 §3.2, §3.3, 03 Phase 2/4).
//
// Supported flags:
//   --domain=<domain>      Dynamic base domain (default: demo.test)
//   --profile=lite|ha      Deployment profile (lite: SQLite + 1-node NATS; ha: Postgres+pgvector + 3-node Raft NATS)
//   --rotate-certs         Re-issue 365d Multi-SAN leaf cert signed by existing Root CA
//   --rotate-ca            Rotate 10y Root CA + Multi-SAN leaf cert across all namespaces
//   --dry-run              Render & validate plan without mutating the Kubernetes cluster
//   --skip-preflight       Skip the B-07 Kind containerd Registry Pull Preflight Probe
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	giteaadapter "github.com/discover-aiops/aiops/pkg/gitea-adapter"
	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Options parameterizes a pure-Go bootstrap run.
type Options struct {
	Domain         string
	Profile        k8sdeployer.PlatformProfile
	StorageClass   string
	Kubeconfig     string
	GiteaURL       string
	GiteaAdminUser string
	GiteaAdminPass string
	RotateCerts    bool
	RotateCA       bool
	DryRun         bool
	SkipPreflight  bool
	ExportCertDir  string
}

// Report summarizes every artifact generated or reconciled by bootstrap.
type Report struct {
	Domain             string                               `json:"domain"`
	Profile            string                               `json:"profile"`
	DryRun             bool                                 `json:"dry_run"`
	RotatedLeaf        bool                                 `json:"rotated_leaf,omitempty"`
	RotatedCA          bool                                 `json:"rotated_ca,omitempty"`
	RootCASHA256       string                               `json:"root_ca_sha256,omitempty"`
	Namespaces         []string                             `json:"namespaces,omitempty"`
	HostsEntry         string                               `json:"hosts_entry"`
	ContainerdHosts    string                               `json:"containerd_hosts_toml"`
	Preflight          *k8sdeployer.RegistryPreflightResult `json:"preflight,omitempty"`
	GiteaCacheOrgReady bool                                 `json:"gitea_cache_org_ready,omitempty"`
	BackupCronJob      string                               `json:"backup_cronjob,omitempty"`
}

func main() {
	opts := Options{}
	var profileStr string
	flag.StringVar(&opts.Domain, "domain", envOr("AIOPS_BASE_DOMAIN", k8sdeployer.DefaultBaseDomain), "Configurable base domain (zero hardcoded domains)")
	flag.StringVar(&profileStr, "profile", envOr("AIOPS_PROFILE", string(k8sdeployer.ProfileLite)), "Deployment profile: lite or ha")
	flag.StringVar(&opts.StorageClass, "storage-class", os.Getenv("AIOPS_STORAGE_CLASS"), "Optional StorageClassName override")
	flag.StringVar(&opts.Kubeconfig, "kubeconfig", defaultKubeconfigPath(), "Path to kubeconfig (falls back to in-cluster config)")
	flag.StringVar(&opts.GiteaURL, "gitea-url", os.Getenv("GITEA_URL"), "Optional Gitea URL (defaults to https://gitea.<domain>)")
	flag.StringVar(&opts.GiteaAdminUser, "gitea-admin-user", envOr("GITEA_ADMIN_USER", "admin"), "Gitea admin username")
	flag.StringVar(&opts.GiteaAdminPass, "gitea-admin-pass", os.Getenv("GITEA_ADMIN_PASSWORD"), "Gitea admin password")
	flag.BoolVar(&opts.RotateCerts, "rotate-certs", false, "Rotate 365-day Multi-SAN leaf TLS certificate")
	flag.BoolVar(&opts.RotateCA, "rotate-ca", false, "Rotate 10-year Root CA + Multi-SAN leaf TLS certificate")
	flag.BoolVar(&opts.DryRun, "dry-run", false, "Validate & print plan without mutating the cluster")
	flag.BoolVar(&opts.SkipPreflight, "skip-preflight", false, "Skip Kind containerd registry pull preflight probe")
	flag.StringVar(&opts.ExportCertDir, "export-cert-dir", "", "Optional directory to write ca.crt and hosts.toml")
	flag.Parse()

	opts.Profile = k8sdeployer.PlatformProfile(strings.ToLower(strings.TrimSpace(profileStr)))
	if opts.Profile != k8sdeployer.ProfileLite && opts.Profile != k8sdeployer.ProfileHA {
		fmt.Fprintf(os.Stderr, "invalid --profile %q: must be lite or ha\n", profileStr)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	var k8sClient *k8sdeployer.Client
	if !opts.DryRun {
		restCfg, err := loadRESTConfig(opts.Kubeconfig)
		if err != nil {
			fmt.Fprintf(os.Stderr, "bootstrap: load kubernetes config: %v\n", err)
			os.Exit(1)
		}
		k8sClient, err = k8sdeployer.NewClientFromRESTConfig(restCfg, k8sdeployer.WithBaseDomain(opts.Domain))
		if err != nil {
			fmt.Fprintf(os.Stderr, "bootstrap: init k8s-deployer client: %v\n", err)
			os.Exit(1)
		}
	}

	rep, err := Run(ctx, opts, k8sClient, nil, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "bootstrap failed: %v\n", err)
		os.Exit(1)
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(b))
}

// Run executes the pure-Go bootstrap workflow (testable offline with fake K8s + mock Gitea).
func Run(ctx context.Context, opts Options, k8sClient *k8sdeployer.Client, giteaClient *giteaadapter.Client, out io.Writer) (*Report, error) {
	if out == nil {
		out = io.Discard
	}
	domain := strings.TrimSpace(opts.Domain)
	if domain == "" {
		domain = k8sdeployer.DefaultBaseDomain
	}
	profile := opts.Profile
	if profile == "" {
		profile = k8sdeployer.ProfileLite
	}
	if profile != k8sdeployer.ProfileLite && profile != k8sdeployer.ProfileHA {
		return nil, fmt.Errorf("bootstrap: unsupported profile %q (want lite|ha)", profile)
	}

	hostsEntry := fmt.Sprintf("127.0.0.1 gitea.%s ui.%s code.%s grafana.%s dev.%s stage.%s prod.%s",
		domain, domain, domain, domain, domain, domain, domain)
	hostsTOML := k8sdeployer.GenerateContainerdHostsTOML(domain, "https://gitea."+domain)

	rep := &Report{
		Domain:          domain,
		Profile:         string(profile),
		DryRun:          opts.DryRun,
		Namespaces:      k8sdeployer.PlatformNamespaces(),
		HostsEntry:      hostsEntry,
		ContainerdHosts: hostsTOML,
		BackupCronJob:   k8sdeployer.DefaultBackupCronJobName,
	}

	if opts.DryRun {
		bundle, err := k8sdeployer.GenerateTLSBundle(domain, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		rep.RootCASHA256 = bundle.RootCA.SHA256
		_, _ = fmt.Fprintf(out, "[dry-run] domain=%s profile=%s namespaces=%d root_ca_sha256=%s\n",
			domain, profile, len(rep.Namespaces), rep.RootCASHA256)
		if opts.ExportCertDir != "" {
			if err := exportCertFiles(opts.ExportCertDir, domain, bundle.RootCA.CertPEM, hostsTOML); err != nil {
				return rep, err
			}
		}
		return rep, nil
	}

	if k8sClient == nil {
		return nil, errors.New("bootstrap: k8s-deployer client is required when --dry-run=false")
	}

	// Certificate-only rotation paths (--rotate-ca / --rotate-certs).
	if opts.RotateCA {
		bundle, err := k8sClient.RotateRootCA(ctx, domain)
		if err != nil {
			return rep, fmt.Errorf("rotate root CA: %w", err)
		}
		rep.RotatedCA = true
		rep.RotatedLeaf = true
		rep.RootCASHA256 = bundle.RootCA.SHA256
		if opts.ExportCertDir != "" {
			_ = exportCertFiles(opts.ExportCertDir, domain, bundle.RootCA.CertPEM, hostsTOML)
		}
		return rep, nil
	}
	if opts.RotateCerts {
		leaf, err := k8sClient.RotateLeafCert(ctx, domain)
		if err != nil {
			return rep, fmt.Errorf("rotate leaf cert: %w", err)
		}
		rep.RotatedLeaf = true
		rep.RootCASHA256 = leaf.SHA256
		return rep, nil
	}

	// 1. Apply Pure-Go Platform Stack (namespaces, TLS CA, 5+2 RBAC, prod default-deny NetPol,
	//    GatewayClass + Gateway + Host HTTPRoutes, Cosign key split, Traefik, Gitea, act_runner,
	//    openvscode-server + workspace-sync, Telepresence non-prod).
	stackRep, err := k8sClient.ApplyPlatformStack(ctx, k8sdeployer.PlatformStackConfig{
		BaseDomain:         domain,
		Profile:            profile,
		StorageClass:       opts.StorageClass,
		EnableTelepresence: true,
	})
	if err != nil {
		return rep, fmt.Errorf("apply platform stack: %w", err)
	}
	rep.RootCASHA256 = stackRep.RootCASHA256
	rep.Namespaces = stackRep.Namespaces

	// 2. Patch CoreDNS rewrite rule inside # BEGIN AIOPS-DOMAIN / # END AIOPS-DOMAIN (if ConfigMap exists).
	_ = k8sClient.PatchCoreDNS(ctx, domain)

	// 3. Apply Profile Scaling (PriorityClasses, ResourceQuotas, LimitRanges, HA HPAs 2..10 / 2..20, PDBs).
	if err := k8sClient.ApplyProfileScaling(ctx, profile); err != nil {
		return rep, fmt.Errorf("apply profile scaling: %w", err)
	}

	// 4. Apply Atomic Backup CronJob (SQLite VACUUM INTO for lite; pg_dump for ha + Gitea + Root CA checksum).
	if _, err := k8sClient.ApplyBackupCronJob(ctx, k8sdeployer.BackupCronJobSpec{
		Profile: profile,
	}); err != nil {
		return rep, fmt.Errorf("apply backup cronjob: %w", err)
	}

	// 5. Run B-07 Kind containerd Registry Pull Preflight Probe (unless skipped).
	if !opts.SkipPreflight {
		preCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		preRes, preErr := k8sClient.RunRegistryPullPreflight(preCtx, k8sdeployer.NamespaceAIOps, domain, "", 100*time.Millisecond)
		cancel()
		rep.Preflight = preRes
		if preErr != nil && preRes == nil {
			return rep, fmt.Errorf("registry pull preflight: %w", preErr)
		}
		if preRes != nil && !preRes.Success {
			_, _ = fmt.Fprintf(out, "[WARN] B-07 Registry Pull Preflight failed: %s\n%s\n", preRes.FailureCause, preRes.Remediation)
		}
	}

	// 6. Initialize Gitea cache org (`aiops-cache`) when Gitea client/credentials are provided.
	if giteaClient != nil {
		if _, err := giteaClient.EnsureOrganization(ctx, giteaadapter.DefaultCacheOrg, "Kaniko OCI Layer Cache"); err == nil {
			rep.GiteaCacheOrgReady = true
		}
	}

	return rep, nil
}

func exportCertFiles(dir, domain string, caCertPEM []byte, hostsTOML string) error {
	targetDir := filepath.Join(dir, "gitea."+domain)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(targetDir, "ca.crt"), caCertPEM, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(targetDir, "hosts.toml"), []byte(hostsTOML), 0o644)
}

func loadRESTConfig(kubeconfigPath string) (*rest.Config, error) {
	if kubeconfigPath != "" {
		if _, err := os.Stat(kubeconfigPath); err == nil {
			return clientcmd.BuildConfigFromFlags("", kubeconfigPath)
		}
	}
	return rest.InClusterConfig()
}

func defaultKubeconfigPath() string {
	if v := os.Getenv("KUBECONFIG"); v != "" {
		return v
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".kube", "config")
	}
	return ""
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	k8sdeployer "github.com/discover-aiops/aiops/pkg/k8s-deployer"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	gwfake "sigs.k8s.io/gateway-api/pkg/client/clientset/versioned/fake"
)

func TestBootstrapDryRunLiteHAAndCertRotation(t *testing.T) {
	ctx := context.Background()

	// 1. --dry-run exports ca.crt + hosts.toml and validates dynamic domain.
	exportDir := t.TempDir()
	var buf bytes.Buffer
	repDry, err := Run(ctx, Options{
		Domain:        "ops.internal",
		Profile:       k8sdeployer.ProfileLite,
		DryRun:        true,
		ExportCertDir: exportDir,
	}, nil, nil, &buf)
	if err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if repDry.Domain != "ops.internal" || repDry.RootCASHA256 == "" || !strings.Contains(repDry.HostsEntry, "gitea.ops.internal") {
		t.Fatalf("unexpected dry-run report: %+v", repDry)
	}
	if !strings.Contains(repDry.ContainerdHosts, filepath.Base("gitea.ops.internal")) {
		t.Fatalf("expected hosts.toml to reference ops.internal: %s", repDry.ContainerdHosts)
	}

	// 2. Full pure-Go bootstrap against fake K8s + Gateway API (--profile=ha, zero Helm!).
	kube := k8sfake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: k8sdeployer.CoreDNSConfigMap, Namespace: k8sdeployer.CoreDNSNamespace},
		Data:       map[string]string{"Corefile": ".:53 {\n    kubernetes cluster.local\n}\n"},
	})
	gw := gwfake.NewSimpleClientset()
	client := k8sdeployer.NewClient(kube, gw, k8sdeployer.WithBaseDomain("demo.test"))

	repHA, err := Run(ctx, Options{
		Domain:        "demo.test",
		Profile:       k8sdeployer.ProfileHA,
		SkipPreflight: true,
	}, client, nil, &buf)
	if err != nil {
		t.Fatalf("HA bootstrap failed: %v", err)
	}
	if repHA.Profile != "ha" || repHA.RootCASHA256 == "" {
		t.Fatalf("unexpected HA bootstrap report: %+v", repHA)
	}

	// Verify cosign-priv-key is ONLY in gitea ns and cosign-pub-key ONLY in aiops ns!
	if _, err := kube.CoreV1().Secrets(k8sdeployer.NamespaceGitea).Get(ctx, k8sdeployer.SecretCosignPrivKey, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected gitea/cosign-priv-key: %v", err)
	}
	pubSec, err := kube.CoreV1().Secrets(k8sdeployer.NamespaceAIOps).Get(ctx, k8sdeployer.SecretCosignPubKey, metav1.GetOptions{})
	if err != nil || len(pubSec.Data["cosign.key"]) != 0 {
		t.Fatalf("aiops/cosign-pub-key must exist and NEVER contain private key: err=%v", err)
	}

	// Verify atomic backup CronJob was created.
	if _, err := kube.BatchV1().CronJobs(k8sdeployer.NamespaceAIOps).Get(ctx, k8sdeployer.DefaultBackupCronJobName, metav1.GetOptions{}); err != nil {
		t.Fatalf("expected backup CronJob: %v", err)
	}

	// 3. --rotate-certs and --rotate-ca succeed cleanly.
	repRotLeaf, err := Run(ctx, Options{Domain: "demo.test", RotateCerts: true}, client, nil, &buf)
	if err != nil || !repRotLeaf.RotatedLeaf {
		t.Fatalf("rotate-certs failed: rep=%+v err=%v", repRotLeaf, err)
	}
	repRotCA, err := Run(ctx, Options{Domain: "demo.test", RotateCA: true}, client, nil, &buf)
	if err != nil || !repRotCA.RotatedCA || repRotCA.RootCASHA256 == repHA.RootCASHA256 {
		t.Fatalf("rotate-ca failed: rep=%+v err=%v", repRotCA, err)
	}
}

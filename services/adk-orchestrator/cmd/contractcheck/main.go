// Command contractcheck validates .aiops.yaml and Kubernetes deployment security invariants
// (serviceAccountName: aiops-orchestrator-sa, HPA 2..10, PDB minAvailable: 1,
// TopologySpreadConstraints, and public cosign-pub-key ONLY — NEVER cosign-priv-key!).
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/config"
)

func main() {
	contractPath := ".aiops.yaml"
	if len(os.Args) > 1 && strings.TrimSpace(os.Args[1]) != "" {
		contractPath = os.Args[1]
	}

	c, err := config.ParseAIOpsContractFile(contractPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "contract-check failed: %v\n", err)
		os.Exit(1)
	}

	// Verify k8s/ manifests security invariants if present alongside .aiops.yaml.
	dir := filepath.Dir(contractPath)
	depPath := filepath.Join(dir, "k8s", "deployment.yaml")
	if raw, err := os.ReadFile(depPath); err == nil {
		s := string(raw)
		if strings.Contains(s, "cosign-priv-key") {
			fmt.Fprintln(os.Stderr, "contract-check FAILED: k8s/deployment.yaml MUST NEVER mount cosign-priv-key!")
			os.Exit(1)
		}
		for _, must := range []string{
			"serviceAccountName: aiops-orchestrator-sa",
			"cosign-pub-key",
			"topologySpreadConstraints",
		} {
			if !strings.Contains(s, must) {
				fmt.Fprintf(os.Stderr, "contract-check FAILED: k8s/deployment.yaml missing %q\n", must)
				os.Exit(1)
			}
		}
	}

	hpaPath := filepath.Join(dir, "k8s", "hpa.yaml")
	if raw, err := os.ReadFile(hpaPath); err == nil {
		s := string(raw)
		if !strings.Contains(s, "minReplicas: 2") || !strings.Contains(s, "maxReplicas: 10") {
			fmt.Fprintln(os.Stderr, "contract-check FAILED: k8s/hpa.yaml must configure HPA 2..10")
			os.Exit(1)
		}
	}

	pdbPath := filepath.Join(dir, "k8s", "pdb.yaml")
	if raw, err := os.ReadFile(pdbPath); err == nil {
		if !strings.Contains(string(raw), "minAvailable: 1") {
			fmt.Fprintln(os.Stderr, "contract-check FAILED: k8s/pdb.yaml must set minAvailable: 1")
			os.Exit(1)
		}
	}

	fmt.Printf("contract-check OK: %s (%s/%s port=%d)\n", contractPath, c.Service.Name, c.Service.Language, c.Service.Port)
}

// Command contractcheck validates services/incident-engine/.aiops.yaml,
// embedded versioned prompt templates, and K8s manifest read-only/HA invariants.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/discover-aiops/aiops/services/incident-engine/internal/topology"
	"github.com/discover-aiops/aiops/services/incident-engine/prompts"
	"gopkg.in/yaml.v3"
)

func main() {
	aiopsPath := ".aiops.yaml"
	if len(os.Args) > 1 && strings.TrimSpace(os.Args[1]) != "" {
		aiopsPath = os.Args[1]
	}

	raw, err := os.ReadFile(aiopsPath)
	if err != nil {
		fatalf("read %s: %v", aiopsPath, err)
	}
	var spec topology.AIOpsSpec
	if err := yaml.Unmarshal(raw, &spec); err != nil {
		fatalf("parse %s: %v", aiopsPath, err)
	}
	if spec.APIVersion != "aiops.io/v1alpha1" {
		fatalf("invalid apiVersion %q (expected aiops.io/v1alpha1)", spec.APIVersion)
	}
	if spec.Service.Name != "incident-engine" {
		fatalf("invalid service.name %q (expected incident-engine)", spec.Service.Name)
	}
	if spec.Service.Port != 8083 {
		fatalf("invalid service.port %d (expected 8083)", spec.Service.Port)
	}
	if spec.Service.AdminPort != 9090 {
		fatalf("invalid service.admin_port %d (expected 9090)", spec.Service.AdminPort)
	}
	if spec.SLO.AvailabilityTarget <= 0 || spec.SLO.AvailabilityTarget >= 1 {
		fatalf("invalid slo.availability_target %v", spec.SLO.AvailabilityTarget)
	}

	// Verify embedded versioned prompt templates render cleanly.
	if _, err := prompts.RenderRCAPrompt(prompts.RCAPromptData{
		IncidentID:  "contract-check",
		Env:         "dev",
		RootService: "python-ml-risk-svc",
	}, nil); err != nil {
		fatalf("render rca_v1 prompt: %v", err)
	}
	if _, err := prompts.RenderPostmortemPrompt(prompts.PostmortemPromptData{
		IncidentID:  "contract-check",
		Title:       "Contract Check",
		Env:         "dev",
		RootService: "python-ml-risk-svc",
	}, nil); err != nil {
		fatalf("render postmortem_v1 prompt: %v", err)
	}

	// Verify K8s Deployment uses strictly read-only SA aiops-incident-engine-sa,
	// HPA spans 2..20, and PDB sets minAvailable: 1.
	depRaw, err := os.ReadFile("k8s/deployment.yaml")
	if err != nil {
		fatalf("read k8s/deployment.yaml: %v", err)
	}
	if !strings.Contains(string(depRaw), "serviceAccountName: aiops-incident-engine-sa") {
		fatalf("k8s/deployment.yaml MUST specify serviceAccountName: aiops-incident-engine-sa")
	}
	if strings.Contains(string(depRaw), "demo.test") {
		fatalf("k8s/deployment.yaml MUST NOT hardcode demo.test (parameterize with AIOPS_BASE_DOMAIN)")
	}
	hpaRaw, err := os.ReadFile("k8s/hpa.yaml")
	if err != nil {
		fatalf("read k8s/hpa.yaml: %v", err)
	}
	if !strings.Contains(string(hpaRaw), "minReplicas: 2") || !strings.Contains(string(hpaRaw), "maxReplicas: 20") {
		fatalf("k8s/hpa.yaml MUST configure HPA 2..20")
	}
	pdbRaw, err := os.ReadFile("k8s/pdb.yaml")
	if err != nil {
		fatalf("read k8s/pdb.yaml: %v", err)
	}
	if !strings.Contains(string(pdbRaw), "minAvailable: 1") {
		fatalf("k8s/pdb.yaml MUST configure minAvailable: 1")
	}

	fmt.Printf("contract-check PASS: %s (service=%s port=%d prompts=%v sa=aiops-incident-engine-sa hpa=2..20 pdb=minAvailable:1)\n",
		aiopsPath, spec.Service.Name, spec.Service.Port, prompts.AvailableVersions())
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "contract-check FAIL: "+format+"\n", args...)
	os.Exit(1)
}

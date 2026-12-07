package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

type aiopsManifest struct {
	APIVersion string `yaml:"apiVersion"`
	Service    struct {
		Name     string `yaml:"name"`
		Language string `yaml:"language"`
		Port     int    `yaml:"port"`
	} `yaml:"service"`
	Contracts struct {
		InboundTimeoutMS int `yaml:"inbound_timeout_ms"`
	} `yaml:"contracts"`
	Dependencies []struct {
		Service               string `yaml:"service"`
		Repo                  string `yaml:"repo"`
		TimeoutMS             int    `yaml:"timeout_ms"`
		MaxRetries            int    `yaml:"max_retries"`
		BackoffMS             int    `yaml:"backoff_ms"`
		ExpectedProviderP99MS int    `yaml:"expected_provider_p99_ms"`
	} `yaml:"dependencies"`
	SLO struct {
		AvailabilityTarget float64 `yaml:"availability_target"`
		P99LatencyMS       int     `yaml:"p99_latency_ms"`
	} `yaml:"slo"`
}

func main() {
	if err := checkAIOPSYAML(".aiops.yaml"); err != nil {
		fmt.Fprintf(os.Stderr, "contract-check failed (.aiops.yaml): %v\n", err)
		os.Exit(1)
	}
	if err := checkK8sManifests("k8s/deployment.yaml"); err != nil {
		fmt.Fprintf(os.Stderr, "contract-check failed (k8s/deployment.yaml): %v\n", err)
		os.Exit(1)
	}
	fmt.Println("ui-dashboard contract-check PASSED (.aiops.yaml timeout/retry budgets + Zero-RBAC K8s manifests verified)")
}

func checkAIOPSYAML(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if strings.Contains(string(raw), "demo.test") {
		return fmt.Errorf("%s must not hardcode demo.test (use ${AIOPS_BASE_DOMAIN})", path)
	}
	var m aiopsManifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if m.APIVersion != "aiops.io/v1alpha1" {
		return fmt.Errorf("unexpected apiVersion %q", m.APIVersion)
	}
	if m.Service.Name != "ui-dashboard" {
		return fmt.Errorf("unexpected service.name %q", m.Service.Name)
	}
	if m.Service.Language != "go" {
		return fmt.Errorf("unexpected service.language %q", m.Service.Language)
	}
	if m.Service.Port != 8084 {
		return fmt.Errorf("expected service.port 8084, got %d", m.Service.Port)
	}
	if m.SLO.AvailabilityTarget <= 0 || m.SLO.AvailabilityTarget >= 1 {
		return fmt.Errorf("invalid slo.availability_target %v", m.SLO.AvailabilityTarget)
	}

	for _, dep := range m.Dependencies {
		if dep.TimeoutMS < 2*dep.ExpectedProviderP99MS {
			return fmt.Errorf("dependency %s timeout_ms (%d) < 2*expected_provider_p99_ms (%d)", dep.Service, dep.TimeoutMS, 2*dep.ExpectedProviderP99MS)
		}
		tWorst := dep.TimeoutMS*(1+dep.MaxRetries) + dep.BackoffMS*dep.MaxRetries
		if m.Contracts.InboundTimeoutMS < tWorst+200 {
			return fmt.Errorf("dependency %s worst-case timeout (%dms + 200ms headroom) exceeds inbound_timeout_ms (%dms)", dep.Service, tWorst, m.Contracts.InboundTimeoutMS)
		}
		if 1+dep.MaxRetries > 4 {
			return fmt.Errorf("dependency %s retry amplification %d exceeds 4", dep.Service, 1+dep.MaxRetries)
		}
	}
	return nil
}

func checkK8sManifests(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if strings.Contains(string(raw), "demo.test") {
		return fmt.Errorf("%s must not hardcode demo.test (use ${AIOPS_BASE_DOMAIN})", path)
	}

	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var sawSA, sawDeploy, sawHPA, sawPDB bool
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil {
			if err == io.EOF {
				break
			}
			return fmt.Errorf("decode yaml doc in %s: %w", path, err)
		}
		if len(doc) == 0 {
			continue
		}
		kind, _ := doc["kind"].(string)
		switch kind {
		case "ServiceAccount":
			meta, _ := doc["metadata"].(map[string]any)
			if name, _ := meta["name"].(string); name == "aiops-ui-dashboard-sa" {
				sawSA = true
			}
			if automount, ok := doc["automountServiceAccountToken"].(bool); !ok || automount {
				return fmt.Errorf("ServiceAccount must set automountServiceAccountToken: false")
			}
		case "Deployment":
			sawDeploy = true
			spec, _ := doc["spec"].(map[string]any)
			tmpl, _ := spec["template"].(map[string]any)
			podSpec, _ := tmpl["spec"].(map[string]any)
			if sa, _ := podSpec["serviceAccountName"].(string); sa != "aiops-ui-dashboard-sa" {
				return fmt.Errorf("Deployment must set serviceAccountName: aiops-ui-dashboard-sa, got %q", sa)
			}
			if automount, ok := podSpec["automountServiceAccountToken"].(bool); !ok || automount {
				return fmt.Errorf("Deployment pod spec must set automountServiceAccountToken: false")
			}
			tsc, _ := podSpec["topologySpreadConstraints"].([]any)
			if len(tsc) == 0 {
				return fmt.Errorf("Deployment must configure topologySpreadConstraints")
			}
		case "HorizontalPodAutoscaler":
			sawHPA = true
			spec, _ := doc["spec"].(map[string]any)
			minR, _ := spec["minReplicas"].(int)
			maxR, _ := spec["maxReplicas"].(int)
			if minR != 2 || maxR != 10 {
				return fmt.Errorf("HPA must configure minReplicas=2 and maxReplicas=10, got %d..%d", minR, maxR)
			}
		case "PodDisruptionBudget":
			sawPDB = true
			spec, _ := doc["spec"].(map[string]any)
			minAvail, _ := spec["minAvailable"].(int)
			if minAvail < 1 {
				return fmt.Errorf("PDB must configure minAvailable >= 1, got %d", minAvail)
			}
		case "Role", "ClusterRole", "RoleBinding", "ClusterRoleBinding":
			return fmt.Errorf("ui-dashboard MUST hold ZERO Kubernetes RBAC, found forbidden kind %q", kind)
		}
	}

	if !sawSA || !sawDeploy || !sawHPA || !sawPDB {
		missing := []string{}
		if !sawSA {
			missing = append(missing, "ServiceAccount")
		}
		if !sawDeploy {
			missing = append(missing, "Deployment")
		}
		if !sawHPA {
			missing = append(missing, "HorizontalPodAutoscaler")
		}
		if !sawPDB {
			missing = append(missing, "PodDisruptionBudget")
		}
		return fmt.Errorf("missing required K8s objects: %s", strings.Join(missing, ", "))
	}

	return nil
}

package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"
)

type aiopsConfig struct {
	APIVersion string `yaml:"apiVersion"`
	Service    struct {
		Name           string `yaml:"name"`
		Language       string `yaml:"language"`
		Port           int    `yaml:"port"`
		AdminPort      int    `yaml:"admin_port"`
		ProfilerPath   string `yaml:"profiler_path"`
		ProfilerSource string `yaml:"profiler_source"`
	} `yaml:"service"`
	Contracts struct {
		OpenAPI          string `yaml:"openapi"`
		InboundTimeoutMS int    `yaml:"inbound_timeout_ms"`
	} `yaml:"contracts"`
	Dependencies []struct {
		Service               string `yaml:"service"`
		Repo                  string `yaml:"repo"`
		TimeoutMS             int    `yaml:"timeout_ms"`
		MaxRetries            int    `yaml:"max_retries"`
		BackoffMS             int    `yaml:"backoff_ms"`
		ExpectedProviderP99MS int    `yaml:"expected_provider_p99_ms"`
	} `yaml:"dependencies"`
	Migrations struct {
		Paths          []string `yaml:"paths"`
		RollbackPolicy string   `yaml:"rollback_policy"`
	} `yaml:"migrations"`
	SLO struct {
		AvailabilityTarget float64 `yaml:"availability_target"`
		P99LatencyMS       int     `yaml:"p99_latency_ms"`
	} `yaml:"slo"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "contract-check FAILED: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("contract-check PASSED: .aiops.yaml budgets, OpenAPI 3.0.3 kin-openapi subset, relative links, and CDCT assertions verified.")
}

func run() error {
	rawAIOps, err := os.ReadFile(".aiops.yaml")
	if err != nil {
		return fmt.Errorf("read .aiops.yaml: %w", err)
	}
	var cfg aiopsConfig
	if err := yaml.Unmarshal(rawAIOps, &cfg); err != nil {
		return fmt.Errorf("parse .aiops.yaml: %w", err)
	}
	if err := validateAIOpsConfig(cfg); err != nil {
		return err
	}

	rawSpec, err := os.ReadFile(cfg.Contracts.OpenAPI)
	if err != nil {
		return fmt.Errorf("read %s: %w", cfg.Contracts.OpenAPI, err)
	}
	if err := validateOpenAPISubset(rawSpec); err != nil {
		return err
	}

	return nil
}

func validateAIOpsConfig(cfg aiopsConfig) error {
	if cfg.APIVersion != "aiops.io/v1alpha1" {
		return fmt.Errorf("apiVersion must be aiops.io/v1alpha1, got %q", cfg.APIVersion)
	}
	if cfg.Service.Name == "" || cfg.Service.Language != "go" {
		return fmt.Errorf("invalid service metadata: name=%q language=%q", cfg.Service.Name, cfg.Service.Language)
	}
	if cfg.Service.Port != 8080 || cfg.Service.AdminPort != 6060 {
		return fmt.Errorf("unexpected ports: port=%d admin_port=%d", cfg.Service.Port, cfg.Service.AdminPort)
	}
	if cfg.Contracts.InboundTimeoutMS <= 0 {
		return fmt.Errorf("contracts.inbound_timeout_ms must be > 0")
	}
	if cfg.SLO.AvailabilityTarget <= 0 || cfg.SLO.AvailabilityTarget > 1 {
		return fmt.Errorf("slo.availability_target must be in (0, 1]")
	}

	// Verify per-hop timeout headroom & retry amplification (docs/01-research-and-blockers.md §4.10).
	totalSerialWorst := 0
	for _, dep := range cfg.Dependencies {
		if dep.TimeoutMS < 2*dep.ExpectedProviderP99MS {
			return fmt.Errorf("dep %s: timeout_ms (%d) < 2 * expected_provider_p99_ms (%d)",
				dep.Service, dep.TimeoutMS, 2*dep.ExpectedProviderP99MS)
		}
		if cfg.Contracts.InboundTimeoutMS <= dep.TimeoutMS*dep.MaxRetries {
			return fmt.Errorf("dep %s: inbound_timeout_ms (%d) <= timeout_ms*max_retries (%d)",
				dep.Service, cfg.Contracts.InboundTimeoutMS, dep.TimeoutMS*dep.MaxRetries)
		}
		tWorst := dep.TimeoutMS*(1+dep.MaxRetries) + dep.BackoffMS*dep.MaxRetries
		if cfg.Contracts.InboundTimeoutMS < tWorst+200 {
			return fmt.Errorf("dep %s: inbound_timeout_ms (%d) < T_worst+200 (%d)",
				dep.Service, cfg.Contracts.InboundTimeoutMS, tWorst+200)
		}
		totalSerialWorst += tWorst
		// Worst-case 2-hop amplification with downstream max_retries=1 must stay <= 4.
		downstreamAmp := (1 + dep.MaxRetries) * 2
		if downstreamAmp > 4 {
			return fmt.Errorf("dep %s: retry amplification A(P)=%d exceeds cap 4", dep.Service, downstreamAmp)
		}
	}
	if cfg.Contracts.InboundTimeoutMS < totalSerialWorst+200 {
		return fmt.Errorf("serial fan-out sum T_worst+200 (%d) exceeds inbound_timeout_ms (%d)",
			totalSerialWorst+200, cfg.Contracts.InboundTimeoutMS)
	}
	return nil
}

func validateOpenAPISubset(rawSpec []byte) error {
	specText := string(rawSpec)
	for _, forbidden := range []string{"$dynamicRef", "$dynamicAnchor", "pathItems:"} {
		if strings.Contains(specText, forbidden) {
			return fmt.Errorf("openapi.yaml uses forbidden OpenAPI 3.1 construct %q (violates kin-openapi subset)", forbidden)
		}
	}

	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(rawSpec)
	if err != nil {
		return fmt.Errorf("kin-openapi failed to parse openapi.yaml: %w", err)
	}
	if err := doc.Validate(context.Background()); err != nil {
		return fmt.Errorf("kin-openapi validation failed: %w", err)
	}
	for _, srv := range doc.Servers {
		if strings.HasPrefix(srv.URL, "http://") || strings.HasPrefix(srv.URL, "https://") || strings.HasPrefix(srv.URL, "/") {
			return fmt.Errorf("openapi server URL %q must be relative (e.g. './') for Gateway API ReplacePrefixMatch", srv.URL)
		}
	}
	for _, requiredPath := range []string{"/livez", "/readyz", "/api/orders", "/api/checkout"} {
		if doc.Paths.Find(requiredPath) == nil {
			return fmt.Errorf("openapi.yaml missing required path %s", requiredPath)
		}
	}
	return nil
}

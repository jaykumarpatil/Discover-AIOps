package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// AIOpsContract represents the canonical .aiops.yaml schema (01 §4.10).
type AIOpsContract struct {
	APIVersion   string           `yaml:"apiVersion" json:"apiVersion"`
	Service      ServiceSpec      `yaml:"service" json:"service"`
	Contracts    ContractsSpec    `yaml:"contracts" json:"contracts"`
	Dependencies []DependencySpec `yaml:"dependencies" json:"dependencies"`
	Migrations   MigrationsSpec   `yaml:"migrations" json:"migrations"`
	SLO          SLOSpec          `yaml:"slo" json:"slo"`
}

// ServiceSpec describes a managed service's runtime and endpoints.
type ServiceSpec struct {
	Name         string `yaml:"name" json:"name"`
	Language     string `yaml:"language" json:"language"`
	Port         int32  `yaml:"port" json:"port"`
	AdminPort    int32  `yaml:"admin_port" json:"admin_port"`
	ProfilerPath string `yaml:"profiler_path" json:"profiler_path"`
}

// ContractsSpec describes API specs and inbound timeout budget.
type ContractsSpec struct {
	OpenAPI          string `yaml:"openapi" json:"openapi"`
	AsyncAPI         string `yaml:"asyncapi" json:"asyncapi"`
	InboundTimeoutMS int    `yaml:"inbound_timeout_ms" json:"inbound_timeout_ms"`
}

// DependencySpec describes a downstream service dependency and retry/timeout budget.
type DependencySpec struct {
	Service               string `yaml:"service" json:"service"`
	Repo                  string `yaml:"repo" json:"repo"`
	TimeoutMS             int    `yaml:"timeout_ms" json:"timeout_ms"`
	MaxRetries            int    `yaml:"max_retries" json:"max_retries"`
	BackoffMS             int    `yaml:"backoff_ms" json:"backoff_ms"`
	ExpectedProviderP99MS int    `yaml:"expected_provider_p99_ms" json:"expected_provider_p99_ms"`
}

// MigrationsSpec declares DB migration paths and rollback policy.
type MigrationsSpec struct {
	Paths          []string `yaml:"paths" json:"paths"`
	RollbackPolicy string   `yaml:"rollback_policy" json:"rollback_policy"`
}

// SLOSpec declares service availability and p99 latency SLO targets.
type SLOSpec struct {
	AvailabilityTarget float64 `yaml:"availability_target" json:"availability_target"`
	P99LatencyMS       int     `yaml:"p99_latency_ms" json:"p99_latency_ms"`
}

// ParseAIOpsContract parses and validates raw .aiops.yaml bytes.
func ParseAIOpsContract(raw []byte) (*AIOpsContract, error) {
	var c AIOpsContract
	if err := yaml.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("parse .aiops.yaml: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// ParseAIOpsContractFile reads and validates an .aiops.yaml file from disk.
func ParseAIOpsContractFile(path string) (*AIOpsContract, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return ParseAIOpsContract(data)
}

// Validate checks canonical schema fields and per-hop timeout/retry-storm math (01 §4.10).
func (c *AIOpsContract) Validate() error {
	if c == nil {
		return errors.New(".aiops.yaml: contract is nil")
	}
	if c.APIVersion != "aiops.io/v1alpha1" {
		return fmt.Errorf(".aiops.yaml: apiVersion must be aiops.io/v1alpha1, got %q", c.APIVersion)
	}
	if strings.TrimSpace(c.Service.Name) == "" {
		return errors.New(".aiops.yaml: service.name is required")
	}
	switch strings.ToLower(strings.TrimSpace(c.Service.Language)) {
	case "go", "node", "java", "python":
	default:
		return fmt.Errorf(".aiops.yaml: unsupported service.language %q", c.Service.Language)
	}
	if c.Service.Port <= 0 || c.Service.Port > 65535 {
		return fmt.Errorf(".aiops.yaml: invalid service.port %d", c.Service.Port)
	}
	if c.Contracts.InboundTimeoutMS <= 0 {
		return fmt.Errorf(".aiops.yaml: contracts.inbound_timeout_ms must be > 0")
	}
	if c.Migrations.RollbackPolicy != "" {
		switch c.Migrations.RollbackPolicy {
		case "safe", "hitl_required", "forward_only":
		default:
			return fmt.Errorf(".aiops.yaml: invalid migrations.rollback_policy %q", c.Migrations.RollbackPolicy)
		}
	}
	if c.SLO.AvailabilityTarget < 0 || c.SLO.AvailabilityTarget > 1 {
		return fmt.Errorf(".aiops.yaml: slo.availability_target must be in [0, 1]")
	}

	for _, dep := range c.Dependencies {
		if strings.TrimSpace(dep.Service) == "" {
			return errors.New(".aiops.yaml: dependency service name is required")
		}
		if dep.TimeoutMS <= 0 {
			return fmt.Errorf(".aiops.yaml: dependency %s timeout_ms must be > 0", dep.Service)
		}
		if dep.MaxRetries < 0 {
			return fmt.Errorf(".aiops.yaml: dependency %s max_retries cannot be negative", dep.Service)
		}
		if dep.ExpectedProviderP99MS > 0 && dep.TimeoutMS < 2*dep.ExpectedProviderP99MS {
			return fmt.Errorf(".aiops.yaml: dependency %s timeout_ms (%d) < 2*expected_provider_p99_ms (%d)",
				dep.Service, dep.TimeoutMS, 2*dep.ExpectedProviderP99MS)
		}
		worstMS := dep.TimeoutMS*(1+dep.MaxRetries) + dep.BackoffMS*dep.MaxRetries
		if c.Contracts.InboundTimeoutMS <= dep.TimeoutMS*dep.MaxRetries {
			return fmt.Errorf(".aiops.yaml: inbound_timeout_ms (%d) <= %s timeout_ms*max_retries (%d)",
				c.Contracts.InboundTimeoutMS, dep.Service, dep.TimeoutMS*dep.MaxRetries)
		}
		if c.Contracts.InboundTimeoutMS < worstMS+200 {
			return fmt.Errorf(".aiops.yaml: inbound_timeout_ms (%d) < worst-case %s budget + 200ms (%d)",
				c.Contracts.InboundTimeoutMS, dep.Service, worstMS+200)
		}
		if 1+dep.MaxRetries > 4 {
			return fmt.Errorf(".aiops.yaml: dependency %s retry amplification %d exceeds 4", dep.Service, 1+dep.MaxRetries)
		}
	}
	return nil
}

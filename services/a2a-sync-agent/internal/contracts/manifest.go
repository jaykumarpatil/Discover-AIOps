// Package contracts provides OpenAPI breaking-change detection via oasdiff,
// .aiops.yaml manifest validation, OpenAPI 3.0.3/3.1.0 subset validation, and
// deterministic timeout/retry-storm amplification budget verification.
package contracts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"
)

// SupportedAPIVersion is the canonical apiVersion for .aiops.yaml manifests.
const SupportedAPIVersion = "aiops.io/v1alpha1"

// FanoutMode controls how a caller's outbound dependencies contribute to its
// worst-case callee execution time.
type FanoutMode string

const (
	// FanoutSerial assumes outbound calls happen sequentially (sum of worst-case times).
	FanoutSerial FanoutMode = "serial"
	// FanoutParallel assumes outbound calls execute concurrently (max of worst-case times).
	FanoutParallel FanoutMode = "parallel"
)

// Manifest mirrors the canonical .aiops.yaml schema defined in 01-research-and-blockers.md §4.10.
type Manifest struct {
	APIVersion   string           `yaml:"apiVersion" json:"apiVersion"`
	Service      ServiceSpec      `yaml:"service" json:"service"`
	Contracts    ContractsSpec    `yaml:"contracts" json:"contracts"`
	Dependencies []DependencySpec `yaml:"dependencies" json:"dependencies"`
	Migrations   MigrationsSpec   `yaml:"migrations,omitempty" json:"migrations,omitempty"`
	SLO          SLOSpec          `yaml:"slo,omitempty" json:"slo,omitempty"`
}

// ServiceSpec identifies the service runtime, ports, and profiling endpoint.
type ServiceSpec struct {
	Name           string `yaml:"name" json:"name"`
	Language       string `yaml:"language" json:"language"` // go | node | java | python
	Port           int    `yaml:"port" json:"port"`
	AdminPort      int    `yaml:"admin_port,omitempty" json:"admin_port,omitempty"`
	ProfilerPath   string `yaml:"profiler_path,omitempty" json:"profiler_path,omitempty"`
	ProfilerSource string `yaml:"profiler_source,omitempty" json:"profiler_source,omitempty"`
	TimeoutMS      int    `yaml:"timeout_ms,omitempty" json:"timeout_ms,omitempty"`
}

// ContractsSpec declares API contract paths and inbound timeout budget.
type ContractsSpec struct {
	OpenAPI          string     `yaml:"openapi,omitempty" json:"openapi,omitempty"`
	AsyncAPI         string     `yaml:"asyncapi,omitempty" json:"asyncapi,omitempty"`
	InboundTimeoutMS int        `yaml:"inbound_timeout_ms" json:"inbound_timeout_ms"`
	FanoutMode       FanoutMode `yaml:"fanout_mode,omitempty" json:"fanout_mode,omitempty"`
}

// DependencySpec declares an outbound service dependency and its timeout/retry budget.
type DependencySpec struct {
	Service               string `yaml:"service" json:"service"`
	Repo                  string `yaml:"repo" json:"repo"`
	TimeoutMS             int    `yaml:"timeout_ms" json:"timeout_ms"`
	MaxRetries            int    `yaml:"max_retries" json:"max_retries"`
	BackoffMS             int    `yaml:"backoff_ms" json:"backoff_ms"`
	ExpectedProviderP99MS int    `yaml:"expected_provider_p99_ms,omitempty" json:"expected_provider_p99_ms,omitempty"`
	Parallel              bool   `yaml:"parallel,omitempty" json:"parallel,omitempty"`
}

// MigrationsSpec declares database migration file globs and rollback safety policy.
type MigrationsSpec struct {
	Paths          []string `yaml:"paths,omitempty" json:"paths,omitempty"`
	RollbackPolicy string   `yaml:"rollback_policy,omitempty" json:"rollback_policy,omitempty"`
}

// SLOSpec declares service availability and latency SLO targets.
type SLOSpec struct {
	AvailabilityTarget float64 `yaml:"availability_target,omitempty" json:"availability_target,omitempty"`
	P99LatencyMS       int     `yaml:"p99_latency_ms,omitempty" json:"p99_latency_ms,omitempty"`
}

// EffectiveInboundTimeoutMS returns the caller's inbound timeout budget in milliseconds,
// falling back to service.timeout_ms when contracts.inbound_timeout_ms is omitted.
func (m Manifest) EffectiveInboundTimeoutMS() int {
	if m.Contracts.InboundTimeoutMS > 0 {
		return m.Contracts.InboundTimeoutMS
	}
	return m.Service.TimeoutMS
}

// EffectiveFanoutMode returns the normalized fan-out mode (defaulting to FanoutSerial).
func (m Manifest) EffectiveFanoutMode() FanoutMode {
	switch FanoutMode(strings.ToLower(strings.TrimSpace(string(m.Contracts.FanoutMode)))) {
	case FanoutParallel:
		return FanoutParallel
	default:
		return FanoutSerial
	}
}

// ParseManifest unmarshals and validates a .aiops.yaml manifest.
func ParseManifest(data []byte) (*Manifest, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("contracts: empty .aiops.yaml manifest")
	}
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("contracts: parse .aiops.yaml: %w", err)
	}
	if err := ValidateManifest(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ValidateManifest checks canonical schema invariants for .aiops.yaml.
func ValidateManifest(m *Manifest) error {
	if m == nil {
		return errors.New("contracts: manifest is nil")
	}
	if m.APIVersion != SupportedAPIVersion {
		return fmt.Errorf("contracts: unsupported apiVersion %q (expected %q)", m.APIVersion, SupportedAPIVersion)
	}
	if strings.TrimSpace(m.Service.Name) == "" {
		return errors.New("contracts: service.name is required")
	}
	lang := strings.ToLower(strings.TrimSpace(m.Service.Language))
	if !slices.Contains([]string{"go", "node", "java", "python"}, lang) {
		return fmt.Errorf("contracts: unsupported service.language %q (allowed: go, node, java, python)", m.Service.Language)
	}
	if m.Service.Port <= 0 || m.Service.Port > 65535 {
		return fmt.Errorf("contracts: invalid service.port %d", m.Service.Port)
	}
	if m.EffectiveInboundTimeoutMS() <= 0 {
		return fmt.Errorf("contracts: service %q must set contracts.inbound_timeout_ms > 0", m.Service.Name)
	}
	if mode := strings.ToLower(strings.TrimSpace(string(m.Contracts.FanoutMode))); mode != "" && mode != string(FanoutSerial) && mode != string(FanoutParallel) {
		return fmt.Errorf("contracts: unsupported contracts.fanout_mode %q (allowed: serial, parallel)", m.Contracts.FanoutMode)
	}
	if pol := strings.TrimSpace(m.Migrations.RollbackPolicy); pol != "" &&
		!slices.Contains([]string{"safe", "hitl_required", "forward_only"}, pol) {
		return fmt.Errorf("contracts: unsupported migrations.rollback_policy %q", pol)
	}
	seen := make(map[string]struct{}, len(m.Dependencies))
	for i, dep := range m.Dependencies {
		if strings.TrimSpace(dep.Service) == "" {
			return fmt.Errorf("contracts: dependencies[%d].service is required", i)
		}
		if _, dup := seen[dep.Service]; dup {
			return fmt.Errorf("contracts: duplicate dependency %q in service %q", dep.Service, m.Service.Name)
		}
		seen[dep.Service] = struct{}{}
		if dep.TimeoutMS <= 0 {
			return fmt.Errorf("contracts: dependency %q in %q must have timeout_ms > 0", dep.Service, m.Service.Name)
		}
		if dep.MaxRetries < 0 {
			return fmt.Errorf("contracts: dependency %q in %q must have max_retries >= 0", dep.Service, m.Service.Name)
		}
		if dep.BackoffMS < 0 {
			return fmt.Errorf("contracts: dependency %q in %q must have backoff_ms >= 0", dep.Service, m.Service.Name)
		}
	}
	return nil
}

// ParseRepoFullName splits "owner/repo" into (owner, repo). If no slash is
// present, defaultOwner is returned as owner.
func ParseRepoFullName(fullName, defaultOwner string) (string, string) {
	trimmed := strings.TrimSpace(fullName)
	if owner, repo, ok := strings.Cut(trimmed, "/"); ok {
		return strings.TrimSpace(owner), strings.TrimSpace(repo)
	}
	if defaultOwner == "" {
		defaultOwner = "admin"
	}
	return defaultOwner, trimmed
}

// ValidateOpenAPISubset verifies that specBytes parses cleanly with kin-openapi
// and adheres to the B-08 OpenAPI 3.0.3 / 3.1.0 compatible subset (forbidding
// $dynamicRef, $dynamicAnchor, and components.pathItems).
func ValidateOpenAPISubset(ctx context.Context, specBytes []byte) error {
	if len(bytes.TrimSpace(specBytes)) == 0 {
		return errors.New("contracts: empty OpenAPI specification")
	}
	var raw map[string]any
	if err := yaml.Unmarshal(specBytes, &raw); err != nil {
		return fmt.Errorf("contracts: parse OpenAPI YAML: %w", err)
	}
	if err := checkForbiddenOpenAPI31Features(raw, ""); err != nil {
		return err
	}

	loader := openapi3.NewLoader()
	loader.Context = ctx
	doc, err := loader.LoadFromData(specBytes)
	if err != nil {
		return fmt.Errorf("contracts: load OpenAPI spec: %w", err)
	}
	if err := doc.Validate(ctx); err != nil {
		return fmt.Errorf("contracts: validate OpenAPI spec: %w", err)
	}
	return nil
}

func checkForbiddenOpenAPI31Features(node any, path string) error {
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			nextPath := k
			if path != "" {
				nextPath = path + "." + k
			}
			if k == "$dynamicRef" || k == "$dynamicAnchor" {
				return fmt.Errorf("contracts: forbidden OpenAPI 3.1 feature %q at %s (B-08 subset violation)", k, nextPath)
			}
			if path == "components" && k == "pathItems" {
				return fmt.Errorf("contracts: forbidden OpenAPI 3.1 feature components.pathItems (B-08 subset violation)")
			}
			if err := checkForbiddenOpenAPI31Features(child, nextPath); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range v {
			if err := checkForbiddenOpenAPI31Features(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

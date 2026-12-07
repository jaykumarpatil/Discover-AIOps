package contracts

import (
	"context"
	"fmt"
	"sort"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/oasdiff/oasdiff/checker"
	"github.com/oasdiff/oasdiff/diff"
	"github.com/oasdiff/oasdiff/load"
)

// ChangeSeverity classifies an OpenAPI diff finding.
type ChangeSeverity string

const (
	SeverityBreaking ChangeSeverity = "ERR"
	SeverityWarning  ChangeSeverity = "WARN"
	SeverityInfo     ChangeSeverity = "INFO"
)

// ContractChange represents a single structured finding produced by oasdiff.
type ContractChange struct {
	ID          string         `json:"id"`
	Severity    ChangeSeverity `json:"severity"`
	Breaking    bool           `json:"breaking"`
	Operation   string         `json:"operation,omitempty"`
	OperationID string         `json:"operation_id,omitempty"`
	Path        string         `json:"path,omitempty"`
	Section     string         `json:"section,omitempty"`
	Message     string         `json:"message"`
}

// DiffReport summarizes the backward-compatibility analysis between a base and
// revision OpenAPI specification.
type DiffReport struct {
	Service            string           `json:"service,omitempty"`
	BaseRef            string           `json:"base_ref,omitempty"`
	RevisionRef        string           `json:"revision_ref,omitempty"`
	HasBreakingChanges bool             `json:"has_breaking_changes"`
	BreakingCount      int              `json:"breaking_count"`
	WarningCount       int              `json:"warning_count"`
	NonBreakingCount   int              `json:"non_breaking_count"`
	BreakingChanges    []ContractChange `json:"breaking_changes,omitempty"`
	Warnings           []ContractChange `json:"warnings,omitempty"`
	NonBreakingChanges []ContractChange `json:"non_breaking_changes,omitempty"`
}

// Detector executes OpenAPI backward-compatibility diff checks using oasdiff.
type Detector struct {
	localizer checker.Localizer
}

// NewDetector constructs an OpenAPI breaking-change Detector.
func NewDetector() *Detector {
	return &Detector{
		localizer: checker.NewDefaultLocalizer(),
	}
}

// CompareSpecs compares baseSpec and revisionSpec using oasdiff with a properly
// initialized diff.NewConfig() (NEVER &diff.Config{}, per 01-research-and-blockers.md §2.2).
func (d *Detector) CompareSpecs(ctx context.Context, baseSpec, revisionSpec []byte, baseName, revisionName string) (*DiffReport, error) {
	if err := ValidateOpenAPISubset(ctx, baseSpec); err != nil {
		return nil, fmt.Errorf("base spec invalid: %w", err)
	}
	if err := ValidateOpenAPISubset(ctx, revisionSpec); err != nil {
		return nil, fmt.Errorf("revision spec invalid: %w", err)
	}

	if baseName == "" {
		baseName = "base/openapi.yaml"
	}
	if revisionName == "" {
		revisionName = "revision/openapi.yaml"
	}

	baseLoader := openapi3.NewLoader()
	baseLoader.Context = ctx
	baseInfo, err := load.NewSpecInfoFromData(baseLoader, baseSpec, baseName,
		load.WithFlattenAllOf(),
		load.WithFlattenParams(),
		load.WithLowercaseHeaders(),
	)
	if err != nil {
		return nil, fmt.Errorf("contracts: load base spec for oasdiff: %w", err)
	}

	revLoader := openapi3.NewLoader()
	revLoader.Context = ctx
	revInfo, err := load.NewSpecInfoFromData(revLoader, revisionSpec, revisionName,
		load.WithFlattenAllOf(),
		load.WithFlattenParams(),
		load.WithLowercaseHeaders(),
	)
	if err != nil {
		return nil, fmt.Errorf("contracts: load revision spec for oasdiff: %w", err)
	}

	// CRITICAL (01 §2.2): Always initialize via diff.NewConfig(), never &diff.Config{}.
	diffCfg := newBreakingDiffConfig()
	diffRes, opsSources, err := diff.GetPathsDiff(diffCfg, []*load.SpecInfo{baseInfo}, []*load.SpecInfo{revInfo})
	if err != nil {
		return nil, fmt.Errorf("contracts: compute OpenAPI paths diff: %w", err)
	}

	checkCfg := checker.NewConfig(checker.GetAllChecks())
	allChanges := checker.CheckBackwardCompatibilityUntilLevel(checkCfg, diffRes, opsSources, checker.INFO)

	report := &DiffReport{
		BaseRef:     baseName,
		RevisionRef: revisionName,
	}

	loc := d.localizer
	if loc == nil {
		loc = checker.NewDefaultLocalizer()
	}

	for _, ch := range allChanges {
		entry := ContractChange{
			ID:          ch.GetId(),
			Breaking:    ch.IsBreaking(),
			Operation:   ch.GetOperation(),
			OperationID: ch.GetOperationId(),
			Path:        ch.GetPath(),
			Section:     ch.GetSection(),
			Message:     ch.GetUncolorizedText(loc),
		}
		switch ch.GetLevel() {
		case checker.ERR:
			entry.Severity = SeverityBreaking
			entry.Breaking = true
			report.BreakingChanges = append(report.BreakingChanges, entry)
		case checker.WARN:
			entry.Severity = SeverityWarning
			report.Warnings = append(report.Warnings, entry)
		default:
			entry.Severity = SeverityInfo
			report.NonBreakingChanges = append(report.NonBreakingChanges, entry)
		}
	}

	sortChanges(report.BreakingChanges)
	sortChanges(report.Warnings)
	sortChanges(report.NonBreakingChanges)

	report.BreakingCount = len(report.BreakingChanges)
	report.WarningCount = len(report.Warnings)
	report.NonBreakingCount = len(report.NonBreakingChanges)
	report.HasBreakingChanges = report.BreakingCount > 0
	return report, nil
}

// newBreakingDiffConfig initializes a safe oasdiff diff.Config via diff.NewConfig()
// so internal StringSet maps are always initialized and never nil.
func newBreakingDiffConfig() *diff.Config {
	cfg := diff.NewConfig()
	cfg.IncludePathParams = false
	return cfg
}

func sortChanges(changes []ContractChange) {
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Path != changes[j].Path {
			return changes[i].Path < changes[j].Path
		}
		if changes[i].Operation != changes[j].Operation {
			return changes[i].Operation < changes[j].Operation
		}
		if changes[i].ID != changes[j].ID {
			return changes[i].ID < changes[j].ID
		}
		return changes[i].Message < changes[j].Message
	})
}

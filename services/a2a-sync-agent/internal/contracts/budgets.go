package contracts

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
)

// Canonical error code and budget constants (01-research-and-blockers.md §4.10 & §4.12).
const (
	ErrorCodeTimeoutBudgetViolation = "TIMEOUT_BUDGET_VIOLATION"
	DefaultHeadroomMS               = 200
	MaxRetryAmplification           = 4
)

// BudgetViolation describes a single timeout headroom, tail-latency, or retry-storm
// amplification violation.
type BudgetViolation struct {
	Code       string   `json:"code"` // Always TIMEOUT_BUDGET_VIOLATION
	Rule       string   `json:"rule"` // "baseline_floor" | "per_hop_headroom" | "fanout_headroom" | "provider_p99_margin" | "retry_amplification"
	Service    string   `json:"service"`
	Dependency string   `json:"dependency,omitempty"`
	Path       []string `json:"path,omitempty"`
	Actual     int      `json:"actual"`
	Limit      int      `json:"limit"`
	Message    string   `json:"message"`
}

// PathAmplification records the end-to-end retry amplification factor A(P) = prod(1 + max_retries)
// along a directed path through the polyglot DAG.
type PathAmplification struct {
	Path          []string `json:"path"`
	Amplification int      `json:"amplification"`
	Compliant     bool     `json:"compliant"`
}

// HopBudgetSummary captures deterministic worst-case timing calculations for edge U -> D.
type HopBudgetSummary struct {
	Caller              string `json:"caller"`
	Callee              string `json:"callee"`
	CallerInboundMS     int    `json:"caller_inbound_ms"`
	CalleeTimeoutMS     int    `json:"callee_timeout_ms"`
	MaxRetries          int    `json:"max_retries"`
	BackoffMS           int    `json:"backoff_ms"`
	ExpectedProviderP99 int    `json:"expected_provider_p99_ms,omitempty"`
	WorstCaseMS         int    `json:"worst_case_ms"`
	Compliant           bool   `json:"compliant"`
}

// BudgetReport is the complete timeout & retry-storm evaluation result across
// one or more service manifests.
type BudgetReport struct {
	Compliant         bool                `json:"compliant"`
	ErrorCode         string              `json:"error_code,omitempty"`
	HTTPStatus        int                 `json:"http_status"`
	MaxAmplification  int                 `json:"max_amplification"`
	Hops              []HopBudgetSummary  `json:"hops,omitempty"`
	Paths             []PathAmplification `json:"paths,omitempty"`
	Violations        []BudgetViolation   `json:"violations,omitempty"`
}

// BudgetError wraps a failed BudgetReport as a structured Go error carrying
// canonical code TIMEOUT_BUDGET_VIOLATION and HTTP 422 status.
type BudgetError struct {
	Code       string            `json:"code"`
	HTTPStatus int               `json:"http_status"`
	Report     *BudgetReport     `json:"report"`
	Violations []BudgetViolation `json:"violations"`
}

func (e *BudgetError) Error() string {
	if e == nil || len(e.Violations) == 0 {
		return ErrorCodeTimeoutBudgetViolation
	}
	msgs := make([]string, 0, len(e.Violations))
	for _, v := range e.Violations {
		msgs = append(msgs, v.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, strings.Join(msgs, "; "))
}

// WorstCaseCalleeTimeMS computes:
//
//	T_worst(U -> D) = timeout_ms * (1 + max_retries) + (backoff_ms * max_retries)
func WorstCaseCalleeTimeMS(dep DependencySpec) int {
	return dep.TimeoutMS*(1+dep.MaxRetries) + (dep.BackoffMS * dep.MaxRetries)
}

// EvaluateManifestBudgets evaluates per-hop and fan-out timeout budgets for a
// single service manifest.
func EvaluateManifestBudgets(m *Manifest) (*BudgetReport, error) {
	if m == nil {
		return nil, fmt.Errorf("contracts: manifest is nil")
	}
	return EvaluateGraphBudgets(map[string]*Manifest{m.Service.Name: m})
}

// EvaluateGraphBudgets evaluates all per-hop timeout headroom rules (serial and
// parallel fan-out), tail-latency safety margins, and end-to-end retry-storm
// amplification A(P) = prod(1 + max_retries) <= 4 across every directed path in
// the polyglot service DAG.
//
// When any violation is detected, both the populated *BudgetReport and a
// *BudgetError (code TIMEOUT_BUDGET_VIOLATION, HTTP 422) are returned.
func EvaluateGraphBudgets(manifests map[string]*Manifest) (*BudgetReport, error) {
	report := &BudgetReport{
		Compliant:  true,
		HTTPStatus: http.StatusOK,
	}

	names := make([]string, 0, len(manifests))
	for name := range manifests {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		m := manifests[name]
		if m == nil {
			continue
		}
		inbound := m.EffectiveInboundTimeoutMS()
		fanoutMode := m.EffectiveFanoutMode()

		var serialSum int
		var parallelMax int
		hasParallel := false
		hasSerial := false

		for _, dep := range m.Dependencies {
			worst := WorstCaseCalleeTimeMS(dep)
			hopOK := true

			// Rule 1: Hard baseline floor: U.inbound_timeout_ms <= D.timeout_ms * max_retries
			if dep.MaxRetries > 0 && inbound <= dep.TimeoutMS*dep.MaxRetries {
				hopOK = false
				report.Violations = append(report.Violations, BudgetViolation{
					Code:       ErrorCodeTimeoutBudgetViolation,
					Rule:       "baseline_floor",
					Service:    m.Service.Name,
					Dependency: dep.Service,
					Actual:     inbound,
					Limit:      dep.TimeoutMS * dep.MaxRetries,
					Message: fmt.Sprintf(
						"%s -> %s violates hard baseline floor: inbound_timeout_ms (%dms) <= timeout_ms*max_retries (%dms)",
						m.Service.Name, dep.Service, inbound, dep.TimeoutMS*dep.MaxRetries,
					),
				})
			}

			// Rule 2: Per-hop headroom: U.inbound_timeout_ms < T_worst(U -> D) + 200ms
			requiredHop := worst + DefaultHeadroomMS
			if inbound < requiredHop {
				hopOK = false
				report.Violations = append(report.Violations, BudgetViolation{
					Code:       ErrorCodeTimeoutBudgetViolation,
					Rule:       "per_hop_headroom",
					Service:    m.Service.Name,
					Dependency: dep.Service,
					Actual:     inbound,
					Limit:      requiredHop,
					Message: fmt.Sprintf(
						"%s -> %s violates timeout headroom: inbound_timeout_ms (%dms) < T_worst (%dms) + %dms (%dms)",
						m.Service.Name, dep.Service, inbound, worst, DefaultHeadroomMS, requiredHop,
					),
				})
			}

			// Rule 3: Provider tail-latency margin: D.timeout_ms < 2 * D.expected_provider_p99_ms
			if dep.ExpectedProviderP99MS > 0 && dep.TimeoutMS < 2*dep.ExpectedProviderP99MS {
				hopOK = false
				report.Violations = append(report.Violations, BudgetViolation{
					Code:       ErrorCodeTimeoutBudgetViolation,
					Rule:       "provider_p99_margin",
					Service:    m.Service.Name,
					Dependency: dep.Service,
					Actual:     dep.TimeoutMS,
					Limit:      2 * dep.ExpectedProviderP99MS,
					Message: fmt.Sprintf(
						"%s -> %s violates provider p99 margin: timeout_ms (%dms) < 2*expected_provider_p99_ms (%dms)",
						m.Service.Name, dep.Service, dep.TimeoutMS, 2*dep.ExpectedProviderP99MS,
					),
				})
			}

			if fanoutMode == FanoutParallel || dep.Parallel {
				hasParallel = true
				if worst > parallelMax {
					parallelMax = worst
				}
			} else {
				hasSerial = true
				serialSum += worst
			}

			report.Hops = append(report.Hops, HopBudgetSummary{
				Caller:              m.Service.Name,
				Callee:              dep.Service,
				CallerInboundMS:     inbound,
				CalleeTimeoutMS:     dep.TimeoutMS,
				MaxRetries:          dep.MaxRetries,
				BackoffMS:           dep.BackoffMS,
				ExpectedProviderP99: dep.ExpectedProviderP99MS,
				WorstCaseMS:         worst,
				Compliant:           hopOK,
			})
		}

		// Rule 4: Aggregate fan-out headroom (serial sum + parallel wave max + 200ms).
		if len(m.Dependencies) > 1 {
			var aggregateWorst int
			var modeLabel string
			switch {
			case fanoutMode == FanoutParallel && !hasSerial:
				aggregateWorst = parallelMax
				modeLabel = "parallel"
			case !hasParallel:
				aggregateWorst = serialSum
				modeLabel = "serial"
			default:
				aggregateWorst = serialSum + parallelMax
				modeLabel = "mixed"
			}
			requiredAgg := aggregateWorst + DefaultHeadroomMS
			if inbound < requiredAgg {
				report.Violations = append(report.Violations, BudgetViolation{
					Code:    ErrorCodeTimeoutBudgetViolation,
					Rule:    "fanout_headroom",
					Service: m.Service.Name,
					Actual:  inbound,
					Limit:   requiredAgg,
					Message: fmt.Sprintf(
						"%s violates %s fan-out headroom: inbound_timeout_ms (%dms) < aggregate_worst (%dms) + %dms (%dms)",
						m.Service.Name, modeLabel, inbound, aggregateWorst, DefaultHeadroomMS, requiredAgg,
					),
				})
			}
		}
	}

	// Rule 5: End-to-end retry amplification A(P) = prod(1 + max_retries) <= 4
	// across every directed path in the polyglot DAG.
	evaluateRetryAmplification(manifests, names, report)

	if len(report.Violations) > 0 {
		report.Compliant = false
		report.ErrorCode = ErrorCodeTimeoutBudgetViolation
		report.HTTPStatus = http.StatusUnprocessableEntity
		return report, &BudgetError{
			Code:       ErrorCodeTimeoutBudgetViolation,
			HTTPStatus: http.StatusUnprocessableEntity,
			Report:     report,
			Violations: report.Violations,
		}
	}
	return report, nil
}

func evaluateRetryAmplification(manifests map[string]*Manifest, sortedNames []string, report *BudgetReport) {
	// Identify all directed paths starting from every node that has at least one outbound dependency.
	// To avoid redundant sub-path noise while still checking every maximal path, start from nodes
	// with no incoming edges OR check all maximal paths; checking from roots (in-degree 0) plus any
	// node in a cycle guarantees every path is covered.
	inDegree := make(map[string]int, len(manifests))
	for _, name := range sortedNames {
		if _, exists := inDegree[name]; !exists {
			inDegree[name] = 0
		}
		if m := manifests[name]; m != nil {
			for _, dep := range m.Dependencies {
				inDegree[dep.Service]++
			}
		}
	}

	roots := make([]string, 0, len(sortedNames))
	for _, name := range sortedNames {
		if inDegree[name] == 0 {
			roots = append(roots, name)
		}
	}
	if len(roots) == 0 {
		roots = sortedNames
	}

	var dfs func(curr string, path []string, visited map[string]bool, amp int)
	dfs = func(curr string, path []string, visited map[string]bool, amp int) {
		m := manifests[curr]
		if m == nil || len(m.Dependencies) == 0 {
			if len(path) >= 2 {
				recordPathAmplification(path, amp, report)
			}
			return
		}

		deps := append([]DependencySpec(nil), m.Dependencies...)
		sort.Slice(deps, func(i, j int) bool { return deps[i].Service < deps[j].Service })

		for _, dep := range deps {
			nextAmp := amp * (1 + dep.MaxRetries)
			nextPath := append(append([]string(nil), path...), dep.Service)
			if visited[dep.Service] {
				// Cycle detected; evaluate amplification accumulated so far without infinite recursion.
				recordPathAmplification(nextPath, nextAmp, report)
				continue
			}
			visited[dep.Service] = true
			dfs(dep.Service, nextPath, visited, nextAmp)
			delete(visited, dep.Service)
		}
	}

	for _, root := range roots {
		visited := map[string]bool{root: true}
		dfs(root, []string{root}, visited, 1)
	}
}

func recordPathAmplification(path []string, amp int, report *BudgetReport) {
	if amp > report.MaxAmplification {
		report.MaxAmplification = amp
	}
	compliant := amp <= MaxRetryAmplification
	pathCopy := append([]string(nil), path...)
	report.Paths = append(report.Paths, PathAmplification{
		Path:          pathCopy,
		Amplification: amp,
		Compliant:     compliant,
	})
	if !compliant {
		report.Violations = append(report.Violations, BudgetViolation{
			Code:    ErrorCodeTimeoutBudgetViolation,
			Rule:    "retry_amplification",
			Service: pathCopy[0],
			Path:    pathCopy,
			Actual:  amp,
			Limit:   MaxRetryAmplification,
			Message: fmt.Sprintf(
				"path %s exceeds retry amplification cap: A(P)=%d > %d",
				strings.Join(pathCopy, " -> "), amp, MaxRetryAmplification,
			),
		})
	}
}

// Package finops implements the strictly read-only Polyglot FinOps Right-Sizing
// engine querying VictoriaMetrics P95 CPU & Memory usage (telemetry.PromClient)
// plus Java Micrometer JVM heap metrics (jvm_memory_used_bytes) across Go, Node,
// Java, and Python services.
//
// Strictly read-only: emits RightSizeRecommendation payloads for adk-orchestrator
// to open PRs — incident-engine NEVER opens PRs or mutates Kubernetes workloads.
package finops

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
)

// Transparent cloud compute unit rates (USD / month = 730 hours) for deterministic savings math.
const (
	HoursPerMonth     = 730.0
	USDPerVCPUHour    = 0.0425 // ~$31.025 / vCPU-month
	USDPerGiBHour     = 0.0052 // ~$3.796 / GiB-month
	DefaultLookback   = "24h"
	MiB               = 1024 * 1024
	GiB               = 1024 * MiB
)

// WorkloadSpec describes the current Kubernetes resource allocation of a polyglot service.
type WorkloadSpec struct {
	Env              string                    `json:"env"`
	Owner            string                    `json:"owner"`
	Repo             string                    `json:"repo"`
	Service          string                    `json:"service"`
	Language         telemetry.RuntimeLanguage `json:"language"` // go | node | java | python
	Replicas         int32                     `json:"replicas"`
	CurrentCPUReqM   int64                     `json:"current_cpu_request_m"` // millicores
	CurrentCPULimM   int64                     `json:"current_cpu_limit_m"`
	CurrentMemReqMiB int64                     `json:"current_memory_request_mib"`
	CurrentMemLimMiB int64                     `json:"current_memory_limit_mib"`
	LookbackWindow   string                    `json:"lookback_window,omitempty"` // default "24h"
}

// ResourceQuantities holds Kubernetes resource request/limit strings and raw values.
type ResourceQuantities struct {
	CPURequestMillicores int64  `json:"cpu_request_millicores"`
	CPULimitMillicores   int64  `json:"cpu_limit_millicores"`
	MemoryRequestMiB     int64  `json:"memory_request_mib"`
	MemoryLimitMiB       int64  `json:"memory_limit_mib"`
	CPURequestK8s        string `json:"cpu_request"`    // e.g. "150m"
	CPULimitK8s          string `json:"cpu_limit"`      // e.g. "300m"
	MemoryRequestK8s     string `json:"memory_request"` // e.g. "256Mi"
	MemoryLimitK8s       string `json:"memory_limit"`   // e.g. "512Mi"
}

// RightSizeRecommendation is the strictly read-only FinOps recommendation emitted
// by incident-engine for adk-orchestrator to open a K8s resource-tuning PR.
type RightSizeRecommendation struct {
	Env                        string                    `json:"env"`
	Owner                      string                    `json:"owner"`
	Repo                       string                    `json:"repo"`
	Service                    string                    `json:"service"`
	Language                   telemetry.RuntimeLanguage `json:"language"`
	Replicas                   int32                     `json:"replicas"`
	ObservedP95CPUMillicores   float64                   `json:"observed_p95_cpu_millicores"`
	ObservedP95MemoryMiB       float64                   `json:"observed_p95_memory_mib"`
	ObservedP95JVMHeapMiB      float64                   `json:"observed_p95_jvm_heap_mib,omitempty"`
	RecommendedJVMOpts         string                    `json:"recommended_jvm_opts,omitempty"`
	Current                    ResourceQuantities        `json:"current"`
	Recommended                ResourceQuantities        `json:"recommended"`
	CurrentMonthlyUSD          float64                   `json:"current_monthly_usd"`
	RecommendedMonthlyUSD      float64                   `json:"recommended_monthly_usd"`
	EstimatedMonthlySavingsUSD float64                   `json:"estimated_monthly_savings_usd"`
	Action                     string                    `json:"action"` // "downsize" | "upsize" | "right_sized"
	Rationale                  string                    `json:"rationale"`
	ReadOnlyNote               string                    `json:"read_only_note"`
	ComputedAt                 time.Time                 `json:"computed_at"`
}

// Advisor queries VictoriaMetrics P95 resource metrics + Java Micrometer JVM heap
// and produces right-sized Kubernetes requests/limits and monthly USD savings.
type Advisor struct {
	prom *telemetry.PromClient
}

// NewAdvisor creates a FinOps Advisor backed by telemetry.PromClient.
func NewAdvisor(prom *telemetry.PromClient) *Advisor {
	return &Advisor{prom: prom}
}

// AnalyzeService queries VictoriaMetrics for P95 CPU, P95 container working-set
// memory, and (for Java) P95 Micrometer JVM heap usage (jvm_memory_used_bytes)
// and computes a deterministic RightSizeRecommendation.
func (a *Advisor) AnalyzeService(ctx context.Context, spec WorkloadSpec) (*RightSizeRecommendation, error) {
	if a == nil || a.prom == nil {
		return nil, fmt.Errorf("finops: telemetry.PromClient is required")
	}
	svc := strings.TrimSpace(spec.Service)
	if svc == "" {
		svc = strings.TrimSpace(spec.Repo)
	}
	if svc == "" {
		return nil, fmt.Errorf("finops: service or repo is required")
	}
	env := strings.TrimSpace(spec.Env)
	if env == "" {
		env = "dev"
	}
	window := strings.TrimSpace(spec.LookbackWindow)
	if window == "" {
		window = DefaultLookback
	}
	replicas := spec.Replicas
	if replicas <= 0 {
		replicas = 1
	}

	now := time.Now().UTC()

	// 1. Query P95 CPU usage (cores -> millicores) from VictoriaMetrics.
	cpuQuery := fmt.Sprintf(
		`quantile_over_time(0.95, sum by (namespace, pod) (rate(container_cpu_usage_seconds_total{namespace=%q,pod=~"%s.*"}[5m]))[%s:5m])`,
		env, svc, window,
	)
	p95CPUCores, _, err := a.prom.QueryScalar(ctx, cpuQuery, now)
	if err != nil {
		return nil, fmt.Errorf("finops: query P95 CPU for %s: %w", svc, err)
	}
	p95CPUM := p95CPUCores * 1000.0

	// 2. Query P95 container working-set memory (bytes -> MiB) from VictoriaMetrics.
	memQuery := fmt.Sprintf(
		`quantile_over_time(0.95, max by (namespace, pod) (container_memory_working_set_bytes{namespace=%q,pod=~"%s.*"})[%s:5m])`,
		env, svc, window,
	)
	p95MemBytes, _, err := a.prom.QueryScalar(ctx, memQuery, now)
	if err != nil {
		return nil, fmt.Errorf("finops: query P95 memory for %s: %w", svc, err)
	}
	p95MemMiB := p95MemBytes / float64(MiB)

	// 3. For Java workloads, also query Micrometer JVM heap usage (jvm_memory_used_bytes{area="heap"}).
	var p95JVMHeapMiB float64
	if spec.Language == telemetry.LangJava {
		jvmQuery := fmt.Sprintf(
			`quantile_over_time(0.95, sum by (namespace, pod) (jvm_memory_used_bytes{namespace=%q,pod=~"%s.*",area="heap"})[%s:5m])`,
			env, svc, window,
		)
		jvmBytes, _, jvmErr := a.prom.QueryScalar(ctx, jvmQuery, now)
		if jvmErr != nil {
			return nil, fmt.Errorf("finops: query P95 JVM heap for %s: %w", svc, jvmErr)
		}
		p95JVMHeapMiB = jvmBytes / float64(MiB)
	}

	return ComputeRecommendation(spec, p95CPUM, p95MemMiB, p95JVMHeapMiB, now), nil
}

// ComputeRecommendation performs pure deterministic Polyglot FinOps right-sizing
// math given observed P95 CPU (millicores), P95 RSS/working-set memory (MiB),
// and (for Java) P95 Micrometer JVM heap (MiB).
func ComputeRecommendation(spec WorkloadSpec, p95CPUM, p95MemMiB, p95JVMHeapMiB float64, now time.Time) *RightSizeRecommendation {
	svc := strings.TrimSpace(spec.Service)
	if svc == "" {
		svc = spec.Repo
	}
	replicas := spec.Replicas
	if replicas <= 0 {
		replicas = 1
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	// Runtime-tailored safety floors, request headroom, and burst limit multipliers.
	var (
		minCPUM      int64
		minMemMiB    int64
		cpuHeadroom  float64
		memHeadroom  float64
		cpuBurstMult float64
		memBurstMult float64
		jvmOpts      string
	)
	switch spec.Language {
	case telemetry.LangGo:
		minCPUM, minMemMiB = 50, 64
		cpuHeadroom, memHeadroom = 1.25, 1.30
		cpuBurstMult, memBurstMult = 2.0, 1.5
	case telemetry.LangNode:
		minCPUM, minMemMiB = 100, 128
		cpuHeadroom, memHeadroom = 1.30, 1.35
		cpuBurstMult, memBurstMult = 2.0, 1.5
	case telemetry.LangJava:
		// Java needs metaspace + direct-buffer + code-cache headroom above heap!
		minCPUM, minMemMiB = 200, 384
		cpuHeadroom, memHeadroom = 1.35, 1.40
		cpuBurstMult, memBurstMult = 2.0, 1.35
	case telemetry.LangPython:
		minCPUM, minMemMiB = 100, 192
		cpuHeadroom, memHeadroom = 1.30, 1.35
		cpuBurstMult, memBurstMult = 2.0, 1.5
	default:
		minCPUM, minMemMiB = 100, 128
		cpuHeadroom, memHeadroom = 1.30, 1.35
		cpuBurstMult, memBurstMult = 2.0, 1.5
	}

	effectiveMemMiB := p95MemMiB
	if spec.Language == telemetry.LangJava && p95JVMHeapMiB > 0 {
		// Reserve ~35% non-heap (metaspace/stack/GC overhead) so heap stays <= 75% of container limit.
		jvmTotalEstimateMiB := p95JVMHeapMiB / 0.70
		if jvmTotalEstimateMiB > effectiveMemMiB {
			effectiveMemMiB = jvmTotalEstimateMiB
		}
	}

	recCPUReqM := roundUpStep(int64(math.Ceil(p95CPUM*cpuHeadroom)), 25, minCPUM)
	recCPULimM := roundUpStep(int64(math.Ceil(float64(recCPUReqM)*cpuBurstMult)), 50, recCPUReqM)
	recMemReqMiB := roundUpStep(int64(math.Ceil(effectiveMemMiB*memHeadroom)), 32, minMemMiB)
	recMemLimMiB := roundUpStep(int64(math.Ceil(float64(recMemReqMiB)*memBurstMult)), 64, recMemReqMiB)

	if spec.Language == telemetry.LangJava {
		jvmOpts = fmt.Sprintf("-XX:MaxRAMPercentage=75.0 -XX:InitialRAMPercentage=50.0 # container limit %dMi (observed P95 heap %.0fMi)", recMemLimMiB, p95JVMHeapMiB)
	}

	current := makeQuantities(spec.CurrentCPUReqM, spec.CurrentCPULimM, spec.CurrentMemReqMiB, spec.CurrentMemLimMiB)
	recommended := makeQuantities(recCPUReqM, recCPULimM, recMemReqMiB, recMemLimMiB)

	curMonthly := estimateMonthlyUSD(current.CPURequestMillicores, current.MemoryRequestMiB, replicas)
	recMonthly := estimateMonthlyUSD(recommended.CPURequestMillicores, recommended.MemoryRequestMiB, replicas)
	savings := round2(curMonthly - recMonthly)

	action := "right_sized"
	rationale := fmt.Sprintf("P95 CPU=%.0fm and P95 Mem=%.0fMi align with current requests.", p95CPUM, p95MemMiB)
	switch {
	case savings >= 1.0:
		action = "downsize"
		rationale = fmt.Sprintf("Over-provisioned %s workload (P95 CPU=%.0fm, P95 Mem=%.0fMi): downsizing requests saves $%.2f/mo across %d replicas.",
			spec.Language, p95CPUM, p95MemMiB, savings, replicas)
	case savings <= -1.0:
		action = "upsize"
		rationale = fmt.Sprintf("Under-provisioned %s workload (P95 CPU=%.0fm, P95 Mem=%.0fMi): upsizing requests prevents throttling/OOM (+$%.2f/mo across %d replicas).",
			spec.Language, p95CPUM, p95MemMiB, -savings, replicas)
	}
	if spec.Language == telemetry.LangJava && p95JVMHeapMiB > 0 {
		rationale += fmt.Sprintf(" Java Micrometer P95 heap=%.0fMi factored into non-heap container headroom.", p95JVMHeapMiB)
	}

	return &RightSizeRecommendation{
		Env:                        spec.Env,
		Owner:                      spec.Owner,
		Repo:                       spec.Repo,
		Service:                    svc,
		Language:                   spec.Language,
		Replicas:                   replicas,
		ObservedP95CPUMillicores:   round2(p95CPUM),
		ObservedP95MemoryMiB:       round2(p95MemMiB),
		ObservedP95JVMHeapMiB:      round2(p95JVMHeapMiB),
		RecommendedJVMOpts:         jvmOpts,
		Current:                    current,
		Recommended:                recommended,
		CurrentMonthlyUSD:          round2(curMonthly),
		RecommendedMonthlyUSD:      round2(recMonthly),
		EstimatedMonthlySavingsUSD: savings,
		Action:                     action,
		Rationale:                  rationale,
		ReadOnlyNote:               "Strictly read-only recommendation from incident-engine; delegate PR creation to adk-orchestrator.",
		ComputedAt:                 now,
	}
}

func makeQuantities(cpuReq, cpuLim, memReq, memLim int64) ResourceQuantities {
	return ResourceQuantities{
		CPURequestMillicores: cpuReq,
		CPULimitMillicores:   cpuLim,
		MemoryRequestMiB:     memReq,
		MemoryLimitMiB:       memLim,
		CPURequestK8s:        fmt.Sprintf("%dm", cpuReq),
		CPULimitK8s:          fmt.Sprintf("%dm", cpuLim),
		MemoryRequestK8s:     fmt.Sprintf("%dMi", memReq),
		MemoryLimitK8s:       fmt.Sprintf("%dMi", memLim),
	}
}

func estimateMonthlyUSD(cpuReqM, memReqMiB int64, replicas int32) float64 {
	vcpus := float64(cpuReqM) / 1000.0
	gibs := float64(memReqMiB) / 1024.0
	perPod := (vcpus*USDPerVCPUHour + gibs*USDPerGiBHour) * HoursPerMonth
	return perPod * float64(replicas)
}

func roundUpStep(val, step, floor int64) int64 {
	if val < floor {
		val = floor
	}
	if step <= 1 {
		return val
	}
	rem := val % step
	if rem == 0 {
		return val
	}
	return val + (step - rem)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

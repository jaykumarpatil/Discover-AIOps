package telemetry

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// ServiceTrafficEdge describes east-west service traffic telemetry between two services.
type ServiceTrafficEdge struct {
	SourceService  string  `json:"source_service"`
	TargetService  string  `json:"target_service"`
	Env            string  `json:"env"`
	RequestsPerSec float64 `json:"requests_per_sec"`
	ErrorRate      float64 `json:"error_rate"`
	P99LatencyMs   float64 `json:"p99_latency_ms"`
	Protocol       string  `json:"protocol"`
}

// DNSHealthSummary summarizes CoreDNS query volume, error rates, and tail latency.
type DNSHealthSummary struct {
	Window        time.Duration `json:"window"`
	QueriesPerSec float64       `json:"queries_per_sec"`
	NXDomainRate  float64       `json:"nxdomain_rate"`
	ServFailRate  float64       `json:"servfail_rate"`
	P99LatencyMs  float64       `json:"p99_latency_ms"`
	Healthy       bool          `json:"healthy"`
	EvaluatedAt   time.Time     `json:"evaluated_at"`
}

// PacketDropEvent represents an L3/L4/L7 kernel packet drop or NetworkPolicy verdict.
// Populated by Cilium Hubble / Tetragon in Phase 6; empty slice in Phase 1-5.
type PacketDropEvent struct {
	Timestamp       time.Time `json:"timestamp"`
	Env             string    `json:"env"`
	SourcePod       string    `json:"source_pod"`
	DestPod         string    `json:"dest_pod"`
	SourceNamespace string    `json:"source_namespace"`
	DestNamespace   string    `json:"dest_namespace"`
	DestPort        uint16    `json:"dest_port"`
	Protocol        string    `json:"protocol"`
	Reason          string    `json:"reason"`
	PolicyName      string    `json:"policy_name,omitempty"`
}

// NetworkObserver is the locked Phase 6 Tier B interface (docs/01-research-and-blockers.md §5.2).
// Phase 1-5 Adapter: OTel spanmetrics east-west graph + Traefik + CoreDNS :9153 + Synthetic Prober.
// Phase 6 Adapter:   Cilium Hubble (L3/L4/L7 drops & NetworkPolicy verdicts) + OTel Beyla + Tetragon.
type NetworkObserver interface {
	QueryServiceEdges(ctx context.Context, env string, window time.Duration) ([]ServiceTrafficEdge, error)
	QueryDNSHealth(ctx context.Context, window time.Duration) (*DNSHealthSummary, error)
	QueryPolicyDrops(ctx context.Context, env string, window time.Duration) ([]PacketDropEvent, error) // empty slice in Phase 1-5; Hubble/Tetragon in Phase 6
}

// SpanMetricsNetworkObserver implements NetworkObserver for Phases 1-5 using
// VictoriaMetrics OTel spanmetrics + CoreDNS :9153 (with optional Jaeger dependency fallback).
type SpanMetricsNetworkObserver struct {
	prom   *PromClient
	jaeger *JaegerClient
}

var _ NetworkObserver = (*SpanMetricsNetworkObserver)(nil)

// NewSpanMetricsNetworkObserver creates a Phase 1-5 NetworkObserver backed by
// VictoriaMetrics (prom) and optionally Jaeger (jaeger).
func NewSpanMetricsNetworkObserver(prom *PromClient, jaeger *JaegerClient) *SpanMetricsNetworkObserver {
	return &SpanMetricsNetworkObserver{
		prom:   prom,
		jaeger: jaeger,
	}
}

// QueryServiceEdges queries east-west service edges from VictoriaMetrics OTel spanmetrics
// (traces_spanmetrics_calls_total & traces_spanmetrics_duration_milliseconds_bucket),
// falling back to Jaeger /api/dependencies if spanmetrics returns no edges and jaeger is configured.
func (o *SpanMetricsNetworkObserver) QueryServiceEdges(ctx context.Context, env string, window time.Duration) ([]ServiceTrafficEdge, error) {
	if o == nil || (o.prom == nil && o.jaeger == nil) {
		return nil, fmt.Errorf("telemetry: SpanMetricsNetworkObserver requires PromClient or JaegerClient")
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	winStr := formatPromDuration(window)
	now := time.Now().UTC()

	type edgeKey struct {
		src string
		dst string
	}
	edges := make(map[edgeKey]*ServiceTrafficEdge)

	if o.prom != nil {
		envFilter := ""
		if strings.TrimSpace(env) != "" {
			envFilter = fmt.Sprintf(`,deployment_environment=%q`, env)
		}

		rpsQuery := fmt.Sprintf(
			`sum by (service_name, peer_service) (rate(traces_spanmetrics_calls_total{span_kind="SPAN_KIND_CLIENT",peer_service!=""%s}[%s]))`,
			envFilter, winStr,
		)
		rpsRes, err := o.prom.Query(ctx, rpsQuery, now)
		if err != nil {
			return nil, fmt.Errorf("telemetry: query spanmetrics RPS: %w", err)
		}
		for _, r := range rpsRes {
			src, dst := extractEdgeServices(r.Metric)
			if src == "" || dst == "" || r.Value == nil {
				continue
			}
			e := &ServiceTrafficEdge{
				SourceService:  src,
				TargetService:  dst,
				Env:            env,
				RequestsPerSec: sanitizeFloat(r.Value.Value),
				Protocol:       "http",
			}
			if proto := r.Metric["protocol"]; proto != "" {
				e.Protocol = proto
			}
			edges[edgeKey{src: src, dst: dst}] = e
		}

		errQuery := fmt.Sprintf(
			`sum by (service_name, peer_service) (rate(traces_spanmetrics_calls_total{span_kind="SPAN_KIND_CLIENT",peer_service!="",status_code="STATUS_CODE_ERROR"%s}[%s]))`,
			envFilter, winStr,
		)
		errRes, err := o.prom.Query(ctx, errQuery, now)
		if err != nil {
			return nil, fmt.Errorf("telemetry: query spanmetrics error rate: %w", err)
		}
		for _, r := range errRes {
			src, dst := extractEdgeServices(r.Metric)
			if src == "" || dst == "" || r.Value == nil {
				continue
			}
			if e, ok := edges[edgeKey{src: src, dst: dst}]; ok && e.RequestsPerSec > 0 {
				e.ErrorRate = sanitizeFloat(r.Value.Value) / e.RequestsPerSec
			}
		}

		p99Query := fmt.Sprintf(
			`histogram_quantile(0.99, sum by (le, service_name, peer_service) (rate(traces_spanmetrics_duration_milliseconds_bucket{span_kind="SPAN_KIND_CLIENT",peer_service!=""%s}[%s])))`,
			envFilter, winStr,
		)
		p99Res, err := o.prom.Query(ctx, p99Query, now)
		if err != nil {
			return nil, fmt.Errorf("telemetry: query spanmetrics p99 latency: %w", err)
		}
		for _, r := range p99Res {
			src, dst := extractEdgeServices(r.Metric)
			if src == "" || dst == "" || r.Value == nil {
				continue
			}
			if e, ok := edges[edgeKey{src: src, dst: dst}]; ok {
				e.P99LatencyMs = sanitizeFloat(r.Value.Value)
			}
		}
	}

	// Fallback to Jaeger /api/dependencies if spanmetrics had no edges.
	if len(edges) == 0 && o.jaeger != nil {
		deps, err := o.jaeger.GetDependencies(ctx, now, window)
		if err != nil {
			return nil, fmt.Errorf("telemetry: fallback Jaeger dependencies: %w", err)
		}
		secs := window.Seconds()
		if secs <= 0 {
			secs = 1
		}
		for _, d := range deps {
			edges[edgeKey{src: d.Parent, dst: d.Child}] = &ServiceTrafficEdge{
				SourceService:  d.Parent,
				TargetService:  d.Child,
				Env:            env,
				RequestsPerSec: float64(d.CallCount) / secs,
				Protocol:       "http",
			}
		}
	}

	out := make([]ServiceTrafficEdge, 0, len(edges))
	for _, e := range edges {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SourceService != out[j].SourceService {
			return out[i].SourceService < out[j].SourceService
		}
		return out[i].TargetService < out[j].TargetService
	})
	return out, nil
}

// QueryDNSHealth queries CoreDNS :9153 metrics from VictoriaMetrics.
func (o *SpanMetricsNetworkObserver) QueryDNSHealth(ctx context.Context, window time.Duration) (*DNSHealthSummary, error) {
	if o == nil || o.prom == nil {
		return nil, fmt.Errorf("telemetry: SpanMetricsNetworkObserver PromClient is nil")
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	winStr := formatPromDuration(window)
	now := time.Now().UTC()

	qps, _, err := o.prom.QueryScalar(ctx, fmt.Sprintf(`sum(rate(coredns_dns_requests_total[%s]))`, winStr), now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query CoreDNS QPS: %w", err)
	}

	nxQPS, _, err := o.prom.QueryScalar(ctx, fmt.Sprintf(`sum(rate(coredns_dns_responses_total{rcode="NXDOMAIN"}[%s]))`, winStr), now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query CoreDNS NXDOMAIN rate: %w", err)
	}

	sfQPS, _, err := o.prom.QueryScalar(ctx, fmt.Sprintf(`sum(rate(coredns_dns_responses_total{rcode="SERVFAIL"}[%s]))`, winStr), now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query CoreDNS SERVFAIL rate: %w", err)
	}

	p99Sec, _, err := o.prom.QueryScalar(ctx, fmt.Sprintf(`histogram_quantile(0.99, sum by (le) (rate(coredns_dns_request_duration_seconds_bucket[%s])))`, winStr), now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query CoreDNS p99 latency: %w", err)
	}

	qps = sanitizeFloat(qps)
	var nxRate, sfRate float64
	if qps > 0 {
		nxRate = sanitizeFloat(nxQPS) / qps
		sfRate = sanitizeFloat(sfQPS) / qps
	}
	p99Ms := sanitizeFloat(p99Sec) * 1000.0

	// Healthy when SERVFAIL rate < 1% and p99 latency < 250ms.
	healthy := sfRate < 0.01 && p99Ms < 250.0

	return &DNSHealthSummary{
		Window:        window,
		QueriesPerSec: qps,
		NXDomainRate:  nxRate,
		ServFailRate:  sfRate,
		P99LatencyMs:  p99Ms,
		Healthy:       healthy,
		EvaluatedAt:   now,
	}, nil
}

// QueryPolicyDrops returns an empty slice in Phases 1-5.
// In Phase 6 (Tier B), a Cilium Hubble / Tetragon implementation returns kernel L3/L4/L7 drops.
func (o *SpanMetricsNetworkObserver) QueryPolicyDrops(ctx context.Context, _ string, _ time.Duration) ([]PacketDropEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []PacketDropEvent{}, nil
}

func extractEdgeServices(metric map[string]string) (string, string) {
	src := metric["service_name"]
	if src == "" {
		src = metric["client"]
	}
	dst := metric["peer_service"]
	if dst == "" {
		dst = metric["server"]
	}
	return src, dst
}

func formatPromDuration(d time.Duration) string {
	secs := int64(d.Seconds())
	if secs <= 0 {
		return "1m"
	}
	if secs%3600 == 0 {
		return fmt.Sprintf("%dh", secs/3600)
	}
	if secs%60 == 0 {
		return fmt.Sprintf("%dm", secs/60)
	}
	return fmt.Sprintf("%ds", secs)
}

func sanitizeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

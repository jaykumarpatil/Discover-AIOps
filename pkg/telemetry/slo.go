package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Default Google SRE multi-window burn-rate alerting thresholds (30-day SLO window).
const (
	DefaultFastBurnThreshold  = 14.4 // Consumes 2% of 30d budget in 1h (5m + 1h windows)
	DefaultSlowBurnThreshold  = 6.0  // Consumes 5% of 30d budget in 6h (1h + 6h windows)
	DefaultAvailabilityTarget = 0.999
	DefaultSLOWindowDuration  = 30 * 24 * time.Hour
)

// BurnRateSeverity classifies SLO burn-rate alert state.
type BurnRateSeverity string

const (
	BurnSeverityOK       BurnRateSeverity = "ok"
	BurnSeveritySlowBurn BurnRateSeverity = "slow_burn"
	BurnSeverityFastBurn BurnRateSeverity = "fast_burn"
)

// PromSample represents a single timestamp/value pair from a Prometheus/VictoriaMetrics query.
type PromSample struct {
	Timestamp time.Time `json:"timestamp"`
	Value     float64   `json:"value"`
}

// PromResult represents a single time-series entry in a PromQL vector or matrix response.
type PromResult struct {
	Metric map[string]string `json:"metric"`
	Value  *PromSample       `json:"value,omitempty"`
	Values []PromSample      `json:"values,omitempty"`
}

// PromClient queries VictoriaMetrics or Prometheus HTTP API endpoints (/api/v1/query, /api/v1/query_range).
type PromClient struct {
	baseURL    string
	httpClient *http.Client
}

// NewPromClient creates a PromQL HTTP client targeting baseURL (e.g. http://victoriametrics.observability.svc.cluster.local:8428).
func NewPromClient(baseURL string, httpClient *http.Client) *PromClient {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &PromClient{
		baseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		httpClient: httpClient,
	}
}

type promAPIEnvelope struct {
	Status    string      `json:"status"`
	Data      promAPIData `json:"data"`
	ErrorType string      `json:"errorType,omitempty"`
	Error     string      `json:"error,omitempty"`
}

type promAPIData struct {
	ResultType string          `json:"resultType"`
	Result     json.RawMessage `json:"result"`
}

type rawPromSeries struct {
	Metric map[string]string `json:"metric"`
	Value  []json.RawMessage `json:"value,omitempty"`
	Values [][]json.RawMessage `json:"values,omitempty"`
}

// Query executes an instant PromQL query against GET /api/v1/query.
// If ts is zero, the server evaluates at its current time.
func (c *PromClient) Query(ctx context.Context, promQL string, ts time.Time) ([]PromResult, error) {
	if c == nil || c.baseURL == "" {
		return nil, fmt.Errorf("telemetry: PromClient baseURL is empty")
	}
	if strings.TrimSpace(promQL) == "" {
		return nil, fmt.Errorf("telemetry: PromQL query is empty")
	}

	params := url.Values{}
	params.Set("query", promQL)
	if !ts.IsZero() {
		params.Set("time", strconv.FormatFloat(float64(ts.UnixNano())/1e9, 'f', 3, 64))
	}

	endpoint := c.baseURL + "/api/v1/query?" + params.Encode()
	return c.doQuery(ctx, endpoint)
}

// QueryRange executes a range PromQL query against GET /api/v1/query_range.
func (c *PromClient) QueryRange(ctx context.Context, promQL string, start, end time.Time, step time.Duration) ([]PromResult, error) {
	if c == nil || c.baseURL == "" {
		return nil, fmt.Errorf("telemetry: PromClient baseURL is empty")
	}
	if strings.TrimSpace(promQL) == "" {
		return nil, fmt.Errorf("telemetry: PromQL query is empty")
	}
	if step <= 0 {
		step = time.Minute
	}

	params := url.Values{}
	params.Set("query", promQL)
	params.Set("start", strconv.FormatFloat(float64(start.UnixNano())/1e9, 'f', 3, 64))
	params.Set("end", strconv.FormatFloat(float64(end.UnixNano())/1e9, 'f', 3, 64))
	params.Set("step", strconv.FormatFloat(step.Seconds(), 'f', -1, 64))

	endpoint := c.baseURL + "/api/v1/query_range?" + params.Encode()
	return c.doQuery(ctx, endpoint)
}

// QueryScalar runs an instant PromQL query and returns the first finite float64 value.
// Returns (0, false, nil) when the query succeeds with no series or NaN.
func (c *PromClient) QueryScalar(ctx context.Context, promQL string, ts time.Time) (float64, bool, error) {
	results, err := c.Query(ctx, promQL, ts)
	if err != nil {
		return 0, false, err
	}
	for _, r := range results {
		if r.Value != nil && !math.IsNaN(r.Value.Value) && !math.IsInf(r.Value.Value, 0) {
			return r.Value.Value, true, nil
		}
	}
	return 0, false, nil
}

func (c *PromClient) doQuery(ctx context.Context, endpoint string) ([]PromResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("telemetry: build PromQL request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telemetry: execute PromQL request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("telemetry: read PromQL response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telemetry: PromQL HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var env promAPIEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("telemetry: decode PromQL response: %w", err)
	}
	if env.Status != "success" {
		return nil, fmt.Errorf("telemetry: PromQL error (%s): %s", env.ErrorType, env.Error)
	}

	return parsePromData(env.Data)
}

func parsePromData(data promAPIData) ([]PromResult, error) {
	switch data.ResultType {
	case "scalar":
		var rawPair []json.RawMessage
		if err := json.Unmarshal(data.Result, &rawPair); err != nil {
			return nil, fmt.Errorf("telemetry: parse scalar result: %w", err)
		}
		sample, err := parsePromSample(rawPair)
		if err != nil {
			return nil, err
		}
		return []PromResult{{Value: &sample}}, nil

	case "vector", "matrix", "":
		if len(data.Result) == 0 || string(data.Result) == "null" {
			return []PromResult{}, nil
		}
		var rawList []rawPromSeries
		if err := json.Unmarshal(data.Result, &rawList); err != nil {
			return nil, fmt.Errorf("telemetry: parse %s result: %w", data.ResultType, err)
		}
		out := make([]PromResult, 0, len(rawList))
		for _, item := range rawList {
			pr := PromResult{Metric: item.Metric}
			if len(item.Value) == 2 {
				sample, err := parsePromSample(item.Value)
				if err != nil {
					return nil, err
				}
				pr.Value = &sample
			}
			if len(item.Values) > 0 {
				pr.Values = make([]PromSample, 0, len(item.Values))
				for _, pair := range item.Values {
					sample, err := parsePromSample(pair)
					if err != nil {
						return nil, err
					}
					pr.Values = append(pr.Values, sample)
				}
			}
			out = append(out, pr)
		}
		return out, nil

	default:
		return nil, fmt.Errorf("telemetry: unsupported PromQL resultType %q", data.ResultType)
	}
}

func parsePromSample(pair []json.RawMessage) (PromSample, error) {
	if len(pair) != 2 {
		return PromSample{}, fmt.Errorf("telemetry: invalid PromQL sample length %d", len(pair))
	}
	var tsFloat float64
	if err := json.Unmarshal(pair[0], &tsFloat); err != nil {
		return PromSample{}, fmt.Errorf("telemetry: parse sample timestamp: %w", err)
	}
	var valStr string
	if err := json.Unmarshal(pair[1], &valStr); err != nil {
		// Some servers may encode numeric scalar directly.
		var valNum float64
		if numErr := json.Unmarshal(pair[1], &valNum); numErr != nil {
			return PromSample{}, fmt.Errorf("telemetry: parse sample value: %w", err)
		}
		return PromSample{
			Timestamp: unixFloatToTime(tsFloat),
			Value:     valNum,
		}, nil
	}
	val, err := strconv.ParseFloat(valStr, 64)
	if err != nil {
		return PromSample{}, fmt.Errorf("telemetry: parse sample float %q: %w", valStr, err)
	}
	return PromSample{
		Timestamp: unixFloatToTime(tsFloat),
		Value:     val,
	}, nil
}

func unixFloatToTime(sec float64) time.Time {
	whole, frac := math.Modf(sec)
	return time.Unix(int64(whole), int64(frac*1e9)).UTC()
}

// SLOConfig configures multi-window SLO burn-rate evaluation for a service.
type SLOConfig struct {
	Service            string        `json:"service"`
	Env                string        `json:"env"`
	AvailabilityTarget float64       `json:"availability_target"` // e.g., 0.999
	FastBurnThreshold  float64       `json:"fast_burn_threshold"` // default 14.4x
	SlowBurnThreshold  float64       `json:"slow_burn_threshold"` // default 6.0x
	SLOWindow          time.Duration `json:"slo_window"`          // default 30d
	LatencyTargetMs    float64       `json:"latency_target_ms,omitempty"`
}

func (cfg SLOConfig) withDefaults() SLOConfig {
	if cfg.AvailabilityTarget <= 0 || cfg.AvailabilityTarget >= 1 {
		cfg.AvailabilityTarget = DefaultAvailabilityTarget
	}
	if cfg.FastBurnThreshold <= 0 {
		cfg.FastBurnThreshold = DefaultFastBurnThreshold
	}
	if cfg.SlowBurnThreshold <= 0 {
		cfg.SlowBurnThreshold = DefaultSlowBurnThreshold
	}
	if cfg.SLOWindow <= 0 {
		cfg.SLOWindow = DefaultSLOWindowDuration
	}
	return cfg
}

// WindowBurnRate captures error rate and burn rate for a single evaluation window.
type WindowBurnRate struct {
	Window            string        `json:"window"`
	Duration          time.Duration `json:"duration"`
	ErrorRate         float64       `json:"error_rate"`
	BurnRate          float64       `json:"burn_rate"`
	BudgetConsumedPct float64       `json:"budget_consumed_pct"`
}

// SLOEvaluation holds the result of a multi-window (5m, 1h, 6h) burn-rate evaluation.
type SLOEvaluation struct {
	Service     string           `json:"service"`
	Env         string           `json:"env"`
	Target      float64          `json:"availability_target"`
	ErrorBudget float64          `json:"error_budget"`
	BurnRate5m  float64          `json:"burn_rate_5m"`
	BurnRate1h  float64          `json:"burn_rate_1h"`
	BurnRate6h  float64          `json:"burn_rate_6h"`
	Windows     []WindowBurnRate `json:"windows"`
	Severity    BurnRateSeverity `json:"severity"`
	Alerting    bool             `json:"alerting"`
	Reason      string           `json:"reason"`
	EvaluatedAt time.Time        `json:"evaluated_at"`
}

// ComputeErrorBudget returns the allowed error fraction (1 - availabilityTarget).
func ComputeErrorBudget(availabilityTarget float64) float64 {
	if availabilityTarget <= 0 || availabilityTarget >= 1 {
		return 1.0 - DefaultAvailabilityTarget
	}
	return 1.0 - availabilityTarget
}

// ComputeBurnRate returns errorRate / errorBudget.
// Negative error rates are clamped to 0.
func ComputeBurnRate(errorRate, availabilityTarget float64) float64 {
	if errorRate <= 0 || math.IsNaN(errorRate) {
		return 0
	}
	budget := ComputeErrorBudget(availabilityTarget)
	if budget <= 0 {
		return 0
	}
	return errorRate / budget
}

// EvaluateMultiWindowBurnRate classifies 5m, 1h, and 6h error rates using
// Google SRE multi-window burn-rate alerting rules:
//   - Fast Burn (critical/page): burnRate5m >= FastBurnThreshold (14.4x) AND burnRate1h >= FastBurnThreshold (14.4x)
//   - Slow Burn (warning/ticket): burnRate1h >= SlowBurnThreshold (6.0x) AND burnRate6h >= SlowBurnThreshold (6.0x)
func EvaluateMultiWindowBurnRate(cfg SLOConfig, errRate5m, errRate1h, errRate6h float64) SLOEvaluation {
	cfg = cfg.withDefaults()
	budget := ComputeErrorBudget(cfg.AvailabilityTarget)

	b5m := ComputeBurnRate(errRate5m, cfg.AvailabilityTarget)
	b1h := ComputeBurnRate(errRate1h, cfg.AvailabilityTarget)
	b6h := ComputeBurnRate(errRate6h, cfg.AvailabilityTarget)

	windows := []WindowBurnRate{
		makeWindowBurn("5m", 5*time.Minute, errRate5m, b5m, cfg.SLOWindow),
		makeWindowBurn("1h", time.Hour, errRate1h, b1h, cfg.SLOWindow),
		makeWindowBurn("6h", 6*time.Hour, errRate6h, b6h, cfg.SLOWindow),
	}

	severity := BurnSeverityOK
	alerting := false
	reason := "within error budget"

	switch {
	case b5m >= cfg.FastBurnThreshold && b1h >= cfg.FastBurnThreshold:
		severity = BurnSeverityFastBurn
		alerting = true
		reason = fmt.Sprintf("fast burn: 5m=%.2fx and 1h=%.2fx >= %.1fx threshold", b5m, b1h, cfg.FastBurnThreshold)
	case b1h >= cfg.SlowBurnThreshold && b6h >= cfg.SlowBurnThreshold:
		severity = BurnSeveritySlowBurn
		alerting = true
		reason = fmt.Sprintf("slow burn: 1h=%.2fx and 6h=%.2fx >= %.1fx threshold", b1h, b6h, cfg.SlowBurnThreshold)
	}

	return SLOEvaluation{
		Service:     cfg.Service,
		Env:         cfg.Env,
		Target:      cfg.AvailabilityTarget,
		ErrorBudget: budget,
		BurnRate5m:  b5m,
		BurnRate1h:  b1h,
		BurnRate6h:  b6h,
		Windows:     windows,
		Severity:    severity,
		Alerting:    alerting,
		Reason:      reason,
		EvaluatedAt: time.Now().UTC(),
	}
}

func makeWindowBurn(label string, dur time.Duration, errRate, burnRate float64, sloWindow time.Duration) WindowBurnRate {
	if errRate < 0 || math.IsNaN(errRate) {
		errRate = 0
	}
	consumedPct := 0.0
	if sloWindow > 0 {
		consumedPct = burnRate * (float64(dur) / float64(sloWindow)) * 100.0
	}
	return WindowBurnRate{
		Window:            label,
		Duration:          dur,
		ErrorRate:         errRate,
		BurnRate:          burnRate,
		BudgetConsumedPct: consumedPct,
	}
}

// ErrorRateQueryBuilder builds a PromQL expression returning error ratio [0..1]
// for (service, env, window).
type ErrorRateQueryBuilder func(service, env, window string) string

// DefaultSpanMetricsErrorRateQuery builds the PromQL error-ratio query over
// OTel Collector spanmetrics (traces_spanmetrics_calls_total).
func DefaultSpanMetricsErrorRateQuery(service, env, window string) string {
	filter := fmt.Sprintf(`service_name=%q,deployment_environment=%q`, service, env)
	errFilter := fmt.Sprintf(`service_name=%q,deployment_environment=%q,status_code="STATUS_CODE_ERROR"`, service, env)
	return fmt.Sprintf(
		`(sum(rate(traces_spanmetrics_calls_total{%s}[%s])) or vector(0)) / clamp_min(sum(rate(traces_spanmetrics_calls_total{%s}[%s])), 1e-9)`,
		errFilter, window, filter, window,
	)
}

// SLOEvaluator evaluates service SLO burn rates against VictoriaMetrics / Prometheus.
type SLOEvaluator struct {
	prom         *PromClient
	queryBuilder ErrorRateQueryBuilder
}

// NewSLOEvaluator creates an SLOEvaluator backed by prom.
func NewSLOEvaluator(prom *PromClient, queryBuilder ErrorRateQueryBuilder) *SLOEvaluator {
	if queryBuilder == nil {
		queryBuilder = DefaultSpanMetricsErrorRateQuery
	}
	return &SLOEvaluator{
		prom:         prom,
		queryBuilder: queryBuilder,
	}
}

// Evaluate queries 5m, 1h, and 6h error rates from VictoriaMetrics/Prometheus
// and returns the multi-window burn-rate classification.
func (e *SLOEvaluator) Evaluate(ctx context.Context, cfg SLOConfig) (*SLOEvaluation, error) {
	if e == nil || e.prom == nil {
		return nil, fmt.Errorf("telemetry: SLOEvaluator PromClient is nil")
	}
	if strings.TrimSpace(cfg.Service) == "" {
		return nil, fmt.Errorf("telemetry: SLOConfig.Service is required")
	}

	now := time.Now().UTC()
	r5m, err := e.queryWindowErrorRate(ctx, cfg.Service, cfg.Env, "5m", now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query 5m error rate: %w", err)
	}
	r1h, err := e.queryWindowErrorRate(ctx, cfg.Service, cfg.Env, "1h", now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query 1h error rate: %w", err)
	}
	r6h, err := e.queryWindowErrorRate(ctx, cfg.Service, cfg.Env, "6h", now)
	if err != nil {
		return nil, fmt.Errorf("telemetry: query 6h error rate: %w", err)
	}

	eval := EvaluateMultiWindowBurnRate(cfg, r5m, r1h, r6h)
	eval.EvaluatedAt = now
	return &eval, nil
}

func (e *SLOEvaluator) queryWindowErrorRate(ctx context.Context, service, env, window string, ts time.Time) (float64, error) {
	q := e.queryBuilder(service, env, window)
	val, ok, err := e.prom.QueryScalar(ctx, q, ts)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, nil
	}
	return val, nil
}

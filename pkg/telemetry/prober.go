package telemetry

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Default synthetic probing cadence and timeout.
const (
	DefaultProbeInterval = 30 * time.Second
	DefaultProbeTimeout  = 10 * time.Second
)

// Target lifecycle states matching docs/01-research-and-blockers.md §4.8.
const (
	TargetStateBlank      = "blank"
	TargetStateConfigured = "configured"
	TargetStateActive     = "active"
	TargetStateDetached   = "detached"
)

// ProbeTarget defines an HTTP/HTTPS synthetic probe endpoint.
type ProbeTarget struct {
	ID                 string        `json:"id"`
	Env                string        `json:"env"`
	Owner              string        `json:"owner"`
	Repo               string        `json:"repo"`
	URL                string        `json:"url"`
	State              string        `json:"state,omitempty"` // blank | configured | active | detached
	Paused             bool          `json:"paused"`
	Timeout            time.Duration `json:"timeout,omitempty"`
	TLSConfig          *tls.Config   `json:"-"`
	InsecureSkipVerify bool          `json:"insecure_skip_verify,omitempty"`
}

// IsTargetPaused reports whether synthetic probing must be paused for target
// (explicitly paused, or in blank/configured/detached lifecycle states).
func IsTargetPaused(t ProbeTarget) bool {
	if t.Paused {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(t.State)) {
	case TargetStateBlank, TargetStateConfigured, TargetStateDetached:
		return true
	default:
		return false
	}
}

// ProbeResult captures DNS, TCP, TLS, HTTP TTFB timings and TLS cert expiry.
type ProbeResult struct {
	TargetID          string        `json:"target_id"`
	Env               string        `json:"env"`
	Owner             string        `json:"owner"`
	Repo              string        `json:"repo"`
	URL               string        `json:"url"`
	Up                bool          `json:"up"`
	Paused            bool          `json:"paused"`
	StatusCode        int           `json:"status_code,omitempty"`
	DNSLatency        time.Duration `json:"dns_latency"`
	TCPLatency        time.Duration `json:"tcp_latency"`
	TLSLatency        time.Duration `json:"tls_latency"`
	TTFBLatency       time.Duration `json:"ttfb_latency"`
	TotalLatency      time.Duration `json:"total_latency"`
	TLSCertExpiryDays float64       `json:"tls_cert_expiry_days,omitempty"`
	HasTLS            bool          `json:"has_tls"`
	CheckedAt         time.Time     `json:"checked_at"`
	Error             string        `json:"error,omitempty"`
}

// ProberOption configures a SyntheticProber.
type ProberOption func(*proberConfig)

type proberConfig struct {
	interval  time.Duration
	timeout   time.Duration
	registry  prometheus.Registerer
	tlsConfig *tls.Config
	onResult  func(ProbeResult)
}

// WithProbeInterval sets the polling interval for Run (defaults to 30s).
func WithProbeInterval(d time.Duration) ProberOption {
	return func(c *proberConfig) {
		if d > 0 {
			c.interval = d
		}
	}
}

// WithProbeTimeout sets the per-request default timeout (defaults to 10s).
func WithProbeTimeout(d time.Duration) ProberOption {
	return func(c *proberConfig) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithProbeRegistry configures the Prometheus Registerer for synthetic gauges.
func WithProbeRegistry(reg prometheus.Registerer) ProberOption {
	return func(c *proberConfig) {
		if reg != nil {
			c.registry = reg
		}
	}
}

// WithProbeTLSConfig configures a default TLS config (e.g. trusting aiops-root-ca).
func WithProbeTLSConfig(tlsCfg *tls.Config) ProberOption {
	return func(c *proberConfig) {
		c.tlsConfig = tlsCfg
	}
}

// WithOnProbeResult registers a callback invoked after every probe execution.
func WithOnProbeResult(fn func(ProbeResult)) ProberOption {
	return func(c *proberConfig) {
		c.onResult = fn
	}
}

// SyntheticProber executes periodic DNS/TCP/TLS/HTTP TTFB probes and exports
// aiops_synthetic_up, aiops_synthetic_latency_seconds, and aiops_tls_cert_expiry_days.
type SyntheticProber struct {
	interval  time.Duration
	timeout   time.Duration
	tlsConfig *tls.Config
	onResult  func(ProbeResult)

	mu      sync.RWMutex
	targets map[string]ProbeTarget
	results map[string]ProbeResult

	upGauge      *prometheus.GaugeVec
	latencyGauge *prometheus.GaugeVec
	tlsExpGauge  *prometheus.GaugeVec
}

// NewSyntheticProber creates a SyntheticProber with a 30s default cadence and
// registers the canonical Prometheus synthetic monitoring gauges.
func NewSyntheticProber(opts ...ProberOption) *SyntheticProber {
	cfg := proberConfig{
		interval: DefaultProbeInterval,
		timeout:  DefaultProbeTimeout,
		registry: prometheus.DefaultRegisterer,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	upGauge := registerOrReuseGaugeVec(cfg.registry, prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "aiops_synthetic_up",
		Help: "Synthetic probe availability (1 = healthy 2xx/3xx, 0 = failed).",
	}, []string{"env", "owner", "repo", "target"}))

	latencyGauge := registerOrReuseGaugeVec(cfg.registry, prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "aiops_synthetic_latency_seconds",
		Help: "Synthetic probe phase latency in seconds (dns, tcp, tls, ttfb, total).",
	}, []string{"env", "owner", "repo", "target", "phase"}))

	tlsExpGauge := registerOrReuseGaugeVec(cfg.registry, prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "aiops_tls_cert_expiry_days",
		Help: "Days remaining until leaf TLS certificate expiration for probed HTTPS target.",
	}, []string{"env", "owner", "repo", "target"}))

	return &SyntheticProber{
		interval:     cfg.interval,
		timeout:      cfg.timeout,
		tlsConfig:    cfg.tlsConfig,
		onResult:     cfg.onResult,
		targets:      make(map[string]ProbeTarget),
		results:      make(map[string]ProbeResult),
		upGauge:      upGauge,
		latencyGauge: latencyGauge,
		tlsExpGauge:  tlsExpGauge,
	}
}

// Interval returns the configured probing interval.
func (p *SyntheticProber) Interval() time.Duration {
	return p.interval
}

// AddOrUpdateTarget registers or updates a probe target.
// If the target is blank/configured/detached/paused, stale metrics are cleared.
func (p *SyntheticProber) AddOrUpdateTarget(target ProbeTarget) {
	if target.ID == "" {
		target.ID = fmt.Sprintf("%s/%s/%s", target.Env, target.Owner, target.Repo)
	}
	p.mu.Lock()
	p.targets[target.ID] = target
	p.mu.Unlock()

	if IsTargetPaused(target) {
		p.deleteTargetMetrics(target)
	}
}

// RemoveTarget deletes a target and clears its exported Prometheus series.
func (p *SyntheticProber) RemoveTarget(id string) {
	p.mu.Lock()
	t, ok := p.targets[id]
	delete(p.targets, id)
	delete(p.results, id)
	p.mu.Unlock()

	if ok {
		p.deleteTargetMetrics(t)
	}
}

// PauseTarget pauses synthetic probing for id and clears stale alert metrics.
func (p *SyntheticProber) PauseTarget(id string) {
	p.mu.Lock()
	t, ok := p.targets[id]
	if ok {
		t.Paused = true
		p.targets[id] = t
	}
	p.mu.Unlock()

	if ok {
		p.deleteTargetMetrics(t)
	}
}

// ResumeTarget unpauses synthetic probing for id and marks it active if blank/detached.
func (p *SyntheticProber) ResumeTarget(id string) {
	p.mu.Lock()
	if t, ok := p.targets[id]; ok {
		t.Paused = false
		if t.State != "" && t.State != TargetStateActive {
			t.State = TargetStateActive
		}
		p.targets[id] = t
	}
	p.mu.Unlock()
}

// SetTargetState updates the lifecycle state of target id (e.g. blank -> active -> detached).
// Non-active states automatically pause probing and remove stale metrics.
func (p *SyntheticProber) SetTargetState(id, state string) {
	p.mu.Lock()
	t, ok := p.targets[id]
	if ok {
		t.State = state
		if strings.EqualFold(state, TargetStateActive) {
			t.Paused = false
		}
		p.targets[id] = t
	}
	p.mu.Unlock()

	if ok && IsTargetPaused(t) {
		p.deleteTargetMetrics(t)
	}
}

// Targets returns a sorted snapshot of all registered targets.
func (p *SyntheticProber) Targets() []ProbeTarget {
	p.mu.RLock()
	out := make([]ProbeTarget, 0, len(p.targets))
	for _, t := range p.targets {
		out = append(out, t)
	}
	p.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// LastResult returns the most recent ProbeResult for target id.
func (p *SyntheticProber) LastResult(id string) (ProbeResult, bool) {
	p.mu.RLock()
	res, ok := p.results[id]
	p.mu.RUnlock()
	return res, ok
}

// Run executes RunOnce immediately and then on every Interval tick until ctx is cancelled.
func (p *SyntheticProber) Run(ctx context.Context) {
	p.RunOnce(ctx)
	ticker := time.NewTicker(p.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.RunOnce(ctx)
		}
	}
}

// RunOnce probes all active (non-paused) targets concurrently.
// Blank, configured, detached, and explicitly paused targets are skipped with zero false alerts.
func (p *SyntheticProber) RunOnce(ctx context.Context) []ProbeResult {
	targets := p.Targets()
	active := make([]ProbeTarget, 0, len(targets))
	for _, t := range targets {
		if IsTargetPaused(t) {
			continue
		}
		active = append(active, t)
	}
	if len(active) == 0 {
		return nil
	}

	results := make([]ProbeResult, len(active))
	var wg sync.WaitGroup
	for i, target := range active {
		wg.Add(1)
		go func(idx int, tgt ProbeTarget) {
			defer wg.Done()
			results[idx] = p.ProbeOnce(ctx, tgt)
		}(i, target)
	}
	wg.Wait()
	return results
}

// ProbeOnce runs a single DNS/TCP/TLS/HTTP TTFB probe against target,
// records Prometheus metrics, and returns the ProbeResult.
// If target is paused/blank/detached, ProbeOnce returns immediately with Paused=true
// without performing network I/O or modifying Prometheus gauges.
func (p *SyntheticProber) ProbeOnce(ctx context.Context, target ProbeTarget) ProbeResult {
	targetID := target.ID
	if targetID == "" {
		targetID = fmt.Sprintf("%s/%s/%s", target.Env, target.Owner, target.Repo)
	}
	now := time.Now().UTC()

	if IsTargetPaused(target) {
		return ProbeResult{
			TargetID:  targetID,
			Env:       target.Env,
			Owner:     target.Owner,
			Repo:      target.Repo,
			URL:       target.URL,
			Paused:    true,
			CheckedAt: now,
		}
	}

	timeout := target.Timeout
	if timeout <= 0 {
		timeout = p.timeout
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var (
		mu                                             sync.Mutex
		dnsStart, connStart, tlsStart, wroteReqStart   time.Time
		dnsDur, tcpDur, tlsDur, ttfbDur                time.Duration
		totalStart                                     = time.Now()
	)

	traceHooks := &httptrace.ClientTrace{
		DNSStart: func(httptrace.DNSStartInfo) {
			mu.Lock()
			dnsStart = time.Now()
			mu.Unlock()
		},
		DNSDone: func(httptrace.DNSDoneInfo) {
			mu.Lock()
			if !dnsStart.IsZero() {
				dnsDur = time.Since(dnsStart)
			}
			mu.Unlock()
		},
		ConnectStart: func(_, _ string) {
			mu.Lock()
			connStart = time.Now()
			mu.Unlock()
		},
		ConnectDone: func(_, _ string, _ error) {
			mu.Lock()
			if !connStart.IsZero() {
				tcpDur = time.Since(connStart)
			}
			mu.Unlock()
		},
		TLSHandshakeStart: func() {
			mu.Lock()
			tlsStart = time.Now()
			mu.Unlock()
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, _ error) {
			mu.Lock()
			if !tlsStart.IsZero() {
				tlsDur = time.Since(tlsStart)
			}
			mu.Unlock()
		},
		WroteRequest: func(httptrace.WroteRequestInfo) {
			mu.Lock()
			wroteReqStart = time.Now()
			mu.Unlock()
		},
		GotFirstResponseByte: func() {
			mu.Lock()
			if !wroteReqStart.IsZero() {
				ttfbDur = time.Since(wroteReqStart)
			} else {
				ttfbDur = time.Since(totalStart)
			}
			mu.Unlock()
		},
	}

	tlsCfg := p.effectiveTLSConfig(target)
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: (&net.Dialer{
			Timeout: timeout,
		}).DialContext,
		TLSClientConfig:       tlsCfg,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}

	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(probeCtx, traceHooks), http.MethodGet, target.URL, nil)
	if err != nil {
		res := ProbeResult{
			TargetID:     targetID,
			Env:          target.Env,
			Owner:        target.Owner,
			Repo:         target.Repo,
			URL:          target.URL,
			Up:           false,
			TotalLatency: time.Since(totalStart),
			CheckedAt:    now,
			Error:        err.Error(),
		}
		p.recordResult(target, res)
		return res
	}

	resp, err := client.Do(req)
	totalDur := time.Since(totalStart)

	mu.Lock()
	res := ProbeResult{
		TargetID:     targetID,
		Env:          target.Env,
		Owner:        target.Owner,
		Repo:         target.Repo,
		URL:          target.URL,
		DNSLatency:   dnsDur,
		TCPLatency:   tcpDur,
		TLSLatency:   tlsDur,
		TTFBLatency:  ttfbDur,
		TotalLatency: totalDur,
		CheckedAt:    now,
	}
	mu.Unlock()

	if err != nil {
		res.Up = false
		res.Error = err.Error()
		p.recordResult(target, res)
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	res.StatusCode = resp.StatusCode
	res.Up = resp.StatusCode >= 200 && resp.StatusCode < 400
	if !res.Up {
		res.Error = fmt.Sprintf("unhealthy HTTP status %d", resp.StatusCode)
	}

	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		leaf := resp.TLS.PeerCertificates[0]
		res.HasTLS = true
		res.TLSCertExpiryDays = time.Until(leaf.NotAfter).Hours() / 24.0
	}

	p.recordResult(target, res)
	return res
}

func (p *SyntheticProber) effectiveTLSConfig(target ProbeTarget) *tls.Config {
	var base *tls.Config
	switch {
	case target.TLSConfig != nil:
		base = target.TLSConfig.Clone()
	case p.tlsConfig != nil:
		base = p.tlsConfig.Clone()
	default:
		base = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if target.InsecureSkipVerify {
		base.InsecureSkipVerify = true
	}
	return base
}

func (p *SyntheticProber) recordResult(target ProbeTarget, res ProbeResult) {
	p.mu.Lock()
	p.results[res.TargetID] = res
	p.mu.Unlock()

	targetLabel := target.URL
	if targetLabel == "" {
		targetLabel = res.TargetID
	}

	upVal := 0.0
	if res.Up {
		upVal = 1.0
	}
	p.upGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel).Set(upVal)
	p.latencyGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel, "dns").Set(res.DNSLatency.Seconds())
	p.latencyGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel, "tcp").Set(res.TCPLatency.Seconds())
	p.latencyGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel, "tls").Set(res.TLSLatency.Seconds())
	p.latencyGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel, "ttfb").Set(res.TTFBLatency.Seconds())
	p.latencyGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel, "total").Set(res.TotalLatency.Seconds())

	if res.HasTLS {
		p.tlsExpGauge.WithLabelValues(target.Env, target.Owner, target.Repo, targetLabel).Set(res.TLSCertExpiryDays)
	}

	if p.onResult != nil {
		p.onResult(res)
	}
}

func (p *SyntheticProber) deleteTargetMetrics(target ProbeTarget) {
	targetLabel := target.URL
	if targetLabel == "" {
		targetLabel = target.ID
	}
	p.upGauge.DeleteLabelValues(target.Env, target.Owner, target.Repo, targetLabel)
	for _, phase := range []string{"dns", "tcp", "tls", "ttfb", "total"} {
		p.latencyGauge.DeleteLabelValues(target.Env, target.Owner, target.Repo, targetLabel, phase)
	}
	p.tlsExpGauge.DeleteLabelValues(target.Env, target.Owner, target.Repo, targetLabel)
}

func registerOrReuseGaugeVec(reg prometheus.Registerer, gv *prometheus.GaugeVec) *prometheus.GaugeVec {
	if reg == nil {
		return gv
	}
	if err := reg.Register(gv); err != nil {
		var are prometheus.AlreadyRegisteredError
		if errors.As(err, &are) {
			if existing, ok := are.ExistingCollector.(*prometheus.GaugeVec); ok {
				return existing
			}
		}
	}
	return gv
}

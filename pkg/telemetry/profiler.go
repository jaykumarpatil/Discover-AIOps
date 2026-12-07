package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/pprof/profile"
)

// RuntimeLanguage enumerates supported polyglot sample runtimes (01 §4.11).
type RuntimeLanguage string

const (
	LangGo     RuntimeLanguage = "go"
	LangNode   RuntimeLanguage = "node"
	LangJava   RuntimeLanguage = "java"
	LangPython RuntimeLanguage = "python"
)

// Canonical ProfileSnapshot.Source values matching docs/01-research-and-blockers.md §4.11.
const (
	SourcePprof              = "pprof"
	SourceV8Heap             = "v8_heap"
	SourceActuatorThreaddump = "actuator_threaddump"
	SourceTracemalloc        = "tracemalloc"
)

// Bounded profiling safety limits (01 §4.11).
const (
	MaxRawSummaryBytes = 4096
	MaxHotspots        = 20
	MaxGoPprofSeconds  = 5
)

// HotspotEntry represents a normalized runtime hotspot across Go, Node, Java, and Python.
type HotspotEntry struct {
	Symbol string  `json:"symbol"`
	Metric string  `json:"metric"` // e.g., "cpu_ms", "alloc_bytes", "blocked_threads"
	Pct    float64 `json:"pct"`
}

// ProfileSnapshot is the canonical polyglot profiler output contract (01 §4.11).
type ProfileSnapshot struct {
	Language      RuntimeLanguage `json:"language"`
	Source        string          `json:"source"` // "pprof" | "v8_heap" | "actuator_threaddump" | "tracemalloc"
	Pod           string          `json:"pod"`
	CapturedAt    string          `json:"captured_at"`
	TopHotspots   []HotspotEntry  `json:"top_hotspots"` // normalized across all 4 runtimes!
	HeapUsedBytes uint64          `json:"heap_used_bytes"`
	RawSummary    string          `json:"raw_summary"` // DLP-scrubbed, capped <= 4KB for LLM context
}

// PodProfileTarget identifies a cluster-internal pod admin profiling endpoint.
type PodProfileTarget struct {
	Pod            string          `json:"pod"`
	PodIP          string          `json:"pod_ip"`
	AdminPort      int             `json:"admin_port"`
	BaseURL        string          `json:"base_url,omitempty"`         // Optional full URL override (e.g. for tests)
	Language       RuntimeLanguage `json:"language"`                   // go | node | java | python
	Path           string          `json:"path,omitempty"`             // Optional profiler path override
	CPUSeconds     int             `json:"cpu_seconds,omitempty"`      // Optional Go CPU profile duration (capped <= 5s)
	CaptureCPU     bool            `json:"capture_cpu,omitempty"`      // If true for Go, hits /debug/pprof/profile?seconds=N
	PrometheusPath string          `json:"prometheus_path,omitempty"`  // Optional Java /actuator/prometheus path
}

// Profiler captures bounded, normalized runtime snapshots (Phase 1-5 on-demand HTTP; Phase 6 Pyroscope).
type Profiler interface {
	CaptureSnapshot(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error)
}

// PolyglotProfiler implements Profiler over cluster-internal pod admin endpoints
// with per-pod mutex serialization and DLP-scrubbed 4KB-capped summaries.
type PolyglotProfiler struct {
	httpClient *http.Client
	scrubber   *Scrubber

	locksMu  sync.Mutex
	podLocks map[string]*sync.Mutex
}

var _ Profiler = (*PolyglotProfiler)(nil)

// NewPolyglotProfiler constructs a PolyglotProfiler with safe HTTP timeouts and DLP scrubbing.
func NewPolyglotProfiler(httpClient *http.Client, scrubber *Scrubber) *PolyglotProfiler {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 15 * time.Second}
	}
	if scrubber == nil {
		scrubber = NewScrubber()
	}
	return &PolyglotProfiler{
		httpClient: httpClient,
		scrubber:   scrubber,
		podLocks:   make(map[string]*sync.Mutex),
	}
}

func (p *PolyglotProfiler) lockForPod(podKey string) *sync.Mutex {
	p.locksMu.Lock()
	defer p.locksMu.Unlock()
	mu, ok := p.podLocks[podKey]
	if !ok {
		mu = &sync.Mutex{}
		p.podLocks[podKey] = mu
	}
	return mu
}

// CaptureSnapshot captures a single normalized ProfileSnapshot from target,
// strictly serializing concurrent captures targeting the same pod.
func (p *PolyglotProfiler) CaptureSnapshot(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	podKey := target.Pod
	if podKey == "" {
		podKey = target.PodIP
	}
	if podKey == "" {
		podKey = target.BaseURL
	}
	if podKey == "" {
		return nil, fmt.Errorf("telemetry: PodProfileTarget requires Pod, PodIP, or BaseURL")
	}

	podMu := p.lockForPod(podKey)
	podMu.Lock()
	defer podMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var (
		snap *ProfileSnapshot
		err  error
	)

	switch target.Language {
	case LangGo:
		snap, err = p.captureGoPprof(ctx, target)
	case LangNode:
		snap, err = p.captureNodeV8Heap(ctx, target)
	case LangJava:
		snap, err = p.captureJavaActuator(ctx, target)
	case LangPython:
		snap, err = p.capturePythonTracemalloc(ctx, target)
	default:
		return nil, fmt.Errorf("telemetry: unsupported profiler language %q", target.Language)
	}
	if err != nil {
		return nil, err
	}

	snap.Language = target.Language
	if snap.Pod == "" {
		snap.Pod = target.Pod
	}
	if snap.CapturedAt == "" {
		snap.CapturedAt = time.Now().UTC().Format(time.RFC3339)
	}
	snap.TopHotspots = normalizeHotspots(snap.TopHotspots)
	snap.RawSummary = p.finalizeRawSummary(snap.RawSummary)

	return snap, nil
}

func (p *PolyglotProfiler) baseURL(target PodProfileTarget, defaultPort int) (string, error) {
	if strings.TrimSpace(target.BaseURL) != "" {
		return strings.TrimRight(strings.TrimSpace(target.BaseURL), "/"), nil
	}
	if strings.TrimSpace(target.PodIP) == "" {
		return "", fmt.Errorf("telemetry: PodProfileTarget.PodIP or BaseURL is required")
	}
	port := target.AdminPort
	if port <= 0 {
		port = defaultPort
	}
	return fmt.Sprintf("http://%s:%d", strings.TrimSpace(target.PodIP), port), nil
}

func (p *PolyglotProfiler) fetchBytes(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("telemetry: build profiler request: %w", err)
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("telemetry: fetch profiler endpoint %s: %w", endpoint, err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("telemetry: read profiler response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("telemetry: profiler HTTP %d from %s: %s", resp.StatusCode, endpoint, strings.TrimSpace(string(body)))
	}
	return body, nil
}

// --- Go pprof ---

func (p *PolyglotProfiler) captureGoPprof(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error) {
	base, err := p.baseURL(target, 6060)
	if err != nil {
		return nil, err
	}
	path := target.Path
	if path == "" {
		if target.CaptureCPU {
			secs := target.CPUSeconds
			if secs <= 0 || secs > MaxGoPprofSeconds {
				secs = MaxGoPprofSeconds
			}
			path = fmt.Sprintf("/debug/pprof/profile?seconds=%d", secs)
		} else {
			path = "/debug/pprof/heap"
		}
	}

	body, err := p.fetchBytes(ctx, base+path)
	if err != nil {
		return nil, err
	}

	prof, err := profile.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("telemetry: parse Go pprof payload: %w", err)
	}

	valueIdx, metricName := selectPprofSampleIndex(prof)
	totals := make(map[string]int64)
	var grandTotal int64

	for _, sample := range prof.Sample {
		if valueIdx >= len(sample.Value) {
			continue
		}
		v := sample.Value[valueIdx]
		if v <= 0 {
			continue
		}
		grandTotal += v
		sym := pprofSampleSymbol(sample)
		totals[sym] += v
	}

	hotspots := make([]HotspotEntry, 0, len(totals))
	for sym, v := range totals {
		pct := 0.0
		if grandTotal > 0 {
			pct = roundPct(float64(v) / float64(grandTotal) * 100.0)
		}
		hotspots = append(hotspots, HotspotEntry{
			Symbol: sym,
			Metric: metricName,
			Pct:    pct,
		})
	}
	hotspots = normalizeHotspots(hotspots)

	var heapBytes uint64
	if metricName == "alloc_bytes" && grandTotal > 0 {
		heapBytes = uint64(grandTotal)
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "pprof source=%s metric=%s total=%d\n", path, metricName, grandTotal)
	for _, h := range hotspots {
		fmt.Fprintf(&summary, "%6.2f%% %s (%s)\n", h.Pct, h.Symbol, h.Metric)
	}

	return &ProfileSnapshot{
		Language:      LangGo,
		Source:        SourcePprof,
		Pod:           target.Pod,
		TopHotspots:   hotspots,
		HeapUsedBytes: heapBytes,
		RawSummary:    summary.String(),
	}, nil
}

func selectPprofSampleIndex(prof *profile.Profile) (int, string) {
	if len(prof.SampleType) == 0 {
		return 0, "samples"
	}
	// Prefer inuse_space / alloc_space for heap profiles, cpu/nanoseconds for CPU profiles.
	for i, st := range prof.SampleType {
		if st.Type == "inuse_space" {
			return i, "alloc_bytes"
		}
	}
	for i, st := range prof.SampleType {
		if st.Type == "alloc_space" {
			return i, "alloc_bytes"
		}
	}
	for i, st := range prof.SampleType {
		if st.Type == "cpu" || st.Unit == "nanoseconds" {
			return i, "cpu_ms"
		}
	}
	last := len(prof.SampleType) - 1
	return last, prof.SampleType[last].Type
}

func pprofSampleSymbol(sample *profile.Sample) string {
	for _, loc := range sample.Location {
		for _, line := range loc.Line {
			if line.Function != nil && line.Function.Name != "" {
				return line.Function.Name
			}
		}
	}
	return "unknown"
}

// --- Node.js v8_heap ---

type nodeHeapPayload struct {
	HeapUsedBytes uint64 `json:"heap_used_bytes"`
	UsedHeapSize  uint64 `json:"used_heap_size"`
	HeapStats     struct {
		UsedHeapSize uint64 `json:"used_heap_size"`
	} `json:"heap_statistics"`
	TopHotspots []HotspotEntry `json:"top_hotspots"`
	Allocations []struct {
		Symbol string  `json:"symbol"`
		Name   string  `json:"functionName"`
		URL    string  `json:"url"`
		Bytes  uint64  `json:"bytes"`
		Size   uint64  `json:"size"`
		Pct    float64 `json:"pct"`
	} `json:"allocations"`
	Summary string `json:"summary"`
}

func (p *PolyglotProfiler) captureNodeV8Heap(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error) {
	base, err := p.baseURL(target, 3002)
	if err != nil {
		return nil, err
	}
	path := target.Path
	if path == "" {
		path = "/debug/heap"
	}

	body, err := p.fetchBytes(ctx, base+path)
	if err != nil {
		return nil, err
	}

	var payload nodeHeapPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("telemetry: decode Node v8_heap payload: %w", err)
	}

	heapUsed := payload.HeapUsedBytes
	if heapUsed == 0 {
		heapUsed = payload.UsedHeapSize
	}
	if heapUsed == 0 {
		heapUsed = payload.HeapStats.UsedHeapSize
	}

	hotspots := payload.TopHotspots
	if len(hotspots) == 0 && len(payload.Allocations) > 0 {
		var total uint64
		for _, a := range payload.Allocations {
			sz := a.Bytes
			if sz == 0 {
				sz = a.Size
			}
			total += sz
		}
		for _, a := range payload.Allocations {
			sym := a.Symbol
			if sym == "" {
				sym = a.Name
				if a.URL != "" {
					sym = sym + " (" + a.URL + ")"
				}
			}
			if sym == "" {
				sym = "anonymous"
			}
			pct := a.Pct
			if pct == 0 && total > 0 {
				sz := a.Bytes
				if sz == 0 {
					sz = a.Size
				}
				pct = roundPct(float64(sz) / float64(total) * 100.0)
			}
			hotspots = append(hotspots, HotspotEntry{
				Symbol: sym,
				Metric: "alloc_bytes",
				Pct:    pct,
			})
		}
	}

	raw := payload.Summary
	if raw == "" {
		raw = string(body)
	}

	return &ProfileSnapshot{
		Language:      LangNode,
		Source:        SourceV8Heap,
		Pod:           target.Pod,
		TopHotspots:   hotspots,
		HeapUsedBytes: heapUsed,
		RawSummary:    raw,
	}, nil
}

// --- Java actuator_threaddump ---

type javaThreadDumpPayload struct {
	Threads []struct {
		ThreadName  string `json:"threadName"`
		ThreadState string `json:"threadState"`
		StackTrace  []struct {
			ClassName  string `json:"className"`
			MethodName string `json:"methodName"`
			LineNumber int    `json:"lineNumber"`
		} `json:"stackTrace"`
	} `json:"threads"`
}

func (p *PolyglotProfiler) captureJavaActuator(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error) {
	base, err := p.baseURL(target, 8082)
	if err != nil {
		return nil, err
	}
	path := target.Path
	if path == "" {
		path = "/actuator/threaddump"
	}

	body, err := p.fetchBytes(ctx, base+path)
	if err != nil {
		return nil, err
	}

	var payload javaThreadDumpPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("telemetry: decode Java actuator threaddump: %w", err)
	}

	type frameKey struct {
		symbol string
		metric string
	}
	counts := make(map[frameKey]int)
	totalActive := 0

	for _, th := range payload.Threads {
		state := strings.ToUpper(strings.TrimSpace(th.ThreadState))
		metric := "runnable_threads"
		switch state {
		case "BLOCKED":
			metric = "blocked_threads"
		case "WAITING", "TIMED_WAITING":
			metric = "waiting_threads"
		case "RUNNABLE":
			metric = "runnable_threads"
		default:
			metric = "threads"
		}

		sym := th.ThreadName
		if len(th.StackTrace) > 0 {
			top := th.StackTrace[0]
			sym = fmt.Sprintf("%s.%s:%d", top.ClassName, top.MethodName, top.LineNumber)
		}
		if sym == "" {
			sym = "unknown_thread"
		}
		counts[frameKey{symbol: sym, metric: metric}]++
		totalActive++
	}

	hotspots := make([]HotspotEntry, 0, len(counts))
	for fk, cnt := range counts {
		pct := 0.0
		if totalActive > 0 {
			pct = roundPct(float64(cnt) / float64(totalActive) * 100.0)
		}
		hotspots = append(hotspots, HotspotEntry{
			Symbol: fk.symbol,
			Metric: fk.metric,
			Pct:    pct,
		})
	}
	hotspots = normalizeHotspots(hotspots)

	// Best-effort JVM heap usage from /actuator/prometheus if configured/reachable.
	var heapUsed uint64
	promPath := target.PrometheusPath
	if promPath == "" {
		promPath = "/actuator/prometheus"
	}
	if promBody, err := p.fetchBytes(ctx, base+promPath); err == nil {
		heapUsed = parseJVMHeapUsedBytes(string(promBody))
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "actuator_threaddump total_threads=%d heap_used_bytes=%d\n", totalActive, heapUsed)
	for _, h := range hotspots {
		fmt.Fprintf(&summary, "%6.2f%% %s (%s)\n", h.Pct, h.Symbol, h.Metric)
	}

	return &ProfileSnapshot{
		Language:      LangJava,
		Source:        SourceActuatorThreaddump,
		Pod:           target.Pod,
		TopHotspots:   hotspots,
		HeapUsedBytes: heapUsed,
		RawSummary:    summary.String(),
	}, nil
}

func parseJVMHeapUsedBytes(promText string) uint64 {
	var total float64
	for _, line := range strings.Split(promText, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, "jvm_memory_used_bytes{") || !strings.Contains(line, `area="heap"`) {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if v, err := strconv.ParseFloat(fields[len(fields)-1], 64); err == nil && v > 0 {
			total += v
		}
	}
	if total <= 0 {
		return 0
	}
	return uint64(total)
}

// --- Python tracemalloc ---

type pythonMemoryPayload struct {
	CurrentBytes  uint64         `json:"current_bytes"`
	HeapUsedBytes uint64         `json:"heap_used_bytes"`
	PeakBytes     uint64         `json:"peak_bytes"`
	TopHotspots   []HotspotEntry `json:"top_hotspots"`
	TopStats      []struct {
		File      string  `json:"file"`
		Line      int     `json:"line"`
		Location  string  `json:"location"`
		Symbol    string  `json:"symbol"`
		SizeBytes uint64  `json:"size_bytes"`
		Size      uint64  `json:"size"`
		Pct       float64 `json:"pct"`
	} `json:"top_stats"`
	Summary string `json:"summary"`
}

func (p *PolyglotProfiler) capturePythonTracemalloc(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error) {
	base, err := p.baseURL(target, 8001)
	if err != nil {
		return nil, err
	}
	path := target.Path
	if path == "" {
		path = "/debug/memory"
	}

	body, err := p.fetchBytes(ctx, base+path)
	if err != nil {
		return nil, err
	}

	var payload pythonMemoryPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("telemetry: decode Python tracemalloc payload: %w", err)
	}

	heapUsed := payload.HeapUsedBytes
	if heapUsed == 0 {
		heapUsed = payload.CurrentBytes
	}

	hotspots := payload.TopHotspots
	if len(hotspots) == 0 && len(payload.TopStats) > 0 {
		var total uint64
		for _, st := range payload.TopStats {
			sz := st.SizeBytes
			if sz == 0 {
				sz = st.Size
			}
			total += sz
		}
		for _, st := range payload.TopStats {
			sym := st.Symbol
			if sym == "" {
				sym = st.Location
			}
			if sym == "" && st.File != "" {
				sym = fmt.Sprintf("%s:%d", st.File, st.Line)
			}
			if sym == "" {
				sym = "unknown"
			}
			pct := st.Pct
			if pct == 0 && total > 0 {
				sz := st.SizeBytes
				if sz == 0 {
					sz = st.Size
				}
				pct = roundPct(float64(sz) / float64(total) * 100.0)
			}
			hotspots = append(hotspots, HotspotEntry{
				Symbol: sym,
				Metric: "alloc_bytes",
				Pct:    pct,
			})
		}
	}

	raw := payload.Summary
	if raw == "" {
		raw = string(body)
	}

	return &ProfileSnapshot{
		Language:      LangPython,
		Source:        SourceTracemalloc,
		Pod:           target.Pod,
		TopHotspots:   hotspots,
		HeapUsedBytes: heapUsed,
		RawSummary:    raw,
	}, nil
}

func normalizeHotspots(entries []HotspotEntry) []HotspotEntry {
	if len(entries) == 0 {
		return []HotspotEntry{}
	}
	out := make([]HotspotEntry, len(entries))
	copy(out, entries)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Pct != out[j].Pct {
			return out[i].Pct > out[j].Pct
		}
		return out[i].Symbol < out[j].Symbol
	})
	if len(out) > MaxHotspots {
		out = out[:MaxHotspots]
	}
	return out
}

func (p *PolyglotProfiler) finalizeRawSummary(raw string) string {
	scrubbed := p.scrubber.ScrubWithBoundary(BoundaryProfiler, raw)
	if len(scrubbed) <= MaxRawSummaryBytes {
		return scrubbed
	}
	const suffix = "\n...[truncated]"
	limit := MaxRawSummaryBytes - len(suffix)
	if limit < 0 {
		return scrubbed[:MaxRawSummaryBytes]
	}
	return scrubbed[:limit] + suffix
}

func roundPct(v float64) float64 {
	return math.Round(v*100) / 100
}

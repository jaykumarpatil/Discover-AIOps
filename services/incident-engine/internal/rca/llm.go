// Package rca implements the strictly read-only Root Cause Analysis engine,
// Boundary #4 DLP-scrubbed dual-provider LLM wrapper (LM Studio Qwen 4 via
// APIChatCompletions in dev; Gemini fail-closed in stage/prod), and offline
// deterministic replay analysis.
package rca

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"
)

// LLM budget & fail-closed guardrails (01-research-and-blockers.md §3.5 & §4.7).
const (
	DefaultMaxToolCalls       = 8
	DefaultMaxLLMTurns        = 6
	DefaultMaxToolOutputBytes = 4096
	DefaultLMStudioBaseURL    = "http://host.docker.internal:1234/v1"
	DefaultLMStudioModel      = "qwen-4"
	DefaultGeminiStageModel   = "gemini-2.5-flash"
	DefaultGeminiProdModel    = "gemini-2.5-pro"
)

// Sentinel errors for fail-closed LLM routing and budget breakers.
var (
	ErrGeminiKeyRequired  = errors.New("rca: GEMINI_API_KEY is required in stage/prod (fail-closed; never falls back to LM Studio)")
	ErrLLMTurnLimit       = errors.New("rca: max_llm_turns circuit breaker tripped")
	ErrLLMToolLimit       = errors.New("rca: max_tool_calls circuit breaker tripped")
	ErrLLMBudgetCap       = errors.New("rca: daily Gemini USD budget cap reached")
	ErrUnsupportedEnv     = errors.New("rca: unsupported target environment")
)

// AnalyzerModel abstracts text synthesis for RCA & postmortems so production
// ADK dual-provider LLMs and offline deterministic replay models share one seam.
type AnalyzerModel interface {
	Name() string
	Analyze(ctx context.Context, scrubbedPrompt string) (string, error)
}

// LLMRouterConfig configures environment-aware dual-provider LLM instantiation.
type LLMRouterConfig struct {
	Env                string // "dev" | "stage" | "prod"
	LMStudioBaseURL    string
	LMStudioModel      string
	GeminiAPIKey       string
	GeminiModel        string
	DailyGeminiUSDCap  float64
	MaxToolCalls       int
	MaxLLMTurns        int
	MaxToolOutputBytes int
	Scrubber           *telemetry.Scrubber
}

// NewEnvironmentLLM builds an ADK model.LLM wrapped in DLPBudgetedLLM:
//   - dev: LM Studio Qwen 4 via openaimodel.APIChatCompletions (B-03)
//   - stage/prod: Google Gemini API, strictly fail-closed when GeminiAPIKey is empty
func NewEnvironmentLLM(ctx context.Context, cfg LLMRouterConfig) (*DLPBudgetedLLM, error) {
	env := strings.ToLower(strings.TrimSpace(cfg.Env))
	if env == "" {
		env = "dev"
	}

	var (
		inner    model.LLM
		provider string
		err      error
	)

	switch env {
	case "dev":
		baseURL := strings.TrimSpace(cfg.LMStudioBaseURL)
		if baseURL == "" {
			baseURL = DefaultLMStudioBaseURL
		}
		modelName := strings.TrimSpace(cfg.LMStudioModel)
		if modelName == "" {
			modelName = DefaultLMStudioModel
		}
		// B-03: MUST set API: openaimodel.APIChatCompletions because LM Studio does not support /v1/responses.
		inner, err = openaimodel.NewModel(ctx, modelName, &openaimodel.ClientConfig{
			API:     openaimodel.APIChatCompletions,
			BaseURL: baseURL,
			APIKey:  "lm-studio",
		})
		provider = "lmstudio"
	case "stage", "prod":
		apiKey := strings.TrimSpace(cfg.GeminiAPIKey)
		if apiKey == "" {
			// Hard fail-closed: NEVER silently fall back to LM Studio in stage/prod!
			return nil, fmt.Errorf("%w (env=%s)", ErrGeminiKeyRequired, env)
		}
		modelName := strings.TrimSpace(cfg.GeminiModel)
		if modelName == "" {
			if env == "prod" {
				modelName = DefaultGeminiProdModel
			} else {
				modelName = DefaultGeminiStageModel
			}
		}
		inner, err = gemini.NewModel(ctx, modelName, &genai.ClientConfig{
			APIKey:  apiKey,
			Backend: genai.BackendGeminiAPI,
		})
		provider = "gemini"
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedEnv, env)
	}
	if err != nil {
		return nil, fmt.Errorf("rca: init %s model for %s: %w", provider, env, err)
	}

	return NewDLPBudgetedLLM(inner, DLPBudgetedConfig{
		Provider:           provider,
		Scrubber:           cfg.Scrubber,
		MaxToolCalls:       cfg.MaxToolCalls,
		MaxLLMTurns:        cfg.MaxLLMTurns,
		MaxToolOutputBytes: cfg.MaxToolOutputBytes,
		DailyGeminiUSDCap:  cfg.DailyGeminiUSDCap,
	}), nil
}

// DLPBudgetedConfig configures Boundary #4 DLP scrubbing & LLM circuit breakers.
type DLPBudgetedConfig struct {
	Provider           string
	Scrubber           *telemetry.Scrubber
	MaxToolCalls       int
	MaxLLMTurns        int
	MaxToolOutputBytes int
	DailyGeminiUSDCap  float64
}

// DLPBudgetedLLM wraps any ADK model.LLM with Boundary #4 DLP scrubbing and
// turn/tool/output-size/daily-spend circuit breakers.
type DLPBudgetedLLM struct {
	inner              model.LLM
	provider           string
	scrubber           *telemetry.Scrubber
	maxToolCalls       int
	maxLLMTurns        int
	maxToolOutputBytes int
	dailyGeminiUSDCap  float64

	mu           sync.Mutex
	turnsUsed    int
	toolsUsed    int
	dailySpendUS float64
}

var _ model.LLM = (*DLPBudgetedLLM)(nil)
var _ AnalyzerModel = (*DLPBudgetedLLM)(nil)

// NewDLPBudgetedLLM constructs a DLPBudgetedLLM middleware wrapper.
func NewDLPBudgetedLLM(inner model.LLM, cfg DLPBudgetedConfig) *DLPBudgetedLLM {
	if cfg.Scrubber == nil {
		cfg.Scrubber = telemetry.NewScrubber()
	}
	if cfg.MaxToolCalls <= 0 {
		cfg.MaxToolCalls = DefaultMaxToolCalls
	}
	if cfg.MaxLLMTurns <= 0 {
		cfg.MaxLLMTurns = DefaultMaxLLMTurns
	}
	if cfg.MaxToolOutputBytes <= 0 {
		cfg.MaxToolOutputBytes = DefaultMaxToolOutputBytes
	}
	return &DLPBudgetedLLM{
		inner:              inner,
		provider:           cfg.Provider,
		scrubber:           cfg.Scrubber,
		maxToolCalls:       cfg.MaxToolCalls,
		maxLLMTurns:        cfg.MaxLLMTurns,
		maxToolOutputBytes: cfg.MaxToolOutputBytes,
		dailyGeminiUSDCap:  cfg.DailyGeminiUSDCap,
	}
}

// Name returns the wrapped ADK model name.
func (d *DLPBudgetedLLM) Name() string {
	if d.inner == nil {
		return "dlp-budgeted-noop"
	}
	return d.inner.Name()
}

// Capabilities reports the wrapped ADK model's resolved capabilities.
func (d *DLPBudgetedLLM) Capabilities() model.Capabilities {
	if d.inner == nil {
		return model.Capabilities{}
	}
	return d.inner.Capabilities()
}

// Provider returns the configured provider ("lmstudio" or "gemini").
func (d *DLPBudgetedLLM) Provider() string {
	return d.provider
}

// ResetInvocationCounters resets per-invocation turn and tool call counters.
func (d *DLPBudgetedLLM) ResetInvocationCounters() {
	d.mu.Lock()
	d.turnsUsed = 0
	d.toolsUsed = 0
	d.mu.Unlock()
}

// RecordSpend adds estimated USD spend for Gemini budget cap enforcement.
func (d *DLPBudgetedLLM) RecordSpend(usd float64) {
	if usd <= 0 {
		return
	}
	d.mu.Lock()
	d.dailySpendUS += usd
	d.mu.Unlock()
}

// GenerateContent enforces Boundary #4 DLP scrubbing and turn/tool/spend caps
// before forwarding req to the wrapped model.LLM.
func (d *DLPBudgetedLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if d.inner == nil {
			yield(nil, errors.New("rca: inner model.LLM is nil"))
			return
		}

		d.mu.Lock()
		if d.provider == "gemini" && d.dailyGeminiUSDCap > 0 && d.dailySpendUS >= d.dailyGeminiUSDCap {
			d.mu.Unlock()
			yield(nil, ErrLLMBudgetCap)
			return
		}
		if d.turnsUsed >= d.maxLLMTurns {
			d.mu.Unlock()
			yield(nil, ErrLLMTurnLimit)
			return
		}
		d.turnsUsed++
		d.mu.Unlock()

		scrubbed := d.scrubRequest(req)
		for resp, err := range d.inner.GenerateContent(ctx, scrubbed, stream) {
			if err != nil {
				yield(nil, err)
				return
			}
			if resp != nil && resp.Content != nil {
				for _, p := range resp.Content.Parts {
					if p != nil && p.FunctionCall != nil {
						d.mu.Lock()
						d.toolsUsed++
						exceeded := d.toolsUsed > d.maxToolCalls
						d.mu.Unlock()
						if exceeded {
							yield(nil, ErrLLMToolLimit)
							return
						}
					}
				}
			}
			if !yield(resp, nil) {
				return
			}
		}
	}
}

// Analyze implements AnalyzerModel by invoking GenerateContent with a single
// Boundary #4 DLP-scrubbed prompt.
func (d *DLPBudgetedLLM) Analyze(ctx context.Context, scrubbedPrompt string) (string, error) {
	d.ResetInvocationCounters()
	clean := d.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, scrubbedPrompt)
	req := &model.LLMRequest{
		Model: d.Name(),
		Contents: []*genai.Content{
			genai.NewContentFromText(clean, genai.RoleUser),
		},
	}
	var out strings.Builder
	for resp, err := range d.GenerateContent(ctx, req, false) {
		if err != nil {
			return "", err
		}
		if resp == nil || resp.Content == nil {
			continue
		}
		for _, p := range resp.Content.Parts {
			if p != nil && strings.TrimSpace(p.Text) != "" {
				if out.Len() > 0 {
					out.WriteString("\n")
				}
				out.WriteString(strings.TrimSpace(p.Text))
			}
		}
	}
	return out.String(), nil
}

func (d *DLPBudgetedLLM) scrubRequest(req *model.LLMRequest) *model.LLMRequest {
	if req == nil {
		return nil
	}
	cp := *req
	if len(req.Contents) > 0 {
		cp.Contents = make([]*genai.Content, len(req.Contents))
		for i, c := range req.Contents {
			if c == nil {
				continue
			}
			cc := &genai.Content{
				Role:  c.Role,
				Parts: make([]*genai.Part, len(c.Parts)),
			}
			for j, p := range c.Parts {
				if p == nil {
					continue
				}
				pp := *p
				if pp.Text != "" {
					pp.Text = truncateMiddle(d.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, pp.Text), d.maxToolOutputBytes*4)
				}
				if pp.FunctionResponse != nil {
					frCopy := *pp.FunctionResponse
					if frCopy.Response != nil {
						cleanedMap := make(map[string]any, len(frCopy.Response))
						for k, v := range frCopy.Response {
							if s, ok := v.(string); ok {
								cleanedMap[k] = truncateMiddle(d.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, s), d.maxToolOutputBytes)
							} else {
								cleanedMap[k] = v
							}
						}
						frCopy.Response = cleanedMap
					}
					pp.FunctionResponse = &frCopy
				}
				cc.Parts[j] = &pp
			}
			cp.Contents[i] = cc
		}
	}
	return &cp
}

func truncateMiddle(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const marker = "\n...[TRUNCATED]...\n"
	if maxBytes <= len(marker)+16 {
		return s[:maxBytes]
	}
	half := (maxBytes - len(marker)) / 2
	return s[:half] + marker + s[len(s)-half:]
}

// DeterministicReplayModel provides hermetic offline RCA synthesis for unit
// tests, replay benchmarks, and LLM-offline degraded mode (always DLP-scrubbed).
type DeterministicReplayModel struct {
	scrubber *telemetry.Scrubber
}

// NewDeterministicReplayModel creates an offline deterministic AnalyzerModel.
func NewDeterministicReplayModel(scrubber *telemetry.Scrubber) *DeterministicReplayModel {
	if scrubber == nil {
		scrubber = telemetry.NewScrubber()
	}
	return &DeterministicReplayModel{scrubber: scrubber}
}

func (m *DeterministicReplayModel) Name() string { return "deterministic-replay-v1" }

func (m *DeterministicReplayModel) Analyze(_ context.Context, scrubbedPrompt string) (string, error) {
	clean := m.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, scrubbedPrompt)
	lower := strings.ToLower(clean)

	var diagnosis string
	switch {
	case strings.Contains(lower, "verified human rca feedback") && strings.Contains(lower, "actual root cause service:"):
		diagnosis = "Replay RCA incorporated verified human operator feedback from Hybrid RAG episodic memory to prioritize the operator-confirmed root cause service."
	case strings.Contains(lower, "python-ml-risk-svc") && (strings.Contains(lower, "500") || strings.Contains(lower, "zerodivision") || strings.Contains(lower, "tracemalloc")):
		diagnosis = "Root cause confirmed in python-ml-risk-svc (Python/FastAPI HTTP 500 & tracemalloc anomaly). Downstream caller failures in node-orders-svc and go-gateway-svc are cascade victims and MUST NOT be rolled back. Recommend targeted rollback of python-ml-risk-svc via adk-orchestrator."
	case strings.Contains(lower, "java-inventory-svc") && (strings.Contains(lower, "oom") || strings.Contains(lower, "outofmemory") || strings.Contains(lower, "gc") || strings.Contains(lower, "actuator_threaddump")):
		diagnosis = "Root cause confirmed in java-inventory-svc (Java 21 JVM heap exhaustion / GC pause storm corroborated by actuator_threaddump & jvm_memory_used_bytes). Recommend JVM heap right-sizing PR or targeted rollback via adk-orchestrator."
	case strings.Contains(lower, "go-gateway-svc") && (strings.Contains(lower, "goroutine") || strings.Contains(lower, "pprof")):
		diagnosis = "Root cause confirmed in go-gateway-svc (Go 1.26 goroutine/heap leak corroborated by pprof snapshot). Recommend bounded context cancellation fix or targeted rollback via adk-orchestrator."
	case strings.Contains(lower, "node-orders-svc") && (strings.Contains(lower, "crashloop") || strings.Contains(lower, "v8_heap") || strings.Contains(lower, "heap limit")):
		diagnosis = "Root cause confirmed in node-orders-svc (Node.js 22 V8 heap exhaustion / CrashLoopBackOff verified via previous crash logs & v8_heap sampling). Recommend targeted rollback or memory cap adjustment via adk-orchestrator."
	case strings.Contains(lower, "drift") || strings.Contains(lower, "gitops drift"):
		diagnosis = "Root cause confirmed as out-of-band Kubernetes GitOps Drift (live Deployment diverged from Git desired state while preserving Telepresence exemptions). Recommend GitOps drift reconciliation via adk-orchestrator."
	default:
		diagnosis = "Root cause synthesized from read-only Kubernetes pod/event evidence, causal dependency topology, and Hybrid RAG runbooks. Escalate or execute corroborated remediation via adk-orchestrator."
	}

	return m.scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, diagnosis), nil
}

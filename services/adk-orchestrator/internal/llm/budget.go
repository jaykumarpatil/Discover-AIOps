package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"sync"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

// Mandatory LLM step, turn, tool-output, and daily spend caps (01 §4.7).
const (
	DefaultMaxToolCalls       = 8
	DefaultMaxLLMTurns        = 6
	DefaultMaxToolOutputBytes = 4096
	TruncatedMarker           = "\n...[TRUNCATED BY AIOPS BUDGET GUARD]...\n"
)

// Sentinel errors for LLM budget and step circuit breakers.
var (
	ErrLLMBudgetCapReached = errors.New("llm: daily Gemini USD budget cap reached (429 LLM_BUDGET_CAP_REACHED)")
	ErrMaxLLMTurnsExceeded = errors.New("llm: max_llm_turns (6) exceeded")
	ErrMaxToolCallsExceed  = errors.New("llm: max_tool_calls (8) exceeded")
)

// BudgetConfig configures DLPBudgetedLLM guardrails.
type BudgetConfig struct {
	Provider           string // "lm_studio" | "gemini"
	Env                string
	MaxToolCalls       int
	MaxLLMTurns        int
	MaxToolOutputBytes int
	DailyUSDCap        float64 // enforced when > 0 (Gemini)
	PromptUSDPer1M     float64 // default $1.25 / 1M input tokens
	CompletionUSDPer1M float64 // default $5.00 / 1M output tokens
	Scrubber           *telemetry.Scrubber
	Store              store.Store
	Clock              func() time.Time
	OnBudgetBreach     func(ctx context.Context, provider string, spentUSD, capUSD float64)
}

// DLPBudgetedLLM wraps any ADK v2 model.LLM to enforce:
//  1. Boundary #4 DLP scrubbing (telemetry.BoundaryLLMPrompt) on every prompt, system instruction,
//     and tool output before HTTP serialization (01 §4.4).
//  2. max_tool_calls: 8, max_llm_turns: 6, max_tool_output_bytes: 4096 middle-truncation (01 §4.7).
//  3. Atomic daily_gemini_usd_cap check against Store, returning ErrLLMBudgetCapReached (429).
type DLPBudgetedLLM struct {
	inner model.LLM
	cfg   BudgetConfig

	mu        sync.Mutex
	turnsUsed int
	toolCalls int
}

// NewDLPBudgetedLLM wraps inner with Boundary #4 DLP and budget circuit breakers.
func NewDLPBudgetedLLM(inner model.LLM, cfg BudgetConfig) *DLPBudgetedLLM {
	if cfg.MaxToolCalls <= 0 {
		cfg.MaxToolCalls = DefaultMaxToolCalls
	}
	if cfg.MaxLLMTurns <= 0 {
		cfg.MaxLLMTurns = DefaultMaxLLMTurns
	}
	if cfg.MaxToolOutputBytes <= 0 {
		cfg.MaxToolOutputBytes = DefaultMaxToolOutputBytes
	}
	if cfg.PromptUSDPer1M <= 0 {
		cfg.PromptUSDPer1M = 1.25
	}
	if cfg.CompletionUSDPer1M <= 0 {
		cfg.CompletionUSDPer1M = 5.00
	}
	if cfg.Scrubber == nil {
		cfg.Scrubber = telemetry.NewScrubber()
	}
	if cfg.Clock == nil {
		cfg.Clock = func() time.Time { return time.Now().UTC() }
	}
	return &DLPBudgetedLLM{
		inner: inner,
		cfg:   cfg,
	}
}

// Name returns the wrapped model name.
func (d *DLPBudgetedLLM) Name() string {
	if d.inner == nil {
		return "unconfigured"
	}
	return d.inner.Name()
}

// Capabilities reports the wrapped model's capabilities without mutating state.
func (d *DLPBudgetedLLM) Capabilities() model.Capabilities {
	if d.inner == nil {
		return model.Capabilities{}
	}
	return d.inner.Capabilities()
}

// Provider returns the underlying provider identifier ("lm_studio" or "gemini").
func (d *DLPBudgetedLLM) Provider() string { return d.cfg.Provider }

// ResetInvocationCounters resets per-invocation turn and tool-call counters.
func (d *DLPBudgetedLLM) ResetInvocationCounters() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.turnsUsed = 0
	d.toolCalls = 0
}

// InvocationCounters returns current (turnsUsed, toolCalls) for observability/tests.
func (d *DLPBudgetedLLM) InvocationCounters() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.turnsUsed, d.toolCalls
}

// CheckToolCallBudget verifies and increments the per-invocation tool call counter (cap: 8).
func (d *DLPBudgetedLLM) CheckToolCallBudget() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.toolCalls >= d.cfg.MaxToolCalls {
		return fmt.Errorf("%w: used=%d limit=%d", ErrMaxToolCallsExceed, d.toolCalls, d.cfg.MaxToolCalls)
	}
	d.toolCalls++
	return nil
}

// SanitizeToolOutput applies Boundary #4 DLP scrubbing and deterministic 4096-byte
// middle-truncation (preserving stacktrace head & tail).
func (d *DLPBudgetedLLM) SanitizeToolOutput(raw string) string {
	scrubbed := d.cfg.Scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, raw)
	return MiddleTruncate(scrubbed, d.cfg.MaxToolOutputBytes)
}

// GenerateContent enforces daily USD cap, turn/tool caps, and Boundary #4 DLP scrubbing
// on a cloned LLMRequest before delegating to the wrapped model.LLM.
func (d *DLPBudgetedLLM) GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error] {
	return func(yield func(*model.LLMResponse, error) bool) {
		if d.inner == nil {
			yield(nil, errors.New("llm: wrapped model is nil"))
			return
		}

		// 1. Atomic daily USD budget check (Gemini cap -> 429 LLM_BUDGET_CAP_REACHED).
		now := d.cfg.Clock().UTC()
		day := now.Format("2006-01-02")
		if d.cfg.DailyUSDCap > 0 && d.cfg.Store != nil {
			spent, err := d.cfg.Store.GetDailySpendUSD(ctx, d.cfg.Provider, day)
			if err != nil {
				yield(nil, fmt.Errorf("llm: check daily spend: %w", err))
				return
			}
			if spent >= d.cfg.DailyUSDCap {
				if d.cfg.OnBudgetBreach != nil {
					d.cfg.OnBudgetBreach(ctx, d.cfg.Provider, spent, d.cfg.DailyUSDCap)
				}
				yield(nil, fmt.Errorf("%w: spent=$%.4f cap=$%.2f", ErrLLMBudgetCapReached, spent, d.cfg.DailyUSDCap))
				return
			}
		}

		// 2. Per-invocation turn cap (max_llm_turns = 6).
		d.mu.Lock()
		if d.turnsUsed >= d.cfg.MaxLLMTurns {
			used := d.turnsUsed
			d.mu.Unlock()
			yield(nil, fmt.Errorf("%w: used=%d limit=%d", ErrMaxLLMTurnsExceeded, used, d.cfg.MaxLLMTurns))
			return
		}
		d.turnsUsed++
		d.mu.Unlock()

		// 3. Clone & Boundary #4 DLP-scrub every prompt/system/tool message part.
		sanitizedReq, toolRespCount := d.sanitizeRequest(req)
		if toolRespCount > 0 {
			d.mu.Lock()
			if d.toolCalls+toolRespCount > d.cfg.MaxToolCalls {
				used := d.toolCalls
				d.mu.Unlock()
				yield(nil, fmt.Errorf("%w: used=%d incoming=%d limit=%d", ErrMaxToolCallsExceed, used, toolRespCount, d.cfg.MaxToolCalls))
				return
			}
			d.toolCalls += toolRespCount
			d.mu.Unlock()
		}

		// 4. Delegate to wrapped model & track tool calls + token/USD spend.
		for resp, err := range d.inner.GenerateContent(ctx, sanitizedReq, stream) {
			if err != nil {
				yield(resp, err)
				return
			}
			if resp != nil {
				// Count function calls emitted by model against max_tool_calls=8.
				var emittedCalls int
				for range resp.FunctionCalls() {
					emittedCalls++
				}
				if emittedCalls > 0 {
					d.mu.Lock()
					if d.toolCalls+emittedCalls > d.cfg.MaxToolCalls {
						used := d.toolCalls
						d.mu.Unlock()
						yield(nil, fmt.Errorf("%w: used=%d emitted=%d limit=%d", ErrMaxToolCallsExceed, used, emittedCalls, d.cfg.MaxToolCalls))
						return
					}
					d.toolCalls += emittedCalls
					d.mu.Unlock()
				}

				// Record usage spend when UsageMetadata is present.
				if resp.UsageMetadata != nil && d.cfg.Store != nil {
					promptTok := int64(resp.UsageMetadata.PromptTokenCount)
					compTok := int64(resp.UsageMetadata.CandidatesTokenCount)
					var cost float64
					if d.cfg.Provider == ProviderGemini {
						cost = (float64(promptTok)/1_000_000.0)*d.cfg.PromptUSDPer1M +
							(float64(compTok)/1_000_000.0)*d.cfg.CompletionUSDPer1M
					}
					traceID := ""
					if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
						traceID = sc.TraceID().String()
					}
					_ = d.cfg.Store.RecordLLMSpend(ctx, store.LLMSpendRecord{
						Provider:         d.cfg.Provider,
						Model:            d.Name(),
						Env:              d.cfg.Env,
						DayYYYYMMDD:      day,
						PromptTokens:     promptTok,
						CompletionTokens: compTok,
						CostUSD:          cost,
						TraceID:          traceID,
						RecordedAt:       now,
					})
				}
			}
			if !yield(resp, nil) {
				return
			}
		}
	}
}

func (d *DLPBudgetedLLM) sanitizeRequest(req *model.LLMRequest) (*model.LLMRequest, int) {
	if req == nil {
		return &model.LLMRequest{}, 0
	}
	clone := *req
	var toolResponses int

	if req.Config != nil {
		cfgCopy := *req.Config
		if cfgCopy.SystemInstruction != nil {
			cfgCopy.SystemInstruction = d.sanitizeContent(cfgCopy.SystemInstruction, false)
		}
		clone.Config = &cfgCopy
	}

	if len(req.Contents) > 0 {
		clone.Contents = make([]*genai.Content, len(req.Contents))
		for i, c := range req.Contents {
			if c == nil {
				continue
			}
			isToolContent := false
			for _, p := range c.Parts {
				if p != nil && p.FunctionResponse != nil {
					isToolContent = true
					toolResponses++
				}
			}
			clone.Contents[i] = d.sanitizeContent(c, isToolContent)
		}
	}
	return &clone, toolResponses
}

func (d *DLPBudgetedLLM) sanitizeContent(c *genai.Content, isTool bool) *genai.Content {
	if c == nil {
		return nil
	}
	out := &genai.Content{
		Role:  c.Role,
		Parts: make([]*genai.Part, len(c.Parts)),
	}
	for i, p := range c.Parts {
		if p == nil {
			continue
		}
		cp := *p
		if cp.Text != "" {
			scrubbed := d.cfg.Scrubber.ScrubWithBoundary(telemetry.BoundaryLLMPrompt, cp.Text)
			if isTool {
				scrubbed = MiddleTruncate(scrubbed, d.cfg.MaxToolOutputBytes)
			}
			cp.Text = scrubbed
		}
		if cp.FunctionResponse != nil {
			fr := *cp.FunctionResponse
			if len(fr.Response) > 0 {
				raw, _ := json.Marshal(fr.Response)
				scrubbedJSON := d.cfg.Scrubber.ScrubJSONWithBoundary(telemetry.BoundaryLLMPrompt, raw)
				if len(scrubbedJSON) > d.cfg.MaxToolOutputBytes {
					fr.Response = map[string]any{
						"output":    MiddleTruncate(string(scrubbedJSON), d.cfg.MaxToolOutputBytes),
						"truncated": true,
					}
				} else {
					var m map[string]any
					if err := json.Unmarshal(scrubbedJSON, &m); err == nil {
						fr.Response = m
					}
				}
			}
			cp.FunctionResponse = &fr
		}
		out.Parts[i] = &cp
	}
	return out
}

// MiddleTruncate deterministically truncates s to <= maxBytes while preserving
// stacktrace head and tail context (01 §4.7).
func MiddleTruncate(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(TruncatedMarker)+2 {
		return s[:maxBytes]
	}
	keep := maxBytes - len(TruncatedMarker)
	head := keep / 2
	tail := keep - head
	return s[:head] + TruncatedMarker + s[len(s)-tail:]
}

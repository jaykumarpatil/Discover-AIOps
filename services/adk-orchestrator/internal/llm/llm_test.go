package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	"google.golang.org/adk/v2/model"
	"google.golang.org/genai"
)

type fakeLLM struct {
	name          string
	lastReq       *model.LLMRequest
	response      *model.LLMResponse
	emittedCalls  int
	promptTokens  int32
	compTokens    int32
}

func (f *fakeLLM) Name() string { return f.name }

func (f *fakeLLM) Capabilities() model.Capabilities { return model.Capabilities{} }

func (f *fakeLLM) GenerateContent(_ context.Context, req *model.LLMRequest, _ bool) iter.Seq2[*model.LLMResponse, error] {
	f.lastReq = req
	return func(yield func(*model.LLMResponse, error) bool) {
		if f.response != nil {
			yield(f.response, nil)
			return
		}
		parts := []*genai.Part{{Text: "ok"}}
		for i := 0; i < f.emittedCalls; i++ {
			parts = append(parts, &genai.Part{
				FunctionCall: &genai.FunctionCall{Name: "get_logs", Args: map[string]any{"repo": "demo"}},
			})
		}
		yield(&model.LLMResponse{
			Content: &genai.Content{Role: "model", Parts: parts},
			UsageMetadata: &genai.GenerateContentResponseUsageMetadata{
				PromptTokenCount:     f.promptTokens,
				CandidatesTokenCount: f.compTokens,
			},
			TurnComplete: true,
		}, nil)
	}
}

func TestDualProviderRoutingAndGeminiFailClosed(t *testing.T) {
	ctx := context.Background()

	// 1. Mock LM Studio verifying B-03: MUST hit /v1/chat/completions (NEVER /v1/responses).
	var observedPath string
	var observedBody string
	lmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observedPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		observedBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-1",
			"object":  "chat.completion",
			"created": 1796655600,
			"model":   "qwen-4",
			"choices": []map[string]any{
				{
					"index":         0,
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "Root cause is python-ml-risk-svc.",
					},
				},
			},
			"usage": map[string]any{"prompt_tokens": 25, "completion_tokens": 8, "total_tokens": 33},
		})
	}))
	defer lmSrv.Close()

	router := NewRouter(RouterConfig{
		LMStudioBaseURL:   lmSrv.URL + "/v1",
		LMStudioModel:     "qwen-4",
		LMStudioHTTP:      lmSrv.Client(),
		GeminiAPIKey:      "", // Intentionally missing!
		DailyGeminiUSDCap: 10.0,
	})

	// stage & prod MUST HARD FAIL-CLOSED on missing GEMINI_API_KEY (never fall back to LM Studio!).
	if _, err := router.ModelForEnv(ctx, "stage"); !errors.Is(err, ErrGeminiKeyMissing) {
		t.Fatalf("stage must fail-closed on missing GEMINI_API_KEY, got %v", err)
	}
	if _, err := router.ModelForEnv(ctx, "prod"); !errors.Is(err, ErrGeminiKeyMissing) {
		t.Fatalf("prod must fail-closed on missing GEMINI_API_KEY, got %v", err)
	}

	// dev routes to LM Studio Qwen 4 via /v1/chat/completions with Boundary #4 DLP!
	devLLM, err := router.ModelForEnv(ctx, "dev")
	if err != nil {
		t.Fatalf("dev ModelForEnv failed: %v", err)
	}
	req := &model.LLMRequest{
		Contents: []*genai.Content{
			{
				Role: "user",
				Parts: []*genai.Part{
					{Text: "Diagnose error for user alice@example.com\nAuthorization: Bearer supersecret123456"},
				},
			},
		},
	}
	var gotText string
	for resp, err := range devLLM.GenerateContent(ctx, req, false) {
		if err != nil {
			t.Fatalf("dev GenerateContent failed: %v", err)
		}
		if resp != nil && resp.Content != nil && len(resp.Content.Parts) > 0 {
			gotText += resp.Content.Parts[0].Text
		}
	}
	if observedPath != "/v1/chat/completions" {
		t.Fatalf("B-03 violation: expected /v1/chat/completions, got %q", observedPath)
	}
	if strings.Contains(observedBody, "supersecret123456") || strings.Contains(observedBody, "alice@example.com") {
		t.Fatalf("Boundary #4 DLP failed: secret/PII leaked in LM Studio request: %s", observedBody)
	}
	if !strings.Contains(observedBody, telemetry.TokenRedactedSecret) || !strings.Contains(observedBody, telemetry.TokenRedactedEmail) {
		t.Fatalf("expected canonical DLP tokens in outgoing prompt, got: %s", observedBody)
	}
	if !strings.Contains(gotText, "python-ml-risk-svc") {
		t.Fatalf("unexpected model text: %q", gotText)
	}

	// Verify Gemini constructs cleanly when GEMINI_API_KEY is present.
	routerWithKey := NewRouter(RouterConfig{
		GeminiAPIKey:     "AIzaSyTestFakeKeyForUnitConstructor0000000",
		GeminiStageModel: "gemini-2.5-flash",
		GeminiProdModel:  "gemini-2.5-pro",
	})
	prodLLM, err := routerWithKey.ModelForEnv(ctx, "prod")
	if err != nil || prodLLM.Provider() != ProviderGemini {
		t.Fatalf("expected Gemini provider for prod, got llm=%v err=%v", prodLLM, err)
	}
}

func TestDLPBudgetedLLMCapsTruncationAndDailySpendBreaker(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "llm-budget.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	defer func() { _ = st.Close() }()

	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	var breachCalled bool
	fake := &fakeLLM{name: "gemini-2.5-pro", promptTokens: 1000, compTokens: 500}

	wrapped := NewDLPBudgetedLLM(fake, BudgetConfig{
		Provider:           ProviderGemini,
		Env:                "prod",
		MaxToolCalls:       8,
		MaxLLMTurns:        6,
		MaxToolOutputBytes: 4096,
		DailyUSDCap:        5.00,
		Store:              st,
		Clock:              func() time.Time { return now },
		OnBudgetBreach: func(_ context.Context, _ string, _, _ float64) {
			breachCalled = true
		},
	})

	// 1. Tool output middle-truncation (<= 4096 bytes) + Boundary #4 DLP redaction.
	bigToolOut := "HEAD_STACKTRACE " + strings.Repeat("x", 6000) + " ghp_1234567890abcdef1234567890abcdef1234 TAIL_STACKTRACE"
	sanitized := wrapped.SanitizeToolOutput(bigToolOut)
	if len(sanitized) > 4096 {
		t.Fatalf("expected truncated output <= 4096 bytes, got %d", len(sanitized))
	}
	if !strings.Contains(sanitized, "HEAD_STACKTRACE") || !strings.Contains(sanitized, "TAIL_STACKTRACE") {
		t.Fatalf("expected middle-truncation to preserve head & tail: %s", sanitized)
	}
	if strings.Contains(sanitized, "ghp_1234567890abcdef") {
		t.Fatal("secret leaked in SanitizeToolOutput")
	}

	// 2. Enforce max_llm_turns = 6.
	for i := 0; i < 6; i++ {
		for _, err := range wrapped.GenerateContent(ctx, &model.LLMRequest{
			Contents: []*genai.Content{{Role: "user", Parts: []*genai.Part{{Text: "turn"}}}},
		}, false) {
			if err != nil {
				t.Fatalf("turn %d failed unexpectedly: %v", i+1, err)
			}
		}
	}
	var turnErr error
	for _, err := range wrapped.GenerateContent(ctx, &model.LLMRequest{}, false) {
		turnErr = err
	}
	if !errors.Is(turnErr, ErrMaxLLMTurnsExceeded) {
		t.Fatalf("expected ErrMaxLLMTurnsExceeded on 7th turn, got %v", turnErr)
	}

	// 3. Enforce max_tool_calls = 8.
	wrapped.ResetInvocationCounters()
	fake.emittedCalls = 5
	for _, err := range wrapped.GenerateContent(ctx, &model.LLMRequest{}, false) {
		if err != nil {
			t.Fatalf("first 5 tool calls should pass: %v", err)
		}
	}
	var toolErr error
	for _, err := range wrapped.GenerateContent(ctx, &model.LLMRequest{}, false) {
		toolErr = err
	}
	if !errors.Is(toolErr, ErrMaxToolCallsExceed) {
		t.Fatalf("expected ErrMaxToolCallsExceed on 10th tool call, got %v", toolErr)
	}

	// 4. Enforce daily_gemini_usd_cap -> ErrLLMBudgetCapReached (429 LLM_BUDGET_CAP_REACHED).
	wrapped.ResetInvocationCounters()
	fake.emittedCalls = 0
	if err := st.RecordLLMSpend(ctx, store.LLMSpendRecord{
		Provider: ProviderGemini, Model: "gemini-2.5-pro", Env: "prod", DayYYYYMMDD: "2026-12-07", CostUSD: 5.05,
	}); err != nil {
		t.Fatalf("RecordLLMSpend: %v", err)
	}
	var capErr error
	for _, err := range wrapped.GenerateContent(ctx, &model.LLMRequest{}, false) {
		capErr = err
	}
	if !errors.Is(capErr, ErrLLMBudgetCapReached) {
		t.Fatalf("expected ErrLLMBudgetCapReached, got %v", capErr)
	}
	if !breachCalled {
		t.Fatal("expected OnBudgetBreach callback to fire on daily USD cap breach")
	}
}

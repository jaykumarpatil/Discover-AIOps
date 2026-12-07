// Package llm implements the environment-aware dual-provider LLM router
// (dev -> LM Studio Qwen 4 using openaimodel.APIChatCompletions [B-03];
// stage/prod -> Google Gemini HARD FAIL-CLOSED on missing GEMINI_API_KEY)
// wrapped inside Boundary #4 DLPBudgetedLLM (01 §3.5, §4.4, §4.7).
package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/discover-aiops/aiops/pkg/telemetry"
	"github.com/discover-aiops/aiops/services/adk-orchestrator/internal/store"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/model/gemini"
	"google.golang.org/adk/v2/model/openaimodel"
	"google.golang.org/genai"
)

const (
	ProviderLMStudio = "lm_studio"
	ProviderGemini   = "gemini"
)

var (
	// ErrGeminiKeyMissing is returned on stage/prod when GEMINI_API_KEY is unset (HARD FAIL-CLOSED; never falls back to LM Studio!).
	ErrGeminiKeyMissing = errors.New("llm: GEMINI_API_KEY is required in stage/prod (fail-closed; LM Studio fallback forbidden)")
	// ErrUnknownEnv is returned when routing an unknown environment.
	ErrUnknownEnv = errors.New("llm: unknown target environment")
)

// RouterConfig configures environment-aware dual-provider routing.
type RouterConfig struct {
	LMStudioBaseURL   string
	LMStudioModel     string
	LMStudioHTTP      *http.Client
	GeminiAPIKey      string
	GeminiStageModel  string
	GeminiProdModel   string
	GeminiHTTP        *http.Client
	DailyGeminiUSDCap float64
	Scrubber          *telemetry.Scrubber
	Store             store.Store
	OnBudgetBreach    func(ctx context.Context, provider string, spentUSD, capUSD float64)
}

// Router resolves the environment-appropriate model.LLM wrapped in DLPBudgetedLLM.
type Router struct {
	cfg RouterConfig
}

// NewRouter constructs a dual-provider LLM Router.
func NewRouter(cfg RouterConfig) *Router {
	if strings.TrimSpace(cfg.LMStudioBaseURL) == "" {
		cfg.LMStudioBaseURL = "http://host.docker.internal:1234/v1"
	}
	if strings.TrimSpace(cfg.LMStudioModel) == "" {
		cfg.LMStudioModel = "qwen-4"
	}
	if strings.TrimSpace(cfg.GeminiStageModel) == "" {
		cfg.GeminiStageModel = "gemini-2.5-flash"
	}
	if strings.TrimSpace(cfg.GeminiProdModel) == "" {
		cfg.GeminiProdModel = "gemini-2.5-pro"
	}
	if cfg.DailyGeminiUSDCap <= 0 {
		cfg.DailyGeminiUSDCap = 10.0
	}
	if cfg.Scrubber == nil {
		cfg.Scrubber = telemetry.NewScrubber()
	}
	return &Router{cfg: cfg}
}

// ModelForEnv returns the DLPBudgetedLLM bound to the target environment:
//   - dev:   LM Studio Qwen 4 via openaimodel with API: openaimodel.APIChatCompletions (B-03)
//   - stage: Google Gemini (HARD FAIL-CLOSED if GEMINI_API_KEY missing)
//   - prod:  Google Gemini (HARD FAIL-CLOSED if GEMINI_API_KEY missing)
func (r *Router) ModelForEnv(ctx context.Context, env string) (*DLPBudgetedLLM, error) {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "dev":
		return r.LMStudioModel(ctx, "dev")
	case "stage":
		return r.GeminiModel(ctx, "stage", r.cfg.GeminiStageModel)
	case "prod":
		return r.GeminiModel(ctx, "prod", r.cfg.GeminiProdModel)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnknownEnv, env)
	}
}

// LMStudioModel constructs the dev LM Studio Qwen 4 model explicitly setting
// API: openaimodel.APIChatCompletions so it hits /v1/chat/completions (not /v1/responses; B-03).
func (r *Router) LMStudioModel(ctx context.Context, env string) (*DLPBudgetedLLM, error) {
	inner, err := openaimodel.NewModel(ctx, r.cfg.LMStudioModel, &openaimodel.ClientConfig{
		APIKey:     "lm-studio",
		BaseURL:    r.cfg.LMStudioBaseURL,
		API:        openaimodel.APIChatCompletions,
		HTTPClient: r.cfg.LMStudioHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("llm: init LM Studio model (%s): %w", r.cfg.LMStudioBaseURL, err)
	}
	return NewDLPBudgetedLLM(inner, BudgetConfig{
		Provider:       ProviderLMStudio,
		Env:            env,
		Scrubber:       r.cfg.Scrubber,
		Store:          r.cfg.Store,
		DailyUSDCap:    0, // local Qwen 4 incurs $0 API cost
		OnBudgetBreach: r.cfg.OnBudgetBreach,
	}), nil
}

// GeminiModel constructs the Google Gemini model with HARD FAIL-CLOSED semantics on missing GEMINI_API_KEY.
func (r *Router) GeminiModel(ctx context.Context, env, modelName string) (*DLPBudgetedLLM, error) {
	if strings.TrimSpace(r.cfg.GeminiAPIKey) == "" {
		return nil, ErrGeminiKeyMissing
	}
	if strings.TrimSpace(modelName) == "" {
		modelName = r.cfg.GeminiProdModel
	}
	inner, err := gemini.NewModel(ctx, modelName, &genai.ClientConfig{
		APIKey:     r.cfg.GeminiAPIKey,
		Backend:    genai.BackendGeminiAPI,
		HTTPClient: r.cfg.GeminiHTTP,
	})
	if err != nil {
		return nil, fmt.Errorf("llm: init Gemini model (%s): %w", modelName, err)
	}
	return NewDLPBudgetedLLM(inner, BudgetConfig{
		Provider:       ProviderGemini,
		Env:            env,
		Scrubber:       r.cfg.Scrubber,
		Store:          r.cfg.Store,
		DailyUSDCap:    r.cfg.DailyGeminiUSDCap,
		OnBudgetBreach: r.cfg.OnBudgetBreach,
	}), nil
}

// ProviderSummary returns the active provider label for UI/diagnostics.
func (r *Router) ProviderSummary() map[string]string {
	return map[string]string{
		"dev":   fmt.Sprintf("LM Studio (%s)", r.cfg.LMStudioModel),
		"stage": fmt.Sprintf("Google Gemini (%s)", r.cfg.GeminiStageModel),
		"prod":  fmt.Sprintf("Google Gemini (%s)", r.cfg.GeminiProdModel),
	}
}

// Ensure compile-time model.LLM compliance.
var _ model.LLM = (*DLPBudgetedLLM)(nil)

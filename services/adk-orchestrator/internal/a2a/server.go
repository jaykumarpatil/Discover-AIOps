// Package a2a implements the A2A v2 / ADK v2 coordinator server and peer client
// for services/adk-orchestrator, serving AgentCard discovery on BOTH
// /.well-known/agent-card.json and /.well-known/agent.json (B-02) and injecting
// W3C traceparent + internal Bearer auth on outbound calls to a2a-sync-agent and
// incident-engine.
package a2a

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2asrv"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/runner"
	"google.golang.org/adk/v2/server/adka2a/v2"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"
)

// Canonical A2A discovery & RPC paths (B-02).
const (
	WellKnownAgentCardPath       = a2asrv.WellKnownAgentCardPath // "/.well-known/agent-card.json"
	WellKnownAgentCardCompatPath = "/.well-known/agent.json"
	JSONRPCPath                  = "/a2a"
)

// CoordinatorSkillHandler executes a coordinator skill requested via A2A JSON-RPC.
type CoordinatorSkillHandler func(ctx context.Context, skill string, payload json.RawMessage) (any, error)

// SkillRequest is the structured JSON payload carried in A2A text messages.
type SkillRequest struct {
	Skill   string          `json:"skill"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// SkillResponse is returned by the A2A coordinator agent.
type SkillResponse struct {
	OK      bool   `json:"ok"`
	Skill   string `json:"skill"`
	TraceID string `json:"trace_id,omitempty"`
	Result  any    `json:"result,omitempty"`
	Error   string `json:"error,omitempty"`
}

// CoordinatorConfig configures the ADK v2 / A2A v2 coordinator endpoint.
type CoordinatorConfig struct {
	PublicURL string
	Version   string
	Handler   CoordinatorSkillHandler
}

// Coordinator exposes the A2A AgentCard and JSON-RPC HTTP handlers.
type Coordinator struct {
	card           *a2a.AgentCard
	cardHandler    http.Handler
	jsonrpcHandler http.Handler
	skillHandler   CoordinatorSkillHandler
}

// NewCoordinator constructs the A2A v2 Coordinator backed by adka2a/v2.NewExecutor.
func NewCoordinator(cfg CoordinatorConfig) (*Coordinator, error) {
	if strings.TrimSpace(cfg.PublicURL) == "" {
		cfg.PublicURL = "http://localhost:8080"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if strings.TrimSpace(cfg.Version) == "" {
		cfg.Version = "1.0.0"
	}

	c := &Coordinator{
		skillHandler: cfg.Handler,
	}

	adkAg, err := agent.New(agent.Config{
		Name:        "adk-orchestrator",
		Description: "AIOps Control Plane Coordinator: Release Governance, HITL Approvals, Checkpointed Canaries, Prompt-to-Change, and A2A Dispatch.",
		Run:         c.runADKAgent,
	})
	if err != nil {
		return nil, fmt.Errorf("a2a: build ADK v2 agent: %w", err)
	}

	c.card = BuildAgentCard(cfg.PublicURL, cfg.Version, adkAg)

	executor := adka2a.NewExecutor(adka2a.ExecutorConfig{
		RunnerConfig: runner.Config{
			AppName:        "adk-orchestrator",
			Agent:          adkAg,
			SessionService: session.InMemoryService(),
		},
		ExposeErrorDetails: true,
	})
	reqHandler := a2asrv.NewHandler(executor)
	c.jsonrpcHandler = a2asrv.NewJSONRPCHandler(reqHandler)
	c.cardHandler = a2asrv.NewStaticAgentCardHandler(c.card)
	return c, nil
}

// BuildAgentCard constructs the A2A v1.0 AgentCard for adk-orchestrator.
func BuildAgentCard(publicURL, version string, adkAg agent.Agent) *a2a.AgentCard {
	if adkAg != nil {
		_ = adka2a.BuildAgentSkills(adkAg)
	}
	return &a2a.AgentCard{
		Name:        "adk-orchestrator",
		Description: "Next-Gen Distributed AIOps Control Plane Coordinator (A2A v2, Dual-Provider LLM, HITL Policy Gate, Checkpointed Canaries).",
		Version:     version,
		SupportedInterfaces: []*a2a.AgentInterface{
			a2a.NewAgentInterface(strings.TrimRight(publicURL, "/")+JSONRPCPath, a2a.TransportProtocolJSONRPC),
		},
		Capabilities: a2a.AgentCapabilities{
			Streaming:         false,
			PushNotifications: false,
		},
		DefaultInputModes:  []string{"application/json", "text/plain"},
		DefaultOutputModes: []string{"application/json", "text/plain"},
		Skills: []a2a.AgentSkill{
			{
				ID:          "orchestrate_release",
				Name:        "Orchestrate Release",
				Description: "Evaluates Cosign/Trivy/Migration policy gates and starts a checkpointed Gateway API canary or prod HITL approval.",
				Tags:        []string{"cd", "canary", "cosign", "hitl"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          "handle_prompt_intent",
				Name:        "Handle Prompt Intent",
				Description: "Routes natural-language Prompt-to-Change requests to Code-Change PRs or Policy-Gated Live Ops.",
				Tags:        []string{"prompt", "code-change", "live-ops"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
			{
				ID:          "coordinate_incident_remediation",
				Name:        "Coordinate Incident Remediation",
				Description: "Receives root-cause incidents from incident-engine and triggers corroborated dev/stage rollbacks or prod HITL banners.",
				Tags:        []string{"incident", "rca", "rollback"},
				InputModes:  []string{"application/json"},
				OutputModes: []string{"application/json"},
			},
		},
	}
}

// Card returns the coordinator's A2A AgentCard.
func (c *Coordinator) Card() *a2a.AgentCard { return c.card }

// RegisterRoutes mounts BOTH /.well-known/agent-card.json and /.well-known/agent.json
// plus the JSON-RPC /a2a endpoint (optionally wrapped in auth middleware).
func (c *Coordinator) RegisterRoutes(mux *http.ServeMux, protect func(http.Handler) http.Handler) {
	mux.Handle(WellKnownAgentCardPath, c.cardHandler)
	mux.Handle(WellKnownAgentCardCompatPath, c.cardHandler)
	rpc := c.jsonrpcHandler
	if protect != nil {
		rpc = protect(rpc)
	}
	mux.Handle(JSONRPCPath, rpc)
}

func (c *Coordinator) runADKAgent(ctx agent.InvocationContext) iter.Seq2[*session.Event, error] {
	return func(yield func(*session.Event, error) bool) {
		var rawInput string
		if uc := ctx.UserContent(); uc != nil {
			for _, p := range uc.Parts {
				if p != nil && p.Text != "" {
					rawInput += p.Text
				}
			}
		}

		var req SkillRequest
		if err := json.Unmarshal([]byte(strings.TrimSpace(rawInput)), &req); err != nil {
			req = SkillRequest{Skill: "orchestrate_release", Payload: json.RawMessage(fmt.Sprintf("%q", rawInput))}
		}

		traceID := ""
		if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
			traceID = sc.TraceID().String()
		}

		resp := SkillResponse{
			OK:      true,
			Skill:   req.Skill,
			TraceID: traceID,
		}
		if c.skillHandler != nil {
			res, err := c.skillHandler(ctx, req.Skill, req.Payload)
			if err != nil {
				resp.OK = false
				resp.Error = err.Error()
			} else {
				resp.Result = res
			}
		} else {
			resp.Result = map[string]any{"status": "accepted", "skill": req.Skill}
		}

		b, _ := json.Marshal(resp)
		ev := session.NewEvent(ctx, ctx.InvocationID())
		ev.Author = "adk-orchestrator"
		ev.LLMResponse = model.LLMResponse{
			Content: &genai.Content{
				Role:  "model",
				Parts: []*genai.Part{{Text: string(b)}},
			},
			TurnComplete: true,
		}
		yield(ev, nil)
	}
}

// ErrPeerNotConfigured indicates no peer A2A URL is configured.
var ErrPeerNotConfigured = errors.New("a2a: peer agent URL is not configured")

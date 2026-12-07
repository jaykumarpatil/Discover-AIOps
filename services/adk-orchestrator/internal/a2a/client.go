package a2a

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2aclient"
	"github.com/a2aproject/a2a-go/v2/a2aclient/agentcard"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// PeerClientConfig configures an authenticated, trace-propagating A2A v2 client.
type PeerClientConfig struct {
	BearerToken string
	HTTPClient  *http.Client
	Timeout     time.Duration
}

// PeerClientFactory resolves peer AgentCards and dispatches A2A v2 JSON-RPC calls
// to a2a-sync-agent and incident-engine, injecting W3C traceparent and Authorization: Bearer.
type PeerClientFactory struct {
	bearerToken string
	httpClient  *http.Client
	resolver    *agentcard.Resolver
}

// NewPeerClientFactory constructs a PeerClientFactory with tracing + Bearer transport.
func NewPeerClientFactory(cfg PeerClientConfig) *PeerClientFactory {
	baseTransport := http.DefaultTransport
	if cfg.HTTPClient != nil && cfg.HTTPClient.Transport != nil {
		baseTransport = cfg.HTTPClient.Transport
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	httpClient := &http.Client{
		Timeout: timeout,
		Transport: &traceAuthTransport{
			base:        baseTransport,
			bearerToken: strings.TrimSpace(cfg.BearerToken),
		},
	}
	return &PeerClientFactory{
		bearerToken: strings.TrimSpace(cfg.BearerToken),
		httpClient:  httpClient,
		resolver:    agentcard.NewResolver(httpClient),
	}
}

// HTTPClient returns the configured tracing+auth HTTP client.
func (f *PeerClientFactory) HTTPClient() *http.Client { return f.httpClient }

// ResolveAndConnect resolves a peer's AgentCard (trying /.well-known/agent-card.json)
// and creates an authenticated A2A v2 client.
func (f *PeerClientFactory) ResolveAndConnect(ctx context.Context, peerBaseURL string) (*a2aclient.Client, *a2a.AgentCard, error) {
	base := strings.TrimRight(strings.TrimSpace(peerBaseURL), "/")
	if base == "" {
		return nil, nil, ErrPeerNotConfigured
	}
	card, err := f.resolver.Resolve(ctx, base)
	if err != nil {
		return nil, nil, fmt.Errorf("a2a: resolve agent card at %s: %w", base, err)
	}
	client, err := a2aclient.NewFromCard(ctx, card, a2aclient.WithJSONRPCTransport(f.httpClient))
	if err != nil {
		return nil, card, fmt.Errorf("a2a: build client for %s: %w", card.Name, err)
	}
	return client, card, nil
}

// InvokeSkill resolves peerBaseURL, sends a structured SkillRequest via A2A SendMessage,
// and decodes the text response payload.
func (f *PeerClientFactory) InvokeSkill(ctx context.Context, peerBaseURL, skill string, payload any) (json.RawMessage, error) {
	client, _, err := f.ResolveAndConnect(ctx, peerBaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = client.Destroy() }()

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("a2a: marshal payload: %w", err)
	}
	reqJSON, err := json.Marshal(SkillRequest{
		Skill:   skill,
		Payload: payloadBytes,
	})
	if err != nil {
		return nil, err
	}

	msg := a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(string(reqJSON)))
	res, err := client.SendMessage(ctx, &a2a.SendMessageRequest{Message: msg})
	if err != nil {
		return nil, fmt.Errorf("a2a: invoke skill %q at %s: %w", skill, peerBaseURL, err)
	}
	text := extractTextFromResult(res)
	if text == "" {
		raw, _ := json.Marshal(res)
		return raw, nil
	}
	return json.RawMessage(text), nil
}

func extractTextFromResult(res a2a.SendMessageResult) string {
	switch v := res.(type) {
	case *a2a.Message:
		return joinTextParts(v.Parts)
	case *a2a.Task:
		if v.Status.Message != nil {
			if t := joinTextParts(v.Status.Message.Parts); t != "" {
				return t
			}
		}
		for i := len(v.Artifacts) - 1; i >= 0; i-- {
			if t := joinTextParts(v.Artifacts[i].Parts); t != "" {
				return t
			}
		}
		for i := len(v.History) - 1; i >= 0; i-- {
			if v.History[i].Role == a2a.MessageRoleAgent {
				if t := joinTextParts(v.History[i].Parts); t != "" {
					return t
				}
			}
		}
	}
	return ""
}

func joinTextParts(parts a2a.ContentParts) string {
	var b strings.Builder
	for _, p := range parts {
		if p != nil && p.Text() != "" {
			b.WriteString(p.Text())
		}
	}
	return b.String()
}

// traceAuthTransport injects W3C traceparent/baggage and internal Bearer auth on every peer call.
type traceAuthTransport struct {
	base        http.RoundTripper
	bearerToken string
}

func (t *traceAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	if t.bearerToken != "" && cloned.Header.Get("Authorization") == "" {
		cloned.Header.Set("Authorization", "Bearer "+t.bearerToken)
	}
	otel.GetTextMapPropagator().Inject(req.Context(), propagation.HeaderCarrier(cloned.Header))
	return t.base.RoundTrip(cloned)
}

package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/discover-aiops/aiops/pkg/events"
)

const (
	// DefaultBaseDomain is ONLY used as a runtime fallback when AIOPS_BASE_DOMAIN
	// is unset in the container environment (02-ui-ux-spec.md §2.2).
	DefaultBaseDomain = "demo.test"

	DefaultPort                 = 8084
	DefaultProfile              = "ha"
	DefaultOrchestratorURL      = "http://adk-orchestrator.aiops.svc.cluster.local:8080"
	DefaultNATSURL              = "nats://nats.messaging.svc.cluster.local:4222"
	DefaultSSEKeepaliveInterval = 15 * time.Second
	DefaultSessionTTL           = 12 * time.Hour
	DefaultSSEBufferSize        = 128

	// Canonical Grafana dashboard UIDs (01-research-and-blockers.md §4.12).
	DashboardRolloutProgress = "aiops-rollout-progress"
	DashboardLokiLogs        = "aiops-loki-logs"
	DashboardNetworkTraffic  = "aiops-network-traffic"
	DashboardContractHealth  = "aiops-contract-health"
)

// Config holds runtime configuration for services/ui-dashboard.
type Config struct {
	Port                   int
	BaseDomain             string
	Profile                string
	OrchestratorURL        string
	NATSURL                string
	OperatorToken          string
	TLSCAFile              string
	OTLPEndpoint           string
	OTLPInsecure           bool
	AllowInsecureCookie    bool
	SessionTTL             time.Duration
	DeadManCheckInterval   time.Duration
	DeadManStaleThreshold  time.Duration
	SSEKeepaliveInterval   time.Duration
	SSEBufferSize          int
	ProxyTimeout           time.Duration
}

// LoadFromEnv loads runtime configuration from environment variables with safe defaults.
func LoadFromEnv() Config {
	baseDomain := strings.TrimSpace(os.Getenv("AIOPS_BASE_DOMAIN"))
	if baseDomain == "" {
		baseDomain = DefaultBaseDomain
	}
	baseDomain = sanitizeDomain(baseDomain)

	profile := strings.TrimSpace(os.Getenv("AIOPS_PROFILE"))
	if profile == "" {
		profile = DefaultProfile
	}

	port := DefaultPort
	if raw := firstNonEmpty(os.Getenv("AIOPS_UI_PORT"), os.Getenv("PORT")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 65535 {
			port = parsed
		}
	}

	orchURL := strings.TrimRight(strings.TrimSpace(os.Getenv("AIOPS_ORCHESTRATOR_URL")), "/")
	if orchURL == "" {
		orchURL = DefaultOrchestratorURL
	}

	natsURL := strings.TrimSpace(os.Getenv("NATS_URL"))
	if natsURL == "" {
		natsURL = DefaultNATSURL
	}

	return Config{
		Port:                  port,
		BaseDomain:            baseDomain,
		Profile:               profile,
		OrchestratorURL:       orchURL,
		NATSURL:               natsURL,
		OperatorToken:         strings.TrimSpace(os.Getenv("AIOPS_OPERATOR_TOKEN")),
		TLSCAFile:             strings.TrimSpace(firstNonEmpty(os.Getenv("AIOPS_TLS_CA_FILE"), os.Getenv("SSL_CERT_FILE"))),
		OTLPEndpoint:          strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),
		OTLPInsecure:          parseBool(os.Getenv("OTEL_EXPORTER_OTLP_INSECURE"), true),
		AllowInsecureCookie:   parseBool(os.Getenv("AIOPS_COOKIE_INSECURE"), false),
		SessionTTL:            parseDuration(os.Getenv("AIOPS_SESSION_TTL"), DefaultSessionTTL),
		DeadManCheckInterval:  parseDuration(os.Getenv("AIOPS_DEADMAN_CHECK_INTERVAL"), events.DeadManCheckInterval),
		DeadManStaleThreshold: parseDuration(os.Getenv("AIOPS_DEADMAN_STALE_THRESHOLD"), events.DeadManStaleThreshold),
		SSEKeepaliveInterval:  parseDuration(os.Getenv("AIOPS_SSE_KEEPALIVE_INTERVAL"), DefaultSSEKeepaliveInterval),
		SSEBufferSize:         parseInt(os.Getenv("AIOPS_SSE_BUFFER_SIZE"), DefaultSSEBufferSize),
		ProxyTimeout:          parseDuration(os.Getenv("AIOPS_PROXY_TIMEOUT"), 30*time.Second),
	}
}

// EnvURLs holds infinite-repo ingress base URLs per environment.
type EnvURLs struct {
	Dev   string `json:"dev"`
	Stage string `json:"stage"`
	Prod  string `json:"prod"`
}

// SurfaceURLs holds nested dynamic platform surface URLs.
type SurfaceURLs struct {
	UI      string `json:"ui"`
	Gitea   string `json:"gitea"`
	Code    string `json:"code"`
	Grafana string `json:"grafana"`
	MCP     string `json:"mcp"`
}

// GrafanaDashboards holds the 4 canonical GitOps-provisioned Grafana dashboard UIDs.
type GrafanaDashboards struct {
	RolloutProgress string `json:"rollout_progress"`
	LokiLogs        string `json:"loki_logs"`
	NetworkTraffic  string `json:"network_traffic"`
	ContractHealth  string `json:"contract_health"`
}

// LLMByEnv maps each environment to its configured LLM provider label.
type LLMByEnv struct {
	Dev   string `json:"dev"`
	Stage string `json:"stage"`
	Prod  string `json:"prod"`
}

// AuthStatus summarizes the current browser BFF session without ever exposing tokens.
type AuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	OperatorID    string `json:"operator_id"`
}

// UIConfig is returned by GET /api/v1/ui-config and embedded into index.html
// inside <script id="aiops-config" type="application/json">.
type UIConfig struct {
	BaseDomain        string            `json:"base_domain"`
	Profile           string            `json:"profile"`
	UIURL             string            `json:"ui_url"`
	GiteaURL          string            `json:"gitea_url"`
	CodeURL           string            `json:"code_url"`
	GrafanaURL        string            `json:"grafana_url"`
	MCPURL            string            `json:"mcp_url"`
	EnvURLs           EnvURLs           `json:"env_urls"`
	URLs              SurfaceURLs       `json:"urls"`
	GrafanaDashboards GrafanaDashboards `json:"grafana_dashboards"`
	LLMByEnv          LLMByEnv          `json:"llm_by_env"`
	AuthStatus        AuthStatus        `json:"auth_status"`
}

// BuildUIConfig constructs a live UIConfig derived dynamically from BaseDomain.
func (c Config) BuildUIConfig(authStatus AuthStatus) UIConfig {
	domain := sanitizeDomain(c.BaseDomain)
	if domain == "" {
		domain = DefaultBaseDomain
	}
	profile := c.Profile
	if profile == "" {
		profile = DefaultProfile
	}

	uiURL := fmt.Sprintf("https://ui.%s", domain)
	giteaURL := fmt.Sprintf("https://gitea.%s", domain)
	codeURL := fmt.Sprintf("https://code.%s", domain)
	grafanaURL := fmt.Sprintf("https://grafana.%s", domain)
	mcpURL := uiURL + "/mcp"

	return UIConfig{
		BaseDomain: domain,
		Profile:    profile,
		UIURL:      uiURL,
		GiteaURL:   giteaURL,
		CodeURL:    codeURL,
		GrafanaURL: grafanaURL,
		MCPURL:     mcpURL,
		EnvURLs: EnvURLs{
			Dev:   fmt.Sprintf("https://dev.%s", domain),
			Stage: fmt.Sprintf("https://stage.%s", domain),
			Prod:  fmt.Sprintf("https://prod.%s", domain),
		},
		URLs: SurfaceURLs{
			UI:      uiURL,
			Gitea:   giteaURL,
			Code:    codeURL,
			Grafana: grafanaURL,
			MCP:     mcpURL,
		},
		GrafanaDashboards: GrafanaDashboards{
			RolloutProgress: DashboardRolloutProgress,
			LokiLogs:        DashboardLokiLogs,
			NetworkTraffic:  DashboardNetworkTraffic,
			ContractHealth:  DashboardContractHealth,
		},
		LLMByEnv: LLMByEnv{
			Dev:   "LM Studio (Qwen 4)",
			Stage: "Google Gemini",
			Prod:  "Google Gemini",
		},
		AuthStatus: authStatus,
	}
}

func sanitizeDomain(raw string) string {
	d := strings.TrimSpace(raw)
	d = strings.TrimPrefix(d, "https://")
	d = strings.TrimPrefix(d, "http://")
	d = strings.Trim(d, "/.")
	// Strip characters that could break CSP header interpolation.
	var b strings.Builder
	b.Grow(len(d))
	for _, r := range d {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == ':' {
			b.WriteRune(r)
		}
	}
	return strings.ToLower(b.String())
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func parseDuration(raw string, fallback time.Duration) time.Duration {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	if err != nil || d <= 0 {
		return fallback
	}
	return d
}

func parseInt(raw string, fallback int) int {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	v, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

func parseBool(raw string, fallback bool) bool {
	if strings.TrimSpace(raw) == "" {
		return fallback
	}
	v, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return fallback
	}
	return v
}

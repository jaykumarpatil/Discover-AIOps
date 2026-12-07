// Package config loads runtime configuration and parses .aiops.yaml service
// contracts for services/adk-orchestrator.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBaseDomain         = "demo.test"
	DefaultListenAddr         = ":8080"
	DefaultMetricsAddr        = ":9090"
	DefaultStoreDriver        = "sqlite"
	DefaultSQLitePath         = "/data/aiops.db"
	DefaultLMStudioBaseURL    = "http://host.docker.internal:1234/v1"
	DefaultLMStudioModel      = "qwen-4"
	DefaultGeminiStageModel   = "gemini-2.5-flash"
	DefaultGeminiProdModel    = "gemini-2.5-pro"
	DefaultDailyGeminiUSDCap  = 10.0
	DefaultNATSURL            = "nats://nats.messaging.svc.cluster.local:4222"
	DefaultA2ASyncAgentURL    = "http://a2a-sync-agent.aiops.svc.cluster.local:8082"
	DefaultIncidentEngineURL  = "http://incident-engine.aiops.svc.cluster.local:8083"
	DefaultPublicURL          = "http://adk-orchestrator.aiops.svc.cluster.local:8080"
	DefaultProfile            = "lite"
	DefaultCosignPubKeyPath   = "/var/run/secrets/aiops/cosign-pub-key/cosign.pub"
	DefaultCACertPath         = "/etc/ssl/aiops/ca.crt"
	DefaultOTLPEndpoint       = "otel-collector.observability.svc.cluster.local:4317"
	DefaultHeartbeatInterval  = 10 * time.Second
	DefaultApprovalTTL        = 15 * time.Minute
	DefaultRollbackCooldown   = 10 * time.Minute
	DefaultLeaseTTL           = 120 * time.Second
)

// Config holds all runtime settings for adk-orchestrator.
// Zero domains are hardcoded: all URLs derive dynamically from BaseDomain.
type Config struct {
	BaseDomain         string
	Profile            string
	PodName            string
	ListenAddr         string
	MetricsAddr        string
	PublicURL          string

	// Dual Storage (sqlite | postgres)
	StoreDriver string
	SQLitePath  string
	PostgresDSN string

	// NATS JetStream
	NATSURL      string
	NATSReplicas int

	// Gitea
	GiteaURL           string
	GiteaToken         string
	GiteaWebhookSecret string
	CACertPath         string

	// Dual-Provider LLM
	LMStudioBaseURL   string
	LMStudioModel     string
	GeminiAPIKey      string
	GeminiStageModel  string
	GeminiProdModel   string
	DailyGeminiUSDCap float64

	// Security & Auth
	OperatorToken       string
	InternalBearerToken string
	CosignPubKeyPath    string

	// Peer A2A Services
	A2ASyncAgentURL   string
	IncidentEngineURL string

	// Generic Signed Webhook Notifier
	WebhookAlertURL    string
	WebhookAlertSecret string

	// Telemetry
	OTLPEndpoint string
	OTLPInsecure bool

	// Timings
	HeartbeatInterval time.Duration
	ApprovalTTL       time.Duration
	RollbackCooldown  time.Duration
	LeaseTTL          time.Duration
}

// LoadFromEnv loads Config from environment variables with canonical defaults.
func LoadFromEnv() Config {
	domain := envOrDefault("AIOPS_BASE_DOMAIN", DefaultBaseDomain)
	profile := strings.ToLower(envOrDefault("AIOPS_PROFILE", DefaultProfile))
	natsReplicas := 1
	if profile == "ha" {
		natsReplicas = 3
	}
	if v := os.Getenv("NATS_REPLICAS"); v != "" {
		if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
			natsReplicas = parsed
		}
	}

	dailyCap := DefaultDailyGeminiUSDCap
	if v := os.Getenv("AIOPS_DAILY_GEMINI_USD_CAP"); v != "" {
		if parsed, err := strconv.ParseFloat(v, 64); err == nil && parsed > 0 {
			dailyCap = parsed
		}
	}

	giteaURL := os.Getenv("GITEA_URL")
	if strings.TrimSpace(giteaURL) == "" {
		giteaURL = fmt.Sprintf("https://gitea.%s", domain)
	}

	podName := os.Getenv("POD_NAME")
	if strings.TrimSpace(podName) == "" {
		if host, err := os.Hostname(); err == nil && host != "" {
			podName = host
		} else {
			podName = "adk-orchestrator-local"
		}
	}

	return Config{
		BaseDomain:          domain,
		Profile:             profile,
		PodName:             podName,
		ListenAddr:          envOrDefault("LISTEN_ADDR", DefaultListenAddr),
		MetricsAddr:         envOrDefault("METRICS_ADDR", DefaultMetricsAddr),
		PublicURL:           envOrDefault("A2A_PUBLIC_URL", DefaultPublicURL),
		StoreDriver:         strings.ToLower(envOrDefault("STORE_DRIVER", DefaultStoreDriver)),
		SQLitePath:          envOrDefault("SQLITE_PATH", DefaultSQLitePath),
		PostgresDSN:         os.Getenv("POSTGRES_DSN"),
		NATSURL:             envOrDefault("NATS_URL", DefaultNATSURL),
		NATSReplicas:        natsReplicas,
		GiteaURL:            giteaURL,
		GiteaToken:          os.Getenv("GITEA_TOKEN"),
		GiteaWebhookSecret:  os.Getenv("GITEA_WEBHOOK_SECRET"),
		CACertPath:          envOrDefault("SSL_CERT_FILE", DefaultCACertPath),
		LMStudioBaseURL:     envOrDefault("LMSTUDIO_BASE_URL", DefaultLMStudioBaseURL),
		LMStudioModel:       envOrDefault("LMSTUDIO_MODEL", DefaultLMStudioModel),
		GeminiAPIKey:        os.Getenv("GEMINI_API_KEY"),
		GeminiStageModel:    envOrDefault("GEMINI_STAGE_MODEL", DefaultGeminiStageModel),
		GeminiProdModel:     envOrDefault("GEMINI_PROD_MODEL", DefaultGeminiProdModel),
		DailyGeminiUSDCap:   dailyCap,
		OperatorToken:       os.Getenv("AIOPS_OPERATOR_TOKEN"),
		InternalBearerToken: os.Getenv("AIOPS_INTERNAL_BEARER_TOKEN"),
		CosignPubKeyPath:    envOrDefault("COSIGN_PUB_KEY_PATH", DefaultCosignPubKeyPath),
		A2ASyncAgentURL:     envOrDefault("A2A_SYNC_AGENT_URL", DefaultA2ASyncAgentURL),
		IncidentEngineURL:   envOrDefault("INCIDENT_ENGINE_URL", DefaultIncidentEngineURL),
		WebhookAlertURL:     os.Getenv("WEBHOOK_ALERT_URL"),
		WebhookAlertSecret:  os.Getenv("WEBHOOK_ALERT_SECRET"),
		OTLPEndpoint:        envOrDefault("OTEL_EXPORTER_OTLP_ENDPOINT", DefaultOTLPEndpoint),
		OTLPInsecure:        envBool("OTEL_EXPORTER_OTLP_INSECURE", true),
		HeartbeatInterval:   DefaultHeartbeatInterval,
		ApprovalTTL:         DefaultApprovalTTL,
		RollbackCooldown:    DefaultRollbackCooldown,
		LeaseTTL:            DefaultLeaseTTL,
	}
}

// RepoIngressURL returns the infinite-repo path ingress URL `https://<env>.<domain>/<repo>/`.
func (c Config) RepoIngressURL(env, repo string) string {
	d := strings.TrimSpace(c.BaseDomain)
	if d == "" {
		d = DefaultBaseDomain
	}
	return fmt.Sprintf("https://%s.%s/%s/", env, d, repo)
}

// GiteaRepoURL returns `https://gitea.<domain>/<owner>/<repo>`.
func (c Config) GiteaRepoURL(owner, repo string) string {
	d := strings.TrimSpace(c.BaseDomain)
	if d == "" {
		d = DefaultBaseDomain
	}
	return fmt.Sprintf("https://gitea.%s/%s/%s", d, owner, repo)
}

// VSCodeRepoURL returns `https://code.<domain>/?folder=/home/workspace/<owner>/<repo>`.
func (c Config) VSCodeRepoURL(owner, repo string) string {
	d := strings.TrimSpace(c.BaseDomain)
	if d == "" {
		d = DefaultBaseDomain
	}
	return fmt.Sprintf("https://code.%s/?folder=/home/workspace/%s/%s", d, owner, repo)
}

func envOrDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if v == "" {
		return def
	}
	return v == "1" || v == "true" || v == "yes"
}

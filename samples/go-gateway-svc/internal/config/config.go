package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds runtime configuration for go-gateway-svc.
type Config struct {
	AppEnv              string
	ServiceName         string
	HTTPAddr            string
	AdminAddr           string
	OrdersServiceURL    string
	InventoryServiceURL string
	OTLPEndpoint        string

	InboundTimeout   time.Duration
	OrdersTimeout    time.Duration
	OrdersMaxRetries int
	OrdersBackoff    time.Duration

	InventoryTimeout    time.Duration
	InventoryMaxRetries int
	InventoryBackoff    time.Duration
}

// Load reads configuration from environment variables with safe defaults aligned to .aiops.yaml.
func Load() Config {
	env := strings.ToLower(strings.TrimSpace(getEnv("APP_ENV", "dev")))
	if env == "" {
		env = "dev"
	}
	return Config{
		AppEnv:              env,
		ServiceName:         getEnv("SERVICE_NAME", "go-gateway-svc"),
		HTTPAddr:            getEnv("HTTP_ADDR", ":8080"),
		AdminAddr:           getEnv("ADMIN_ADDR", ":6060"),
		OrdersServiceURL:    strings.TrimRight(getEnv("ORDERS_SERVICE_URL", "http://node-orders-svc:3001"), "/"),
		InventoryServiceURL: strings.TrimRight(getEnv("INVENTORY_SERVICE_URL", "http://java-inventory-svc:8081"), "/"),
		OTLPEndpoint:        strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),

		InboundTimeout:   time.Duration(getEnvInt("INBOUND_TIMEOUT_MS", 8000)) * time.Millisecond,
		OrdersTimeout:    time.Duration(getEnvInt("ORDERS_TIMEOUT_MS", 2500)) * time.Millisecond,
		OrdersMaxRetries: getEnvInt("ORDERS_MAX_RETRIES", 1),
		OrdersBackoff:    time.Duration(getEnvInt("ORDERS_BACKOFF_MS", 150)) * time.Millisecond,

		InventoryTimeout:    time.Duration(getEnvInt("INVENTORY_TIMEOUT_MS", 800)) * time.Millisecond,
		InventoryMaxRetries: getEnvInt("INVENTORY_MAX_RETRIES", 1),
		InventoryBackoff:    time.Duration(getEnvInt("INVENTORY_BACKOFF_MS", 100)) * time.Millisecond,
	}
}

// IsProd returns true strictly when APP_ENV is "prod".
func (c Config) IsProd() bool {
	return strings.EqualFold(strings.TrimSpace(c.AppEnv), "prod")
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v, ok := os.LookupEnv(key)
	if !ok || v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

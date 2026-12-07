export interface AppConfig {
  appEnv: string;
  serviceName: string;
  host: string;
  port: number;
  adminPort: number;
  inventoryServiceUrl: string;
  riskServiceUrl: string;
  otlpEndpoint: string;
  inboundTimeoutMs: number;
  inventoryTimeoutMs: number;
  inventoryMaxRetries: number;
  inventoryBackoffMs: number;
  riskTimeoutMs: number;
  riskMaxRetries: number;
  riskBackoffMs: number;
}

function getEnvInt(name: string, fallback: number): number {
  const raw = process.env[name];
  if (!raw) return fallback;
  const parsed = Number.parseInt(raw, 10);
  return Number.isFinite(parsed) ? parsed : fallback;
}

export function loadConfig(overrides: Partial<AppConfig> = {}): AppConfig {
  const appEnv = (overrides.appEnv ?? process.env.APP_ENV ?? "dev").trim().toLowerCase() || "dev";
  return {
    appEnv,
    serviceName: overrides.serviceName ?? process.env.SERVICE_NAME ?? "node-orders-svc",
    host: overrides.host ?? process.env.HOST ?? "0.0.0.0",
    port: overrides.port ?? getEnvInt("PORT", 3001),
    adminPort: overrides.adminPort ?? getEnvInt("ADMIN_PORT", 3002),
    inventoryServiceUrl: (
      overrides.inventoryServiceUrl ??
      process.env.INVENTORY_SERVICE_URL ??
      "http://java-inventory-svc:8081"
    ).replace(/\/+$/, ""),
    riskServiceUrl: (
      overrides.riskServiceUrl ??
      process.env.RISK_SERVICE_URL ??
      "http://python-ml-risk-svc:8000"
    ).replace(/\/+$/, ""),
    otlpEndpoint: (overrides.otlpEndpoint ?? process.env.OTEL_EXPORTER_OTLP_ENDPOINT ?? "").trim(),
    inboundTimeoutMs: overrides.inboundTimeoutMs ?? getEnvInt("INBOUND_TIMEOUT_MS", 4000),
    inventoryTimeoutMs: overrides.inventoryTimeoutMs ?? getEnvInt("INVENTORY_TIMEOUT_MS", 800),
    inventoryMaxRetries: overrides.inventoryMaxRetries ?? getEnvInt("INVENTORY_MAX_RETRIES", 1),
    inventoryBackoffMs: overrides.inventoryBackoffMs ?? getEnvInt("INVENTORY_BACKOFF_MS", 100),
    riskTimeoutMs: overrides.riskTimeoutMs ?? getEnvInt("RISK_TIMEOUT_MS", 900),
    riskMaxRetries: overrides.riskMaxRetries ?? getEnvInt("RISK_MAX_RETRIES", 1),
    riskBackoffMs: overrides.riskBackoffMs ?? getEnvInt("RISK_BACKOFF_MS", 100)
  };
}

export function isProdEnv(cfg: AppConfig): boolean {
  return cfg.appEnv.trim().toLowerCase() === "prod";
}

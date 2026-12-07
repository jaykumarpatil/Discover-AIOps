import { context, propagation, SpanKind, SpanStatusCode, trace } from "@opentelemetry/api";
import type { AppConfig } from "./config.js";

export interface ReserveInventoryInput {
  order_id: string;
  sku: string;
  quantity: number;
}

export interface ReserveInventoryResult {
  reserved: boolean;
  reservation_id: string;
  remaining_stock?: number;
}

export interface RiskScoreInput {
  order_id: string;
  customer_id: string;
  sku: string;
  quantity: number;
  amount_cents: number;
  currency: string;
}

export interface RiskScoreResult {
  risk_score: number;
  decision: string;
}

export class DownstreamError extends Error {
  public readonly statusCode: number;
  public readonly service: string;

  constructor(service: string, statusCode: number, message: string) {
    super(message);
    this.service = service;
    this.statusCode = statusCode;
  }
}

export class DownstreamClient {
  private readonly cfg: AppConfig;
  private readonly tracer = trace.getTracer("node-orders-svc.downstream");

  constructor(cfg: AppConfig) {
    this.cfg = cfg;
  }

  public async checkHealth(baseUrl: string, timeoutMs: number): Promise<boolean> {
    try {
      const headers: Record<string, string> = {};
      propagation.inject(context.active(), headers);
      const res = await fetch(`${baseUrl}/livez`, {
        method: "GET",
        headers,
        signal: AbortSignal.timeout(timeoutMs)
      });
      return res.ok;
    } catch {
      return false;
    }
  }

  public async reserveInventory(input: ReserveInventoryInput): Promise<ReserveInventoryResult> {
    const data = await this.requestWithRetry<Record<string, unknown>>(
      "java-inventory-svc",
      `${this.cfg.inventoryServiceUrl}/inventory/reserve`,
      "POST",
      input,
      this.cfg.inventoryTimeoutMs,
      this.cfg.inventoryMaxRetries,
      this.cfg.inventoryBackoffMs
    );

    const reserved = typeof data.reserved === "boolean" ? data.reserved : data.status !== "rejected";
    const reservationId =
      typeof data.reservation_id === "string"
        ? data.reservation_id
        : typeof data.reservationId === "string"
          ? data.reservationId
          : `res-${input.order_id}`;

    return {
      reserved,
      reservation_id: reservationId,
      remaining_stock:
        typeof data.remaining_stock === "number" ? data.remaining_stock : undefined
    };
  }

  public async scoreRisk(input: RiskScoreInput): Promise<RiskScoreResult> {
    const data = await this.requestWithRetry<Record<string, unknown>>(
      "python-ml-risk-svc",
      `${this.cfg.riskServiceUrl}/risk/score`,
      "POST",
      input,
      this.cfg.riskTimeoutMs,
      this.cfg.riskMaxRetries,
      this.cfg.riskBackoffMs
    );

    const rawScore =
      typeof data.risk_score === "number"
        ? data.risk_score
        : typeof data.score === "number"
          ? data.score
          : 0.1;

    const rawDecision =
      typeof data.decision === "string"
        ? data.decision
        : typeof data.risk_decision === "string"
          ? data.risk_decision
          : rawScore >= 0.85
            ? "reject"
            : "allow";

    return {
      risk_score: rawScore,
      decision: rawDecision
    };
  }

  private async requestWithRetry<T>(
    service: string,
    url: string,
    method: string,
    payload: unknown,
    timeoutMs: number,
    maxRetries: number,
    backoffMs: number
  ): Promise<T> {
    const attempts = 1 + Math.max(0, maxRetries);
    let lastErr: unknown;

    return this.tracer.startActiveSpan(
      `HTTP ${method} ${service}`,
      { kind: SpanKind.CLIENT },
      async (span) => {
        try {
          for (let attempt = 0; attempt < attempts; attempt++) {
            if (attempt > 0 && backoffMs > 0) {
              await new Promise((r) => setTimeout(r, backoffMs));
            }

            const headers: Record<string, string> = {
              "content-type": "application/json",
              accept: "application/json"
            };
            // Explicitly propagate W3C traceparent + baggage from active OTel context.
            propagation.inject(context.active(), headers);

            try {
              const res = await fetch(url, {
                method,
                headers,
                body: JSON.stringify(payload),
                signal: AbortSignal.timeout(timeoutMs)
              });

              const text = await res.text();
              if (res.status >= 500 && attempt < attempts - 1) {
                lastErr = new DownstreamError(service, res.status, `${service} returned HTTP ${res.status}: ${text}`);
                continue;
              }
              if (!res.ok) {
                throw new DownstreamError(service, res.status, `${service} returned HTTP ${res.status}: ${text}`);
              }
              span.setStatus({ code: SpanStatusCode.OK });
              return (text ? JSON.parse(text) : {}) as T;
            } catch (err) {
              if (err instanceof DownstreamError && err.statusCode < 500) {
                throw err;
              }
              lastErr = err;
              if (attempt === attempts - 1) {
                throw err;
              }
            }
          }
          throw lastErr;
        } catch (err) {
          span.setStatus({
            code: SpanStatusCode.ERROR,
            message: err instanceof Error ? err.message : String(err)
          });
          throw err;
        } finally {
          span.end();
        }
      }
    );
  }
}

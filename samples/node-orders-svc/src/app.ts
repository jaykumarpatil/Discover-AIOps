import { randomUUID } from "node:crypto";
import { context, propagation, SpanKind, SpanStatusCode, trace } from "@opentelemetry/api";
import Fastify, { type FastifyInstance } from "fastify";
import { ChaosController } from "./chaos.js";
import { isProdEnv, type AppConfig } from "./config.js";
import { DownstreamClient, DownstreamError } from "./downstream.js";
import { buildAdminApp } from "./profiler.js";
import { createMetrics, type MetricsBundle } from "./telemetry.js";
import { AsyncResponseValidator, loadOpenAPIRaw } from "./validator.js";

export interface OrderRecord {
  order_id: string;
  customer_id: string;
  sku: string;
  quantity: number;
  amount_cents: number;
  currency: string;
  status: string;
  reservation_id: string;
  risk_score: number;
  risk_decision: string;
  created_at: string;
  links: Record<string, string>;
}

export interface BuiltApps {
  publicApp: FastifyInstance;
  adminApp: FastifyInstance;
  metrics: MetricsBundle;
  validator: AsyncResponseValidator | null;
  chaos: ChaosController | null;
  close: () => Promise<void>;
}

export interface BuildAppOptions {
  exitFn?: (code: number) => void;
  collectDefaultMetrics?: boolean;
}

export function buildApps(cfg: AppConfig, opts: BuildAppOptions = {}): BuiltApps {
  const metrics = createMetrics(opts.collectDefaultMetrics ?? true);
  const downstream = new DownstreamClient(cfg);
  const openApiRaw = loadOpenAPIRaw();
  const prod = isProdEnv(cfg);
  const orders = new Map<string, OrderRecord>();
  const tracer = trace.getTracer("node-orders-svc.http");

  const validator = prod
    ? null
    : new AsyncResponseValidator(openApiRaw, cfg.appEnv, cfg.serviceName, metrics.contractViolations);

  const chaos = prod
    ? null
    : new ChaosController(cfg.appEnv, metrics.chaosInjectedTotal, opts.exitFn ?? ((code) => process.exit(code)));

  const publicApp = Fastify({ logger: false });

  // Propagate W3C traceparent + baggage on every incoming request and record Prometheus metrics.
  publicApp.addHook("onRequest", (request, _reply, done) => {
    const startNs = process.hrtime.bigint();
    (request as unknown as { __startNs?: bigint }).__startNs = startNs;

    const extractedCtx = propagation.extract(context.active(), request.headers);
    const routePath = request.routeOptions?.url || request.url;
    const span = tracer.startSpan(
      `${request.method} ${routePath}`,
      { kind: SpanKind.SERVER },
      extractedCtx
    );
    const spanCtx = trace.setSpan(extractedCtx, span);
    (request as unknown as { __otelSpan?: ReturnType<typeof tracer.startSpan> }).__otelSpan = span;

    context.with(spanCtx, () => {
      done();
    });
  });

  publicApp.addHook("onSend", (request, reply, payload, done) => {
    const route = request.routeOptions?.url || request.url;
    if (validator && route !== "/metrics" && route !== "/openapi.yaml" && !route.startsWith("/chaos/")) {
      validator.validateAsync(request.method, route, reply.statusCode, payload);
    }
    done(null, payload);
  });

  publicApp.addHook("onResponse", (request, reply, done) => {
    const route = request.routeOptions?.url || request.url;
    const startNs = (request as unknown as { __startNs?: bigint }).__startNs;
    if (startNs !== undefined) {
      const elapsedSec = Number(process.hrtime.bigint() - startNs) / 1e9;
      metrics.httpRequestDuration.labels(request.method, route).observe(elapsedSec);
    }
    metrics.httpRequestsTotal.labels(request.method, route, String(reply.statusCode)).inc();

    const span = (request as unknown as { __otelSpan?: ReturnType<typeof tracer.startSpan> }).__otelSpan;
    if (span) {
      if (reply.statusCode >= 500) {
        span.setStatus({ code: SpanStatusCode.ERROR });
      } else {
        span.setStatus({ code: SpanStatusCode.OK });
      }
      span.end();
    }
    done();
  });

  publicApp.get("/livez", async (_request, reply) => {
    return reply.code(200).send({
      status: "ok",
      service: cfg.serviceName,
      env: cfg.appEnv,
      timestamp: new Date().toISOString()
    });
  });

  publicApp.get("/readyz", async (_request, reply) => {
    const [invOk, riskOk] = await Promise.all([
      downstream.checkHealth(cfg.inventoryServiceUrl, cfg.inventoryTimeoutMs),
      downstream.checkHealth(cfg.riskServiceUrl, cfg.riskTimeoutMs)
    ]);
    const ready = invOk && riskOk;
    return reply.code(ready ? 200 : 503).send({
      status: ready ? "ready" : "degraded",
      service: cfg.serviceName,
      env: cfg.appEnv,
      checks: {
        "java-inventory-svc": invOk ? "ok" : "unreachable",
        "python-ml-risk-svc": riskOk ? "ok" : "unreachable"
      }
    });
  });

  publicApp.get("/metrics", async (_request, reply) => {
    reply.header("content-type", metrics.registry.contentType);
    return reply.code(200).send(await metrics.registry.metrics());
  });

  publicApp.get("/openapi.yaml", async (_request, reply) => {
    reply.header("content-type", "application/yaml");
    return reply.code(200).send(openApiRaw);
  });

  publicApp.get("/orders", async (_request, reply) => {
    if (chaos && (await chaos.applyFaults(reply))) {
      return;
    }
    const items = Array.from(orders.values());
    return reply.code(200).send({
      orders: items,
      count: items.length,
      links: {
        self: "orders"
      }
    });
  });

  publicApp.get<{ Params: { id: string } }>("/orders/:id", async (request, reply) => {
    if (chaos && (await chaos.applyFaults(reply))) {
      return;
    }
    const found = orders.get(request.params.id);
    if (!found) {
      return reply.code(404).send({
        error: `order ${request.params.id} not found`,
        code: "ORDER_NOT_FOUND",
        trace_id: currentTraceId()
      });
    }
    return reply.code(200).send(found);
  });

  publicApp.post("/orders", async (request, reply) => {
    if (chaos && (await chaos.applyFaults(reply))) {
      return;
    }

    const body = (request.body ?? {}) as {
      customer_id?: string;
      sku?: string;
      quantity?: number;
      amount_cents?: number;
      currency?: string;
    };

    if (
      typeof body.customer_id !== "string" ||
      body.customer_id.trim() === "" ||
      typeof body.sku !== "string" ||
      body.sku.trim() === "" ||
      typeof body.quantity !== "number" ||
      !Number.isInteger(body.quantity) ||
      body.quantity < 1 ||
      typeof body.amount_cents !== "number" ||
      !Number.isInteger(body.amount_cents) ||
      body.amount_cents < 1
    ) {
      return reply.code(400).send({
        error: "customer_id, sku, integer quantity>=1, and integer amount_cents>=1 are required",
        code: "INVALID_ORDER",
        trace_id: currentTraceId()
      });
    }

    const currency = typeof body.currency === "string" && body.currency.trim() !== "" ? body.currency : "USD";
    const orderId = `ord-${randomUUID().slice(0, 8)}`;

    try {
      // Fan out to java-inventory-svc & python-ml-risk-svc with W3C traceparent + baggage.
      const [reservation, risk] = await Promise.all([
        downstream.reserveInventory({
          order_id: orderId,
          sku: body.sku,
          quantity: body.quantity
        }),
        downstream.scoreRisk({
          order_id: orderId,
          customer_id: body.customer_id,
          sku: body.sku,
          quantity: body.quantity,
          amount_cents: body.amount_cents,
          currency
        })
      ]);

      if (!reservation.reserved) {
        return reply.code(409).send({
          error: "inventory reservation rejected by java-inventory-svc",
          code: "INVENTORY_UNAVAILABLE",
          trace_id: currentTraceId()
        });
      }

      if (risk.decision.toLowerCase() === "reject" || risk.decision.toLowerCase() === "deny") {
        return reply.code(409).send({
          error: "order rejected by python-ml-risk-svc risk model",
          code: "RISK_REJECTED",
          trace_id: currentTraceId()
        });
      }

      const record: OrderRecord = {
        order_id: orderId,
        customer_id: body.customer_id,
        sku: body.sku,
        quantity: body.quantity,
        amount_cents: body.amount_cents,
        currency,
        status: "confirmed",
        reservation_id: reservation.reservation_id,
        risk_score: risk.risk_score,
        risk_decision: risk.decision,
        created_at: new Date().toISOString(),
        links: {
          self: `orders/${orderId}`,
          collection: "orders"
        }
      };

      orders.set(orderId, record);
      return reply.code(201).send(record);
    } catch (err) {
      if (err instanceof DownstreamError && err.statusCode === 409) {
        return reply.code(409).send({
          error: err.message,
          code: "DOWNSTREAM_CONFLICT",
          trace_id: currentTraceId()
        });
      }
      return reply.code(502).send({
        error: err instanceof Error ? err.message : "downstream call failed",
        code: "DOWNSTREAM_ERROR",
        trace_id: currentTraceId()
      });
    }
  });

  // 3-Layer prod Chaos Exclusion (Layer 2):
  // /chaos/* endpoints MUST ONLY be mounted when APP_ENV !== "prod" (404 in prod).
  if (!prod && chaos) {
    chaos.registerRoutes(publicApp);
  }

  const adminApp = buildAdminApp();

  return {
    publicApp,
    adminApp,
    metrics,
    validator,
    chaos,
    close: async () => {
      chaos?.reset();
      if (validator) {
        await validator.flush();
      }
      await Promise.all([publicApp.close(), adminApp.close()]);
    }
  };
}

function currentTraceId(): string {
  const span = trace.getSpan(context.active());
  return span?.spanContext().traceId ?? "";
}

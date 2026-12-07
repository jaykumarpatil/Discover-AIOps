import http from "node:http";
import type { AddressInfo } from "node:net";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { buildApps } from "../src/app.js";
import { loadConfig } from "../src/config.js";
import { initTelemetry } from "../src/telemetry.js";

function startMockServer(
  handler: (req: http.IncomingMessage, body: string, res: http.ServerResponse) => void
): Promise<{ url: string; close: () => Promise<void> }> {
  return new Promise((resolve) => {
    const srv = http.createServer((req, res) => {
      let body = "";
      req.on("data", (chunk) => {
        body += chunk;
      });
      req.on("end", () => {
        handler(req, body, res);
      });
    });
    srv.listen(0, "127.0.0.1", () => {
      const addr = srv.address() as AddressInfo;
      resolve({
        url: `http://127.0.0.1:${addr.port}`,
        close: () => new Promise<void>((resClose) => srv.close(() => resClose()))
      });
    });
  });
}

describe("node-orders-svc", () => {
  let shutdownTelemetry: () => Promise<void>;

  beforeAll(() => {
    shutdownTelemetry = initTelemetry("node-orders-svc", "dev", "");
  });

  afterAll(async () => {
    await shutdownTelemetry();
  });

  it("returns 404 for all /chaos/* endpoints when APP_ENV=prod (Layer 2 prod Chaos Exclusion)", async () => {
    const cfg = loadConfig({ appEnv: "prod" });
    const apps = buildApps(cfg, { collectDefaultMetrics: false });

    try {
      expect(apps.chaos).toBeNull();
      expect(apps.validator).toBeNull();

      const chaosRoutes = [
        "/chaos/error",
        "/chaos/500",
        "/chaos/latency",
        "/chaos/leak",
        "/chaos/oom",
        "/chaos/crash",
        "/chaos/reset"
      ];

      for (const path of chaosRoutes) {
        const res = await apps.publicApp.inject({
          method: "POST",
          url: path,
          payload: {}
        });
        expect(res.statusCode, `APP_ENV=prod ${path} must return 404`).toBe(404);
      }
    } finally {
      await apps.close();
    }
  });

  it.each(["dev", "stage"])("mounts and executes /chaos/* endpoints in APP_ENV=%s safely", async (env) => {
    let crashExitCode: number | null = null;
    const cfg = loadConfig({ appEnv: env });
    const apps = buildApps(cfg, {
      collectDefaultMetrics: false,
      exitFn: (code) => {
        crashExitCode = code;
      }
    });

    try {
      const errRes = await apps.publicApp.inject({
        method: "POST",
        url: "/chaos/error",
        payload: {}
      });
      expect(errRes.statusCode).toBe(500);

      const latRes = await apps.publicApp.inject({
        method: "POST",
        url: "/chaos/latency",
        payload: { ms: 15 }
      });
      expect(latRes.statusCode).toBe(200);

      const leakRes = await apps.publicApp.inject({
        method: "POST",
        url: "/chaos/leak",
        payload: { mb: 1 }
      });
      expect(leakRes.statusCode).toBe(200);
      expect(apps.chaos?.stats().activeMb).toBe(1);

      const resetRes = await apps.publicApp.inject({
        method: "POST",
        url: "/chaos/reset"
      });
      expect(resetRes.statusCode).toBe(200);
      expect(apps.chaos?.stats().activeMb).toBe(0);

      const crashRes = await apps.publicApp.inject({
        method: "POST",
        url: "/chaos/crash"
      });
      expect(crashRes.statusCode).toBe(202);

      await new Promise((r) => setTimeout(r, 50));
      expect(crashExitCode).toBe(1);
    } finally {
      await apps.close();
    }
  });

  it("creates orders calling java-inventory-svc & python-ml-risk-svc with W3C traceparent + baggage and relative links", async () => {
    let invTraceparent = "";
    let invBaggage = "";
    let riskTraceparent = "";
    let riskBaggage = "";

    const invSrv = await startMockServer((req, _body, res) => {
      invTraceparent = String(req.headers.traceparent ?? "");
      invBaggage = String(req.headers.baggage ?? "");
      res.setHeader("content-type", "application/json");
      if (req.url === "/livez") {
        res.statusCode = 200;
        res.end(JSON.stringify({ status: "ok" }));
        return;
      }
      if (req.method === "POST" && req.url === "/inventory/reserve") {
        res.statusCode = 200;
        res.end(JSON.stringify({ reserved: true, reservation_id: "res-999", remaining_stock: 18 }));
        return;
      }
      res.statusCode = 404;
      res.end("{}");
    });

    const riskSrv = await startMockServer((req, _body, res) => {
      riskTraceparent = String(req.headers.traceparent ?? "");
      riskBaggage = String(req.headers.baggage ?? "");
      res.setHeader("content-type", "application/json");
      if (req.url === "/livez") {
        res.statusCode = 200;
        res.end(JSON.stringify({ status: "ok" }));
        return;
      }
      if (req.method === "POST" && req.url === "/risk/score") {
        res.statusCode = 200;
        res.end(JSON.stringify({ risk_score: 0.14, decision: "allow" }));
        return;
      }
      res.statusCode = 404;
      res.end("{}");
    });

    const cfg = loadConfig({
      appEnv: "dev",
      inventoryServiceUrl: invSrv.url,
      riskServiceUrl: riskSrv.url,
      inventoryBackoffMs: 10,
      riskBackoffMs: 10
    });
    const apps = buildApps(cfg, { collectDefaultMetrics: false });

    try {
      const incomingTraceId = "4bf92f3577b34da6a3ce929d0e0e4736";
      const createRes = await apps.publicApp.inject({
        method: "POST",
        url: "/orders",
        headers: {
          "content-type": "application/json",
          traceparent: `00-${incomingTraceId}-00f067aa0ba902b7-01`,
          baggage: "tenant=acme,env=dev"
        },
        payload: {
          customer_id: "cust-42",
          sku: "SKU-100",
          quantity: 2,
          amount_cents: 4900,
          currency: "USD"
        }
      });

      expect(createRes.statusCode).toBe(201);
      const order = createRes.json() as { order_id: string; links: Record<string, string>; risk_decision: string };
      expect(order.order_id).toMatch(/^ord-/);
      expect(order.risk_decision).toBe("allow");

      // Verify all hypermedia links are strictly relative (compatible with ReplacePrefixMatch: /).
      for (const href of Object.values(order.links)) {
        expect(href.startsWith("/")).toBe(false);
        expect(href.includes("://")).toBe(false);
      }

      expect(invTraceparent).toContain(incomingTraceId);
      expect(riskTraceparent).toContain(incomingTraceId);
      expect(invBaggage).toContain("tenant=acme");
      expect(riskBaggage).toContain("tenant=acme");

      const listRes = await apps.publicApp.inject({ method: "GET", url: "/orders" });
      expect(listRes.statusCode).toBe(200);
      expect((listRes.json() as { count: number }).count).toBe(1);

      const getRes = await apps.publicApp.inject({ method: "GET", url: `/orders/${order.order_id}` });
      expect(getRes.statusCode).toBe(200);

      const readyRes = await apps.publicApp.inject({ method: "GET", url: "/readyz" });
      expect(readyRes.statusCode).toBe(200);

      const liveRes = await apps.publicApp.inject({ method: "GET", url: "/livez" });
      expect(liveRes.statusCode).toBe(200);

      const metricsRes = await apps.publicApp.inject({ method: "GET", url: "/metrics" });
      expect(metricsRes.statusCode).toBe(200);
      expect(metricsRes.body).toContain("http_server_requests_total");

      await apps.validator?.flush();
      const violationMetric = await apps.metrics.contractViolations.get();
      expect(violationMetric.values.length).toBe(0);
    } finally {
      await apps.close();
      await invSrv.close();
      await riskSrv.close();
    }
  });

  it("increments aiops_contract_violations_total when ajv runtime validator detects response schema drift", async () => {
    const cfg = loadConfig({ appEnv: "stage" });
    const apps = buildApps(cfg, { collectDefaultMetrics: false });

    try {
      expect(apps.validator).not.toBeNull();
      const valid = apps.validator!.validateSync("GET", "/livez", 200, { status: "invalid_enum" });
      expect(valid).toBe(false);

      const metric = await apps.metrics.contractViolations.get();
      expect(metric.values).toEqual(
        expect.arrayContaining([
          expect.objectContaining({
            value: 1,
            labels: expect.objectContaining({
              env: "stage",
              service: "node-orders-svc",
              method: "GET",
              route: "/livez",
              status: "200",
              reason: "schema_mismatch"
            })
          })
        ])
      );
    } finally {
      await apps.close();
    }
  });

  it("exposes bounded sampling V8 heap profiler on internal admin port /debug/heap", async () => {
    const cfg = loadConfig({ appEnv: "dev" });
    const apps = buildApps(cfg, { collectDefaultMetrics: false });

    try {
      const res = await apps.adminApp.inject({
        method: "GET",
        url: "/debug/heap?ms=50"
      });
      expect(res.statusCode).toBe(200);
      const body = res.json() as {
        language: string;
        source: string;
        heap_used_bytes: number;
        top_hotspots: unknown[];
      };
      expect(body.language).toBe("node");
      expect(body.source).toBe("v8_heap");
      expect(body.heap_used_bytes).toBeGreaterThan(0);
      expect(Array.isArray(body.top_hotspots)).toBe(true);
    } finally {
      await apps.close();
    }
  });
});

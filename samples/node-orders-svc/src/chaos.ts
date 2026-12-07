import type { FastifyInstance, FastifyReply } from "fastify";
import type { Counter } from "prom-client";

const MAX_LATENCY_MS = 5000;
const MAX_LEAK_MB = 64;

export class ChaosController {
  private readonly env: string;
  private readonly counter: Counter<string>;
  private readonly exitFn: (code: number) => void;

  private injectError = false;
  private injectedLatencyMs = 0;
  private leakedBuffers: Buffer[] = [];

  constructor(env: string, counter: Counter<string>, exitFn: (code: number) => void) {
    this.env = env;
    this.counter = counter;
    this.exitFn = exitFn;
  }

  /**
   * Registers /chaos/* endpoints on Fastify.
   * Per 3-Layer prod Chaos Exclusion (Layer 2), MUST ONLY be called when APP_ENV !== "prod".
   */
  public registerRoutes(app: FastifyInstance): void {
    const errorHandler = async (request: { body?: unknown }, reply: FastifyReply) => {
      const body = (request.body ?? {}) as { persistent?: boolean };
      this.counter.labels(this.env, "error").inc();
      if (body.persistent) {
        this.injectError = true;
      }
      return reply.code(500).send({
        status: "injected",
        fault: "http_500",
        persistent: Boolean(body.persistent),
        env: this.env
      });
    };

    app.post("/chaos/error", errorHandler);
    app.post("/chaos/500", errorHandler);

    app.post("/chaos/latency", async (request, reply) => {
      const body = (request.body ?? {}) as { ms?: number; persistent?: boolean };
      const rawMs = typeof body.ms === "number" && body.ms > 0 ? body.ms : 100;
      const delayMs = Math.min(rawMs, MAX_LATENCY_MS);
      this.counter.labels(this.env, "latency").inc();

      if (body.persistent) {
        this.injectedLatencyMs = delayMs;
      } else {
        await new Promise((r) => setTimeout(r, delayMs));
      }

      return reply.code(200).send({
        status: "injected",
        fault: "latency",
        delay_ms: delayMs,
        persistent: Boolean(body.persistent),
        env: this.env
      });
    });

    const leakHandler = async (request: { body?: unknown }, reply: FastifyReply) => {
      const body = (request.body ?? {}) as { mb?: number };
      const requestedMb = typeof body.mb === "number" && body.mb > 0 ? Math.floor(body.mb) : 2;
      this.counter.labels(this.env, "leak").inc();

      let addedMb = 0;
      for (let i = 0; i < requestedMb && this.leakedBuffers.length < MAX_LEAK_MB; i++) {
        const buf = Buffer.alloc(1024 * 1024, 1);
        this.leakedBuffers.push(buf);
        addedMb++;
      }

      return reply.code(200).send({
        status: "injected",
        fault: "leak",
        added_mb: addedMb,
        active_mb: this.leakedBuffers.length,
        env: this.env
      });
    };

    app.post("/chaos/leak", leakHandler);
    app.post("/chaos/oom", leakHandler);

    app.post("/chaos/crash", async (_request, reply) => {
      this.counter.labels(this.env, "crash").inc();
      setTimeout(() => {
        this.exitFn(1);
      }, 10);
      return reply.code(202).send({
        status: "crashing",
        fault: "crash",
        env: this.env
      });
    });

    app.post("/chaos/reset", async (_request, reply) => {
      const releasedMb = this.reset();
      return reply.code(200).send({
        status: "reset",
        released_mb: releasedMb,
        env: this.env
      });
    });
  }

  public async applyFaults(reply: FastifyReply): Promise<boolean> {
    if (this.injectedLatencyMs > 0) {
      await new Promise((r) => setTimeout(r, this.injectedLatencyMs));
    }
    if (this.injectError) {
      reply.code(500).send({
        error: "injected chaos HTTP 500 failure",
        code: "CHAOS_INJECTED_500"
      });
      return true;
    }
    return false;
  }

  public reset(): number {
    const released = this.leakedBuffers.length;
    this.leakedBuffers = [];
    this.injectError = false;
    this.injectedLatencyMs = 0;
    return released;
  }

  public stats(): { activeMb: number; injectError: boolean; injectedLatencyMs: number } {
    return {
      activeMb: this.leakedBuffers.length,
      injectError: this.injectError,
      injectedLatencyMs: this.injectedLatencyMs
    };
  }
}

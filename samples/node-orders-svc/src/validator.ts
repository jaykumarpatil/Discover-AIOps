import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { Ajv, type ValidateFunction } from "ajv";
import addFormats from "ajv-formats";
import yaml from "js-yaml";
import type { Counter } from "prom-client";

interface OpenAPIDocument {
  openapi: string;
  paths?: Record<string, Record<string, {
    responses?: Record<string, {
      content?: Record<string, { schema?: Record<string, unknown> }>;
    }>;
  }>>;
  components?: {
    schemas?: Record<string, Record<string, unknown>>;
  };
}

const MAX_PENDING_VALIDATIONS = 256;

export function resolveSpecPath(): string {
  const here = dirname(fileURLToPath(import.meta.url));
  return resolve(here, "..", "openapi.yaml");
}

export function loadOpenAPIRaw(specPath = resolveSpecPath()): string {
  return readFileSync(specPath, "utf8");
}

export class AsyncResponseValidator {
  private readonly env: string;
  private readonly service: string;
  private readonly violations: Counter<string>;
  private readonly validators = new Map<string, ValidateFunction>();
  private readonly validRoutes = new Set<string>();
  private pending = 0;

  constructor(specYAML: string, env: string, service: string, violations: Counter<string>) {
    this.env = env;
    this.service = service;
    this.violations = violations;

    const doc = yaml.load(specYAML) as OpenAPIDocument;
    const ajv = new Ajv({
      allErrors: false,
      strict: false,
      coerceTypes: false
    });
    const applyFormats = (addFormats as unknown as { default?: (instance: Ajv) => void }).default ??
      (addFormats as unknown as (instance: Ajv) => void);
    applyFormats(ajv);

    // Register shared components.schemas so internal $ref links resolve cleanly.
    const schemas = doc.components?.schemas ?? {};
    for (const [name, schema] of Object.entries(schemas)) {
      ajv.addSchema(schema, `#/components/schemas/${name}`);
    }

    const paths = doc.paths ?? {};
    for (const [pathKey, methods] of Object.entries(paths)) {
      for (const [method, op] of Object.entries(methods)) {
        const upperMethod = method.toUpperCase();
        const routeKey = `${upperMethod} ${pathKey}`;
        this.validRoutes.add(routeKey);
        const responses = op.responses ?? {};
        for (const [statusCode, respSpec] of Object.entries(responses)) {
          const schema = respSpec.content?.["application/json"]?.schema;
          if (!schema) continue;
          const compileKey = `${routeKey} ${statusCode}`;
          this.validators.set(compileKey, ajv.compile(schema));
        }
      }
    }
  }

  /**
   * Schedules non-blocking response schema validation on the next event loop turn.
   * Bounded drop-on-full prevents memory growth or hot-path latency regressions.
   */
  public validateAsync(method: string, route: string, statusCode: number, rawPayload: unknown): void {
    const normalizedRoute = normalizeRoute(route);
    const routeKey = `${method.toUpperCase()} ${normalizedRoute}`;
    if (!this.validRoutes.has(routeKey)) {
      return;
    }
    if (this.pending >= MAX_PENDING_VALIDATIONS) {
      return;
    }

    this.pending++;
    setImmediate(() => {
      try {
        this.validateSync(method.toUpperCase(), normalizedRoute, statusCode, rawPayload);
      } finally {
        this.pending--;
      }
    });
  }

  public validateSync(method: string, route: string, statusCode: number, rawPayload: unknown): boolean {
    const normalizedRoute = normalizeRoute(route);
    const routeKey = `${method.toUpperCase()} ${normalizedRoute}`;
    if (!this.validRoutes.has(routeKey)) {
      return true;
    }

    const fn = this.validators.get(`${routeKey} ${statusCode}`);
    if (!fn) {
      this.violations
        .labels(this.env, this.service, method, normalizedRoute, String(statusCode), "undeclared_status")
        .inc();
      return false;
    }

    let parsed: unknown = rawPayload;
    if (typeof rawPayload === "string") {
      try {
        parsed = JSON.parse(rawPayload);
      } catch {
        this.violations
          .labels(this.env, this.service, method, normalizedRoute, String(statusCode), "invalid_json")
          .inc();
        return false;
      }
    }

    const ok = fn(parsed);
    if (!ok) {
      this.violations
        .labels(this.env, this.service, method, normalizedRoute, String(statusCode), "schema_mismatch")
        .inc();
      return false;
    }
    return true;
  }

  public async flush(): Promise<void> {
    while (this.pending > 0) {
      await new Promise((resolveFn) => setImmediate(resolveFn));
    }
  }
}

function normalizeRoute(route: string): string {
  // Convert Fastify param syntax (:id) to OpenAPI path template ({id}).
  return route.replace(/:([a-zA-Z0-9_]+)/g, "{$1}");
}

import { propagation, trace } from "@opentelemetry/api";
import {
  CompositePropagator,
  W3CBaggagePropagator,
  W3CTraceContextPropagator
} from "@opentelemetry/core";
import { OTLPTraceExporter } from "@opentelemetry/exporter-trace-otlp-http";
import { Resource } from "@opentelemetry/resources";
import { BatchSpanProcessor, type SpanProcessor } from "@opentelemetry/sdk-trace-base";
import { NodeTracerProvider } from "@opentelemetry/sdk-trace-node";
import { ATTR_SERVICE_NAME } from "@opentelemetry/semantic-conventions";
import {
  Counter,
  Histogram,
  Registry,
  collectDefaultMetrics
} from "prom-client";

export interface MetricsBundle {
  registry: Registry;
  contractViolations: Counter<string>;
  httpRequestsTotal: Counter<string>;
  httpRequestDuration: Histogram<string>;
  chaosInjectedTotal: Counter<string>;
}

export function createMetrics(collectDefaults = true): MetricsBundle {
  const registry = new Registry();
  if (collectDefaults) {
    collectDefaultMetrics({ register: registry });
  }

  const contractViolations = new Counter({
    name: "aiops_contract_violations_total",
    help: "Total number of runtime OpenAPI response contract violations detected in dev/stage.",
    labelNames: ["env", "service", "method", "route", "status", "reason"],
    registers: [registry]
  });

  const httpRequestsTotal = new Counter({
    name: "http_server_requests_total",
    help: "Total HTTP requests handled by node-orders-svc.",
    labelNames: ["method", "route", "status"],
    registers: [registry]
  });

  const httpRequestDuration = new Histogram({
    name: "http_server_request_duration_seconds",
    help: "HTTP request duration in seconds.",
    labelNames: ["method", "route"],
    registers: [registry]
  });

  const chaosInjectedTotal = new Counter({
    name: "aiops_chaos_injected_total",
    help: "Total number of non-prod chaos fault injections triggered.",
    labelNames: ["env", "fault"],
    registers: [registry]
  });

  return {
    registry,
    contractViolations,
    httpRequestsTotal,
    httpRequestDuration,
    chaosInjectedTotal
  };
}

let activeProvider: NodeTracerProvider | null = null;

export function initTelemetry(serviceName: string, appEnv: string, otlpEndpoint: string): () => Promise<void> {
  const spanProcessors: SpanProcessor[] = [];
  if (otlpEndpoint) {
    const url = otlpEndpoint.startsWith("http")
      ? `${otlpEndpoint.replace(/\/+$/, "")}/v1/traces`
      : `http://${otlpEndpoint}/v1/traces`;
    spanProcessors.push(new BatchSpanProcessor(new OTLPTraceExporter({ url })));
  }

  const provider = new NodeTracerProvider({
    resource: new Resource({
      [ATTR_SERVICE_NAME]: serviceName,
      "deployment.environment.name": appEnv
    }),
    spanProcessors
  });

  const propagator = new CompositePropagator({
    propagators: [new W3CTraceContextPropagator(), new W3CBaggagePropagator()]
  });

  provider.register({ propagator });
  propagation.setGlobalPropagator(propagator);
  trace.setGlobalTracerProvider(provider);
  activeProvider = provider;

  return async () => {
    if (activeProvider === provider) {
      activeProvider = null;
      await provider.shutdown();
    }
  };
}

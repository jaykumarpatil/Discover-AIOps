# `pkg/telemetry`

Shared observability, Secret+PII DLP redaction, OpenTelemetry tracing, SLO burn-rate evaluation, synthetic probing, Jaeger dependency lookup, polyglot runtime profiling, and Phase 6 `NetworkObserver` library for the **Next-Gen Distributed AIOps Platform**.

- **Module Path**: `github.com/discover-aiops/aiops/pkg/telemetry`
- **Go Version**: `go 1.26`
- **Architecture Role**: Pure-Go shared library imported by `pkg/events`, `pkg/k8s-deployer`, `services/adk-orchestrator`, `services/a2a-sync-agent`, `services/incident-engine`, and `services/ui-dashboard`.

## Components & Exported Interfaces

| File | Primary Types & Functions | Purpose & Guardrails |
| :--- | :--- | :--- |
| `dlp.go` | `Scrubber`, `NewScrubber`, `Scrub`, `ScrubWithBoundary`, `ScrubJSON`, `ScrubJSONWithBoundary`, `LuhnValid`, `IsSecretKey` | Linear-time Go RE2 Secret + PII redaction using canonical tokens (`[REDACTED:SECRET]`, `[REDACTED:PII:EMAIL]`, `[REDACTED:PII:PAN]` with Luhn validation, `[REDACTED:PII:SSN]`) and Prometheus counter `aiops_dlp_redactions_total{boundary,category}`. |
| `otel.go` | `RedactingSpanExporter`, `NewRedactingSpanExporter`, `NewRedactingSpanProcessor`, `InitTracer`, `TracerConfig`, `LinkFromSpanContext`, `StartLinkedSpan`, `StartLinkedSpanMulti`, `InjectTraceContext`, `ExtractTraceContext` | Wraps any `sdktrace.SpanExporter` using an immutable `redactedSpan` decorator (never mutating `ReadOnlySpan` inside `SpanProcessor.OnEnd` — B-05), sets W3C `TraceContext` + `Baggage` composite propagator, and provides cross-trace `trace.WithLinks` helpers (`T1 -> T2 -> T3`). |
| `slo.go` | `PromClient`, `NewPromClient` (`Query`, `QueryRange`, `QueryScalar`), `SLOEvaluator`, `SLOConfig`, `SLOEvaluation`, `EvaluateMultiWindowBurnRate`, `ComputeErrorBudget`, `ComputeBurnRate` | VictoriaMetrics/Prometheus PromQL HTTP client and Google SRE multi-window (`5m`, `1h`, `6h`) burn-rate classifier (`ok`, `slow_burn`, `fast_burn`). |
| `prober.go` | `SyntheticProber`, `NewSyntheticProber`, `ProbeTarget`, `ProbeResult`, `IsTargetPaused` | 30s synthetic DNS/TCP/TLS/HTTP TTFB prober with lifecycle pause support (`blank`, `configured`, `detached`, or explicitly `Paused`) exporting `aiops_synthetic_up`, `aiops_synthetic_latency_seconds`, and `aiops_tls_cert_expiry_days`. |
| `jaeger.go` | `JaegerClient`, `NewJaegerClient`, `DependencyEdge`, `GetDependencies`, `BuildAdjacencyMap` | Jaeger v2 `/api/dependencies` HTTP client returning typed `(Parent, Child, CallCount)` edges. |
| `profiler.go` | `Profiler`, `PolyglotProfiler`, `NewPolyglotProfiler`, `ProfileSnapshot`, `HotspotEntry`, `PodProfileTarget`, `RuntimeLanguage` (`go`, `node`, `java`, `python`) | Unified polyglot runtime profiler (`pprof`, `v8_heap`, `actuator_threaddump`, `tracemalloc`) with per-pod mutex serialization and DLP-scrubbed 4KB-capped `RawSummary`. |
| `network_observer.go` | `NetworkObserver`, `SpanMetricsNetworkObserver`, `NewSpanMetricsNetworkObserver`, `ServiceTrafficEdge`, `DNSHealthSummary`, `PacketDropEvent` | Phase 6 Tier B locked `NetworkObserver` interface + Phase 1–5 VictoriaMetrics/OTel `spanmetrics` & CoreDNS `:9153` adapter (returns empty `QueryPolicyDrops` slice until Phase 6 Cilium Hubble / Tetragon swap). |

## Quickstart & Verification

```bash
# Show targets
make -C pkg/telemetry help

# Compile, race-test with coverage, and lint (compatible with GOWORK=off or root go.work)
GOWORK=off make -C pkg/telemetry build test lint
```

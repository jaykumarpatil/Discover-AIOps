# Runbook: Node.js V8 Heap Exhaustion, Event-Loop Lag & `CrashLoopBackOff`

- **Runbook ID**: `RB-NODE-002`
- **Runtime**: Node.js `22` / TypeScript / Fastify (`samples/node-orders-svc`)
- **Profiler Source**: `v8_heap` (`http://<pod-ip>:3002/debug/heap` — `v8.getHeapStatistics()` + 3s sampling `HeapProfiler.startSampling`)
- **Primary Symptoms**: `CrashLoopBackOff`, `FATAL ERROR: Reached heap limit Allocation failed - JavaScript heap out of memory`, event-loop lag `> 100ms`, `502`/`504` responses at `go-gateway-svc`

---

## 1. Detection Signals

### VictoriaMetrics PromQL
```promql
# Node.js event-loop lag P99 above 100ms
nodejs_eventloop_lag_p99_seconds{namespace=~"dev|stage|prod"} > 0.1

# V8 heap used exceeding 80% of heap size limit
nodejs_heap_size_used_bytes / nodejs_heap_size_total_bytes > 0.80

# Pod CrashLoopBackOff state from kube-state-metrics
kube_pod_container_status_waiting_reason{reason="CrashLoopBackOff", container=~".*node.*"} == 1
```

### Grafana Loki LogQL
```logql
{env="$env", repo="node-orders-svc", level=~"error|fatal"} |~ "(Reached heap limit|UnhandledPromiseRejection|ECONNRESET|ETIMEDOUT)"
```

---

## 2. Automated & Operator Triage Steps

1. **Fetch Crashed Container Logs (`previous=true`)**:
   - On `/repos/{owner}/node-orders-svc/logs`, trigger **Jump to Crash (`previous=true`)** (`GET /api/v1/repos/{o}/{r}/logs/tail?env={env}&pod={pod}&previous=true`).
   - Remember: `ui-dashboard` holds zero K8s RBAC and proxies `previous=true` through `adk-orchestrator` → `ClusterReader.StreamPodLogs(Previous: true)` + Boundary #1 DLP scrub.
   - Check exit reason:
     - `FATAL ERROR: Reached heap limit` → V8 memory leak or missing `--max-old-space-size`.
     - `UnhandledPromiseRejection` / `TypeError: Cannot read properties of undefined` → unhandled async rejection or contract schema drift from `java-inventory-svc` / `python-ml-risk-svc`.
2. **Capture Bounded Sampling Heap Profile (`source: "v8_heap"`)**:
   - Invoke `POST /api/v1/repos/{owner}/node-orders-svc/envs/{env}/profiler/snapshot`.
   - The internal `:3002/debug/heap` endpoint runs a **3-second sampling profile** via `node:inspector` — **never** a stop-the-world full V8 heap snapshot that would stall Fastify and trigger liveness probe failures.
   - Review `top_hotspots[]` for growing closures, event-emitter listener leaks (`MaxListenersExceededWarning`), or retained request/response buffers.
3. **Check Runtime Contract Drift**:
   - Query `aiops_contract_violations_total{service="node-orders-svc"}` and Grafana dashboard `aiops-contract-health` to verify whether an upstream schema change broke JSON parsing.
4. **Check Active Telepresence Intercepts (`dev`/`stage` only)**:
   - Verify `aiops_intercepts` KV — if a developer laptop is intercepting `node-orders-svc` in `dev`/`stage`, confirm the local process is responsive before treating it as a cluster bug.

---

## 3. Safe Remediation

1. **Immediate Mitigation**:
   - `dev`/`stage`: Autonomous rollback permitted when corroborated by `K8sCrashLoopCount > 0` or `SLOBurnRate5m >= 14.4` (and `touches_migrations == false`).
   - `prod`: Require operator HITL approval via `/prod` or `/pipeline` Confirmation Drawer (`Bearer` + `X-Operator-ID` + live `resourceVersion`).
2. **Configuration & Code Hardening**:
   - Align `NODE_OPTIONS="--max-old-space-size=<MB>"` to `~70-75%` of the K8s container memory limit (leaving headroom for native buffers and V8 off-heap memory).
   - Eliminate synchronous CPU work (`JSON.parse` on huge blobs, regex backtracking, synchronous crypto/fs calls) from the Fastify event loop.
   - Enforce bounded timeouts & `AbortSignal.timeout()` matching `.aiops.yaml` `dependencies[].timeout_ms` so stalled downstream calls to `java-inventory-svc` or `python-ml-risk-svc` do not pin closures indefinitely.
   - Verify `make -C samples/node-orders-svc test lint contract-check` passes cleanly on Node `>= 22`.

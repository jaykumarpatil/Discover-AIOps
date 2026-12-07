# Runbook: Python `tracemalloc` Memory Leaks & HTTP 500 Causal Cascades

- **Runbook ID**: `RB-PY-004`
- **Runtime**: Python `3.12+` / FastAPI / `uvicorn` (`samples/python-ml-risk-svc`)
- **Profiler Source**: `tracemalloc` (`http://<pod-ip>:8001/debug/memory` — `tracemalloc.start(5)` top-20 `file:line` allocations + `gc.get_stats()`)
- **Primary Symptoms**: HTTP `500` spike in `python-ml-risk-svc` cascading into `node-orders-svc` (`502`/`500`) and `go-gateway-svc` (`500`), steady RSS climb, worker timeouts

---

## 1. Detection Signals

### VictoriaMetrics PromQL
```promql
# Python service 5xx error ratio > 5% over 5m (triggers multi-window burn-rate alert)
sum(rate(traces_spanmetrics_calls_total{service_name="python-ml-risk-svc", status_code="STATUS_CODE_ERROR"}[5m]))
  / clamp_min(sum(rate(traces_spanmetrics_calls_total{service_name="python-ml-risk-svc"}[5m])), 1e-6) > 0.05

# Downstream victim error spikes in node-orders-svc & go-gateway-svc correlated via traceparent
sum by (service_name) (rate(traces_spanmetrics_calls_total{status_code="STATUS_CODE_ERROR"}[5m]))
```

### Grafana Loki LogQL
```logql
{env="$env", repo="python-ml-risk-svc", level="error"} | json | trace_id != ""
```
*(Use the Grafana Loki `trace_id` Derived Field to jump directly to the full 4-hop Jaeger trace `Go -> Node -> Python`.)*

---

## 2. Causal Cascade Collapse Verification

When `python-ml-risk-svc` throws HTTP `500`s or stalls:
1. `node-orders-svc` calls `python-ml-risk-svc` (`POST /risk/score`) and propagates failures to `go-gateway-svc`.
2. **Expected `incident-engine` Behavior**:
   - Queries Jaeger `/api/dependencies` and `.aiops.yaml` DAG edges (`go-gateway-svc -> node-orders-svc -> python-ml-risk-svc`).
   - Collapses victim alerts from `node-orders-svc` and `go-gateway-svc` into **1 Root Incident** attributing root cause to **`python-ml-risk-svc`** (with OTel Span Link `T1 Deploy -> T2 Incident -> T3 Rollback`).
   - **Never** roll back healthy upstream victims (`go-gateway-svc` or `node-orders-svc`) when the leaf provider (`python-ml-risk-svc`) is the culprit!

---

## 3. Runtime Memory & Exception Triage (`source: "tracemalloc"`)

1. **Capture `tracemalloc` Snapshot**:
   - Invoke `POST /api/v1/repos/{owner}/python-ml-risk-svc/envs/{env}/profiler/snapshot`.
   - Internal admin port `:8001/debug/memory` runs with `tracemalloc.start(5)` (`< 3%` memory overhead) and returns normalized `top_hotspots[]` (`file:line`, `alloc_bytes`, `pct`) + Python `gc.get_stats()` generation counts.
   - Check for unbounded module-level caches (`dict`/`list` appended per request), leaked numpy/scoring buffers, or reference cycles with `__del__`.
2. **Inspect HTTP 500 Stack Traces**:
   - Open `/repos/{owner}/python-ml-risk-svc/logs` (filtered by `env`, `level=error`).
   - Verify whether failure is caused by:
     - Unhandled exception in `/risk/score` validation/scoring logic.
     - Contract drift (`aiops_contract_violations_total{service="python-ml-risk-svc"} > 0`).
     - Active `dev`/`stage` chaos fault injection (`/chaos/error`, `/chaos/latency`, `/chaos/memory` — guaranteed `404` in `prod`).
3. **Check Blocking Event-Loop Calls**:
   - In FastAPI `async def` routes, CPU-heavy scoring or synchronous I/O blocks `uvicorn`'s `asyncio` loop. Move CPU-bound code to threadpool / standard `def` endpoints or bounded worker pools.

---

## 4. Safe Remediation

- **`dev` / `stage`**: Roll back `python-ml-risk-svc` only (autonomous if corroborated by SLO burn-rate `>= 14.4` and `touches_migrations == false`), or clear active chaos fault in `dev`/`stage`.
- **`prod`**: Approve HITL rollback for `python-ml-risk-svc` via `/prod` Confirmation Drawer (`Bearer` + `X-Operator-ID` + `resourceVersion`).
- **Verification**: Confirm upstream error rates in `node-orders-svc` and `go-gateway-svc` recover automatically within 2 scrape intervals (`30s`) without touching upstream deployments.

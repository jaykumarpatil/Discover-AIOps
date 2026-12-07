# Runbook: Go `pprof` Goroutine Leaks, Heap Exhaustion & Contention

- **Runbook ID**: `RB-GO-001`
- **Runtime**: Go `1.26` (`samples/go-gateway-svc`, `services/*`)
- **Profiler Source**: `pprof` (`http://<pod-ip>:6060/debug/pprof/{profile?seconds=5,heap,goroutine}`)
- **Primary Symptoms**: Monotonic memory growth (`container_memory_working_set_bytes`), rising `go_goroutines`, elevated HTTP p99 latency, OOMKill exit code `137`, SLO 5m burn-rate `>= 14.4`

---

## 1. Detection Signals

### VictoriaMetrics PromQL
```promql
# Goroutine leak detection (sustained growth over 15m)
deriv(go_goroutines{namespace=~"dev|stage|prod", job=~".*go.*"}[15m]) > 0.5

# Heap in-use approaching container memory limit (>80%)
go_memstats_heap_inuse_bytes / on(namespace, pod) group_left()
  kube_pod_container_resource_limits{resource="memory"} > 0.80

# OOMKill container restarts
increase(kube_pod_container_status_restarts_total{container=~".*go.*"}[15m]) > 0
```

### Grafana Loki LogQL
```logql
{env="$env", repo="go-gateway-svc", level=~"error|fatal"} | json | line_format "{{.ts}} {{.level}} trace={{.trace_id}} {{.msg}}"
```

---

## 2. Automated & Operator Triage Steps

1. **Correlate Causal Topology First**:
   - Query Jaeger `/api/dependencies` or check `/incidents` to confirm `go-gateway-svc` is the **root cause** and not a downstream victim of `node-orders-svc` or `java-inventory-svc` slowness (which causes upstream goroutines to pile up waiting on HTTP responses).
   - If downstream `expected_provider_p99_ms` is breached, follow `RB-PY-004` or `RB-JAVA-003` before blaming Go.
2. **Capture On-Demand `pprof` Snapshot (`source: "pprof"`)**:
   - Trigger `POST /api/v1/repos/{owner}/{repo}/envs/{env}/profiler/snapshot` (bounded 5s CPU sample + heap snapshot, mutex-guarded to 1 concurrent capture per pod).
   - Inspect `top_hotspots[]` (`symbol`, `metric`: `alloc_bytes` | `cpu_ms` | `goroutines`, `pct`).
3. **Inspect Previous Crash Logs (if OOMKilled)**:
   - Use **Jump to Crash (`previous=true`)** on `/repos/{owner}/{repo}/logs` (proxied through `adk-orchestrator` with Boundary #1 DLP scrubbing) to check for `fatal error: runtime: out of memory` or `concurrent map writes` panics.
4. **Identify Root Pattern**:
   - **Goroutine Leak**: Blocked channel sends/receives (`chan receive`, `select`), unclosed `http.Response.Body` (`io.Copy(io.Discard, resp.Body); resp.Body.Close()`), or missing `ctx.Done()` in background tickers/workers.
   - **Heap Retention**: Unbounded in-memory caches/slices, retaining sub-slices of large backing arrays, or missing `max_tool_output_bytes` / payload caps.
   - **GC Thrash**: High `go_gc_duration_seconds` caused by frequent per-request allocations (`bytes.Buffer` or `sync.Pool` candidates) or misconfigured `GOMEMLIMIT`.

---

## 3. Safe Remediation

| Environment | Permitted Action | Guardrail |
| :--- | :--- | :--- |
| **`dev` / `stage`** | Autonomous rollback to last healthy revision if `K8sCrashLoopCount > 0` or `SLOBurnRate5m >= 14.4` AND `touches_migrations == false`. | Enforced via `guardrails.AuthorizedAction`, `10m` rollback cooldown, and fencing token check. |
| **`prod`** | Open HITL Rollback or Canary Abort `<dialog>` on `/prod` or `/pipeline`; require `Bearer` + `X-Operator-ID` + live `resourceVersion`. | Autonomous `prod` rollback is structurally impossible (`ErrProdRequiresHITL`). |
| **Permanent Fix** | Open a targeted PR via `adk-orchestrator` adding `context.WithTimeout`, closing `resp.Body`, setting `GOMEMLIMIT` to `85%` of K8s memory limit, and adding a `goleak` / `-race` regression test. | Verify `make test` (`go test -race -cover ./...`) and FinOps right-sizing bounds. |

---

## 4. Verification & Postmortem
- Confirm `go_goroutines` stabilizes flat after traffic bursts and `go_memstats_heap_inuse_bytes` returns to baseline after GC.
- Record human RCA accuracy verdict on `/incidents` (`accurate` or `wrong` with `actual_root_service`) to reinforce Hybrid RAG memory.

# Pre-Seeded AIOps RCA & Operational Runbooks

This directory contains authoritative, pre-seeded Root Cause Analysis (RCA) and remediation runbooks indexed at startup into the platform's Hybrid **BM25 + Vector RRF Episodic Memory** (`store.MemoryStore` in `services/incident-engine` and `services/adk-orchestrator`).

---

## Runbook Index

| Runbook | Target Stack / Domain | Profiler / Signal Sources | Primary Failure Modes Covered |
| :--- | :--- | :--- | :--- |
| **[go-pprof-goroutine-leak.md](./go-pprof-goroutine-leak.md)** | Go `1.26` (`go-gateway-svc`, control-plane services) | `pprof` (`:6060/debug/pprof`), OTel spans, VictoriaMetrics | Goroutine leaks, unbounded heap allocation, context cancellation leaks, mutex contention, OOMKill (`137`) |
| **[node-v8-event-loop-crashloop.md](./node-v8-event-loop-crashloop.md)** | Node.js `22` / Fastify (`node-orders-svc`) | `v8_heap` (`:3002/debug/heap`), `previous=true` crash logs | V8 old-space exhaustion, event-loop lag spikes, unhandled promise rejections, `CrashLoopBackOff` |
| **[java-jvm-oom-gc-deadlock.md](./java-jvm-oom-gc-deadlock.md)** | Java `21` / Spring Boot `3.4+` (`java-inventory-svc`) | `actuator_threaddump` (`:8082/actuator/threaddump`), Micrometer JVM metrics | `OutOfMemoryError` (Heap/Metaspace), G1GC/ZGC stop-the-world pauses, thread deadlocks, FinOps JVM right-sizing |
| **[python-tracemalloc-500-cascade.md](./python-tracemalloc-500-cascade.md)** | Python `3.12+` / FastAPI (`python-ml-risk-svc`) | `tracemalloc` (`:8001/debug/memory`), Jaeger `/api/dependencies` | Unbounded Python object retention, worker exhaustion, HTTP 500 downstream cascade collapse (`Python -> Node -> Go`) |
| **[k8s-gitops-drift-networkpolicy.md](./k8s-gitops-drift-networkpolicy.md)** | Kubernetes, Gateway API, CoreDNS, TLS, Telepresence | `kube-state-metrics`, CoreDNS `:9153`, `aiops_drift` KV, `aiops_intercepts` KV | Out-of-band `kubectl` GitOps drift, Telepresence `dev`/`stage` exemption vs `prod` block, default-deny & contract-synthesized `NetworkPolicy`, 3-hop DNS/TLS |
| **[a2a-contract-breaking-retry-storm.md](./a2a-contract-breaking-retry-storm.md)** | Polyglot A2A Sync Trains & OpenAPI Contracts | `oasdiff`, `aiops_contract_violations_total`, `aiops_sync_trains` KV | Breaking OpenAPI PRs (`SYNC_TRAIN_BLOCKED`), Kahn's topological rollout & reverse rollback, timeout budget violations, retry amplification ($A(P) \le 4$) |

---

## Global Safety & Remediation Rules (All Runbooks)

1. **Never Mutate `prod` Silently**: Any `prod` rollback, promotion, secret change, or scaling remediation MUST pass through an authenticated HITL `<dialog>` (`Bearer` + `X-Operator-ID`, `<= 15m` TTL, live K8s `resourceVersion`, and `guardrails.AuthorizedAction`).
2. **DB Migration Rollback Lock**: Commits modifying `migrations/*.sql` or `db/migrate/*` disable autonomous rollback even in `stage` and require explicit `"confirm_migration_risk": true` (`409 MIGRATION_CONFIRM_REQUIRED`).
3. **4-Boundary DLP Compliance**: Never copy raw secrets or PII into postmortems, PR descriptions, or LLM prompts. All telemetry is scrubbed to `[REDACTED:SECRET]`, `[REDACTED:PII:EMAIL]`, `[REDACTED:PII:PAN]`, and `[REDACTED:PII:SSN]`.
4. **3-Layer `prod` Chaos & Telepresence Wall**: Chaos injection and Telepresence traffic interception are strictly forbidden in `prod` (`403 CHAOS_FORBIDDEN_IN_PROD`, unmounted `/chaos/*`, `telepresence.getambassador.io/inject-traffic-agent: "disabled"`).
5. **Blank & Detached Repo Guard**: Ignore SLO/drift silence for repositories in `state="blank"` or `state="detached"`.

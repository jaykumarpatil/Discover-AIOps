# Next-Gen Distributed AIOps Platform

An autonomous, horizontally scalable, **100% OSI open-source** software delivery and incident-intelligence platform structured as **14 independently versioned, testable, and deployable component folders** — never a monolith, and with **zero package-manager chart dependencies** (pure-Go `k8s.io/client-go` Server-Side Apply and plain Kubernetes YAML only).

---

## Authoritative Documentation

Start in **[docs/README.md](./docs/README.md)** for the full architecture index and 12 hard non-negotiable security/architecture invariants:

- **[docs/01-research-and-blockers.md](./docs/01-research-and-blockers.md)** — Verified Go `1.26` & polyglot dependency matrix, runtime constraints, 5-identity least-privilege RBAC, 4-boundary Secret+PII DLP, 11 JetStream KV buckets, canonical `/api/v1/*` routes, and Grafana dashboard contracts.
- **[docs/02-ui-ux-spec.md](./docs/02-ui-ux-spec.md)** — Dark Mode WCAG 2.1 AA operational console specification, dynamic `AIOPS_BASE_DOMAIN` & CSP matrix, 11 routes, 5-swimlane Drag-and-Drop Pipeline Board, and frontend acceptance tests.
- **[docs/03-execution-plan.md](./docs/03-execution-plan.md)** — Phased build roadmap (Phases 1–5 + Phase 6 Tier B scale-out), per-folder contract matrix, risk resolution log, and pre-flight readiness checklist.
- **[runbooks/README.md](./runbooks/README.md)** — Pre-seeded Kubernetes & polyglot Root Cause Analysis (RCA) runbooks indexed by Hybrid BM25 + Vector RAG memory.

---

## Workspace Layout (14 Autonomous Component Folders)

| Category | Component Folder | Purpose |
| :--- | :--- | :--- |
| **Infra Data Plane** | [`deploy/observability`](./deploy/observability/README.md) | OTel Collector Contrib (`spanmetrics` + DLP + HA `tail_sampling`), Jaeger v2, VictoriaMetrics, `kube-state-metrics`, Grafana Loki, Grafana OSS (Dark Mode + 4 dashboards) |
| **Infra Data Plane** | [`deploy/storage`](./deploy/storage/README.md) | NATS JetStream (`lite` 1-node & `ha` 3-node Raft) and PostgreSQL 17 + `pgvector` StatefulSet |
| **Shared Go Libs** | `pkg/telemetry` | 4-boundary Secret+PII DLP scrubber, `RedactingSpanExporter`, SLO burn-rate math, Synthetic prober, Jaeger client, polyglot `Profiler`, `NetworkObserver` |
| **Shared Go Libs** | `pkg/events` | Modern `nats.go/jetstream` streams (`AIOPS_EVENTS`, `AIOPS_LOGS`, `AIOPS_INCIDENTS`, `AIOPS_ROLLOUTS`), 11 KV buckets, CAS `LeaseManager`, `MemoryMock` |
| **Shared Go Libs** | `pkg/gitea-adapter` | Split `RepoReader` / `RepoPROpener` interfaces over Gitea SDK with custom Root CA TLS trust |
| **Shared Go Libs** | `pkg/k8s-deployer` | Split `ClusterReader` / `ClusterMutator`, ECDSA P-256 TLS CA + CoreDNS rewrite, Gateway API `HTTPRoute`, 5-identity RBAC, contract `NetworkPolicy`, Telepresence wall |
| **Control Plane** | `services/adk-orchestrator` | A2A Coordinator (`adka2a/v2`), Dual-Provider LLM (`Qwen 4` dev / `Gemini` stage+prod fail-closed), Dual Store (`sqlite` / `postgres+pgvector`), Cosign/Trivy/Migration guardrails, HITL API, `/reports`, Read-Only `/mcp` |
| **Control Plane** | `services/a2a-sync-agent` | Zero-RBAC A2A v2 Polyglot Contract & Dependency Sync Agent (`oasdiff`, timeout/retry amplification $A(P) \le 4$, Sync Trains, Kahn's topological rollout) |
| **Control Plane** | `services/incident-engine` | Compile-time & runtime read-only A2A v2 Incident Engine (JetStream pull consumers, Jaeger causal cascade collapse, Hybrid RAG, Polyglot Profiler, FinOps right-sizing) |
| **Control Plane** | `services/ui-dashboard` | Zero-RBAC Dark Mode WCAG 2.1 AA Operational Console (Go BFF `__Host-aiops_session`, KV+SSE hydration, Dead-Man's Switch, Drag-and-Drop Board, embedded VS Code & Grafana) |
| **Sample Repos** | `samples/go-gateway-svc` | Independent Go `1.26` gateway (`:8080`, admin `:6060` `pprof`) calling `node-orders-svc` & `java-inventory-svc` |
| **Sample Repos** | `samples/node-orders-svc` | Independent Node `22` / TypeScript Fastify service (`:3001`, admin `:3002` `v8_heap`) calling `java-inventory-svc` & `python-ml-risk-svc` |
| **Sample Repos** | `samples/java-inventory-svc` | Independent Java `21` / Spring Boot `3.4+` leaf provider (`:8081`, actuator `:8082` `threaddump`) |
| **Sample Repos** | `samples/python-ml-risk-svc` | Independent Python `3.12+` / FastAPI leaf provider (`:8000`, admin `:8001` `tracemalloc`) |

---

## Quickstart Commands

The root [`Makefile`](./Makefile) is a thin delegator over all 14 autonomous component folders:

```bash
# List all workspace targets
make help

# Build, validate, test, and lint all 14 components (parameterized domain & storage class)
make build AIOPS_BASE_DOMAIN=demo.test
make test
make lint
make contract-check

# Validate infrastructure bundles independently (works fully offline)
make -C deploy/observability build test lint
make -C deploy/storage build test lint

# Build multi-arch (linux/arm64,linux/amd64) OCI images
make docker

# Configure Kind node containerd trust for self-signed gitea.<AIOPS_BASE_DOMAIN>
make trust-registry AIOPS_BASE_DOMAIN=demo.test

# Clean rendered manifests and build artifacts
make clean
```

## Key Configuration Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `AIOPS_BASE_DOMAIN` | `demo.test` | Dynamic base domain for `ui`, `gitea`, `code`, `grafana`, and `{dev,stage,prod}` routes |
| `AIOPS_STORAGE_CLASS` | *(empty = cluster default)* | Kubernetes `StorageClass` name for RWO PVCs |
| `AIOPS_PROFILE` | `lite` | Infrastructure sizing profile: `lite` (1-node NATS, SQLite) or `ha` (3-node Raft NATS, PostgreSQL 17 + `pgvector`, OTel `tail_sampling`) |

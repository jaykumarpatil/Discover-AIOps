# Next-Gen Distributed AIOps Platform — Planning Documentation Index

> **Status:** Complete Cross-Verified Architecture, UI/UX & Execution Blueprint (Phases 1–5 Production Build + Phase 6 Tier B Enterprise Scale-Out)  
> **Repository Policy (Current Phase):** Strictly planning documentation under `/docs/` — zero application code or cluster mutations applied until Phase 1 kickoff approval.

---

## 1. Executive Overview

The **Next-Gen Distributed AIOps Platform** is an autonomous, horizontally scalable, **100% OSI open-source** software delivery and incident-intelligence platform designed as **14 independently versioned, testable, and deployable component folders** (never a monolith):

- **4 Reusable Go Libraries (`pkg/*`, `go 1.26` via `go.work`)**: `pkg/telemetry`, `pkg/events`, `pkg/gitea-adapter`, `pkg/k8s-deployer`.
- **4 Stateless, Horizontally Scalable Control-Plane Microservices (`services/*`)**:
  - `services/adk-orchestrator` (`HPA 2..10`) — A2A Coordinator, Dual-Provider LLM & Dual-Store Engine, Prompt Intent Router, Gateway API Canary CD, Pre-CD Cosign/Trivy/Migration Guardrails, HITL API, Deterministic `/reports`, Read-Only SRE `/mcp`.
  - `services/a2a-sync-agent` (`HPA 2..10`, Zero K8s RBAC) — Google A2A v2 Polyglot Contract & Dependency Sync Agent (`oasdiff` breaking-change detection, timeout/retry-storm math, linked multi-repo PR Sync Trains, Kahn's topological rollout & reverse rollback).
  - `services/incident-engine` (`HPA 2..20`, Compile-Time & Runtime Read-Only) — JetStream pull-consumer SLO/Log Watcher, Jaeger Causal Cascade Collapse, Hybrid BM25+Vector RAG Memory, Polyglot Runtime Profiler, FinOps Right-Sizing.
  - `services/ui-dashboard` (`HPA 2..10`, Zero K8s/Gitea RBAC) — Dark Mode WCAG 2.1 AA Operational Console with Visual 5-Swimlane Drag-and-Drop PR/Commit Release Board, A2A Sync Train Banner, Independent 30s Dead-Man's Switch, Embedded Dark Mode `openvscode-server` (`/code`) & Grafana OSS (`/grafana`), and `Cmd+K` Palette.
- **4 Independent Polyglot Sample Microservice Repos (`samples/*`)**: `go-gateway-svc` (Go 1.26) → `node-orders-svc` (Node 22/Fastify) & `java-inventory-svc` (Java 21/Spring Boot 3); `node-orders-svc` → `java-inventory-svc` & `python-ml-risk-svc` (Python 3.12/FastAPI) — pushed separately to Gitea and kept synchronized over **Google A2A Protocol**.
- **2 Infrastructure Data-Plane Bundles (`deploy/*`, Zero Helm)**: `deploy/observability` (OTel Collector + `spanmetrics` + DLP, Jaeger v2, VictoriaMetrics, `kube-state-metrics`, CoreDNS `:9153`, Grafana Loki, Grafana OSS with 4 provisioned Dark Mode dashboards) and `deploy/storage` (PostgreSQL 17 + `pgvector` HA / SQLite WAL Lite + NATS JetStream 1-node `lite` or 3-node Raft `ha`).
- **Environment-Aware Dual-Provider LLM**: Local **LM Studio (`Qwen 4`)** in `dev` (`openaimodel.APIChatCompletions`) and **Google Gemini API** (fail-closed) in `stage` and `prod`.

---

## 2. Documentation Directory Index

| Document | Primary Purpose | Key Contents |
| :--- | :--- | :--- |
| **[01-research-and-blockers.md](./01-research-and-blockers.md)** | Authoritative Technical Spec, Verified Dependencies & Security Contracts | 8 verified host/SDK P0–P1 blockers (`go 1.26`, `adka2a/v2`, LM Studio `APIChatCompletions`, 3-node Kind RAM trap, `RedactingSpanExporter`, private Cosign, Kind containerd trust, OpenAPI subset), exact Go interfaces (`ClusterReader`/`ClusterMutator`, `RepoReader`/`RepoPROpener`, `AuthorizedAction`, `LeaseManager`, `Store`/`MemoryStore`, `Profiler`), 5-identity RBAC, 11 JetStream KV buckets, canonical `/api/v1/*` routes & 12 error codes, Grafana UIDs, and 5 Phase 6 Tier B interfaces. |
| **[02-ui-ux-spec.md](./02-ui-ux-spec.md)** | Complete Dark Mode UI/UX, Wireframes & BFF/API Specification | All 11 routes & sitemap, dynamic `AIOPS_BASE_DOMAIN` & CSP matrix, WCAG 2.1 AA contrast-verified CSS tokens, ASCII wireframes for every screen (5-swimlane Drag-and-Drop Board, A2A Sync Train Banner, strict `/prod` isolation, Write-Only Secrets, `/logs` + Profiler + Monaco, `/code`, `/grafana`, `/incidents` human feedback, `/reports`, `/evals`), KV→200-line tail→SSE hydration, BFF `__Host-aiops_session` auth, native `<dialog>`/Popover/Sanitizer standards, and 6 frontend acceptance tests. |
| **[03-execution-plan.md](./03-execution-plan.md)** | Phased Build Roadmap, Coding Agent Guide & Pre-Flight Readiness | Mermaid dependency DAG (Phases 1–6), per-folder `README.md` + `Makefile` target matrix, wave-by-wave Coding Agent Implementation Guide per module (exact files, interfaces first, traps, `make test` gates & exit criteria), Consolidated Risk & Contradiction Resolution Log (`R-01`..`R-13`), and concrete Pre-Flight Development Readiness Checklist. |

---

## 3. Recommended Reading Order

### For Human Architects, Platform Engineers & Designers
1. **[README.md](./README.md)** *(this file)* — review the system boundary and hard non-negotiable invariants below.
2. **[01-research-and-blockers.md](./01-research-and-blockers.md)** — review the verified host/SDK findings (§1), 3-hop DNS/TLS + RAM guidance (§3), and security/A2A contracts (§4).
3. **[02-ui-ux-spec.md](./02-ui-ux-spec.md)** — walk through the screen wireframes (§5), 9 user flows (§6.3), and accessibility/security boundaries (§1, §7).
4. **[03-execution-plan.md](./03-execution-plan.md)** — complete the Pre-Flight Readiness Checklist (§5) and approve Phase 1 kickoff (§3).

### For Autonomous Coding Agents (By Assigned Role)
| Coding Agent Role | Mandatory Reading Sequence | Primary Reference Sections |
| :--- | :--- | :--- |
| **Phase 1–2 Infra & Go Library Agent** (`pkg/*`, `deploy/*`, `cmd/bootstrap`) | `03` §2 & §3 (Phases 1–2) → `01` §1, §2, §3, §4.1–§4.12 | Exact Go `1.26` deps, `RedactingSpanExporter`, 11 KV buckets, `ClusterReader`/`ClusterMutator`, `RepoReader`/`RepoPROpener`, Kind containerd preflight, Grafana 4 UIDs |
| **Phase 2 Polyglot Sample Agent** (`samples/*`) | `03` §2 & §3 (Phase 2) → `01` §2.3, §3.4, §4.3, §4.10, §4.11 | `.aiops.yaml` timeout/retry math ($A(P)\le 4$), OpenAPI 3.0.3/3.1.0 subset, `APP_ENV!=prod` `/chaos/*`, internal admin profiler ports, Java 21 / Python 3.12 parity |
| **Phase 3–5 Backend Control-Plane Agent** (`adk-orchestrator`, `a2a-sync-agent`, `incident-engine`) | `03` §3 (Phases 3–5) & §4 → `01` §2.2, §4, §5.2 → `02` §6.2 | `adka2a/v2`, `APIChatCompletions`, `AuthorizedAction`, Cosign `IgnoreTlog: true`, `app-secrets-*-pending-*` staging, `isolation_test.go`, `store_parity_test.go`, 12 error codes |
| **Phase 3 Frontend & BFF Agent** (`services/ui-dashboard`) | `02` (full) → `03` §3 (Phase 3) & §4 → `01` §4.12 | Dynamic `AIOPS_BASE_DOMAIN` & CSP, BFF `__Host-aiops_session`, `previous=true` crash-log proxy split, Dead-Man's Switch (10s/30s), strict `/prod` DOM isolation, WCAG 2.1 AA acceptance tests |

---

## 4. Hard Non-Negotiable Architecture & Security Invariants Cheat-Sheet

Any PR, commit, or agent output violating **any** invariant below MUST fail CI or code review immediately:

| # | Invariant | Concrete Verification Rule |
| :---: | :--- | :--- |
| **1** | **Distributed Autonomy (Zero Monolith)** | All 14 folders (`deploy/*`, `pkg/*`, `services/*`, `samples/*`) have their own `README.md`, `Makefile` (`help`/`build`/`test`/`lint`/`docker`/`clean` + `contract-check`), and independent manifest; `go.work` & all 8 Go `go.mod` files pin **`go 1.26`**. |
| **2** | **100% OSI Open Source & Zero Helm** | Zero proprietary SaaS infra, zero `helm` CLI calls anywhere — pure-Go `client-go` Server-Side Apply & plain YAML only. |
| **3** | **5-Identity RBAC + Compile-Time AST Isolation** | `incident-engine` imports ONLY `ClusterReader`/`RepoReader` (read-only SA, zero `secrets`); `a2a-sync-agent`, `ui-dashboard`, and `openvscode-server` hold **zero K8s RBAC** (`automountServiceAccountToken: false`); `act-runner-builder-sa` is locked to `gitea` ns. Enforced via `isolation_test.go`. |
| **4** | **Never Silent `prod` Mutation + Non-Forgeable `AuthorizedAction`** | Dropping a commit onto `prod`, promoting, writing `prod` secrets, or `prod` teardown NEVER executes on bare click/drop — requires native HITL `<dialog>`, `Bearer` + `X-Operator-ID`, `15m` TTL, live `resourceVersion`, and `guardrails.AuthorizedAction`. Autonomous `prod` rollbacks are structurally impossible. |
| **5** | **3-Layer `prod` Chaos Exclusion & Telepresence Non-Prod Wall** | Chaos blocked at (1) API `403 CHAOS_FORBIDDEN_IN_PROD` + absent from `/prod` DOM, (2) `/chaos/*` unmounted when `APP_ENV=prod`, (3) `prod` default-deny + contract-synthesized `NetworkPolicy`. Telepresence Traffic Manager has ZERO `prod` RBAC + `inject-traffic-agent: disabled` on `prod` pods (and Drift Detector ignores `traffic-agent` in `dev`/`stage`). |
| **6** | **4-Boundary Secret+PII DLP & Single-DLP Log Split** | Secrets (`[REDACTED:SECRET]`) + PII (`[REDACTED:PII:EMAIL\|PAN\|SSN]`, Luhn-checked) scrubbed at (1) Pod log ingestion, (2) JetStream publisher, (3) `RedactingSpanExporter`, (4) `DLPBudgetedLLM`. Single scrubbed stream fans out to Loki (7–30d) + JetStream `AIOPS_LOGS` (1–6h); `previous=true` crash logs proxy through `adk-orchestrator` + Boundary #1 DLP. |
| **7** | **Write-Only Secrets & Stateless-HA `prod` Staging** | `GET .../secrets` returns key names + `sha256_prefix` only (never plaintext). Pending `prod` HITL secret writes stage in unmounted K8s Secret `app-secrets-<repo>-pending-<approval_id>` (TTL GC) — secret values NEVER touch Postgres, SQLite, JetStream, pod RAM, logs, or spans. |
| **8** | **Supply-Chain Verification & DB Migration Lock** | `prod` CD requires pinned `@sha256:` digest, in-process Cosign verification (`IgnoreTlog: true` + `cosign-pub-key` + custom CA), and Trivy `CRITICAL == 0`. Commits touching `migrations/*.sql` disable auto-rollback even in `stage` and require `"confirm_migration_risk": true` (`409 MIGRATION_CONFIRM_REQUIRED`). |
| **9** | **A2A Contract Sync & Retry-Storm Prevention** | `a2a-sync-agent` (`adka2a/v2`, `/.well-known/agent-card.json` + alias) blocks independent merge of breaking OpenAPI PRs (`SYNC_TRAIN_BLOCKED`), opens linked compatibility PRs across `Go ↔ Node ↔ Java ↔ Python`, enforces retry amplification $\prod(1+\text{max\_retries}) \le 4$ (`TIMEOUT_BUDGET_VIOLATION`), and synthesizes K8s `NetworkPolicy` from `.aiops.yaml`. |
| **10** | **Independent Dead-Man's Switch & Blank Repo Safety** | Control-plane heartbeats write to `aiops_health` every **`10s`** (TTL `60s`); `ui-dashboard` polls every **`5s`** and triggers crimson `role="alert"` at **`> 30s`** while keeping KV reads live. Repos in `state="blank"` or `state="detached"` pause SLO/Prober/Drift checks (zero false alarms). |
| **11** | **Dynamic Domain (`AIOPS_BASE_DOMAIN`) & Infinite-Repo Routing** | Zero hardcoded `demo.test` literals. Dynamic hosts (`ui`, `gitea`, `code`, `grafana`, `{dev,stage,prod}`) + path routing `https://{env}.<domain>/<repo>/` require zero `/etc/hosts` edits or cert regenerations for Repo `#2..#N`. Grafana uses randomized `grafana-admin-secret` + `SameSite=none; Secure` + dynamic `frame-ancestors`. |
| **12** | **Dual LLM Fail-Closed & Dual Storage Parity** | `dev` → LM Studio `Qwen 4` (`APIChatCompletions`), `stage`/`prod` → Google Gemini (hard fail-closed + `max_tool_calls: 8`, `max_llm_turns: 6`, `daily_gemini_usd_cap`). `postgres` (`pgvector`) & `sqlite` (`modernc.org` WAL+FTS5) pass identical `store_parity_test.go`. |

---

## 5. Quickstart Roadmap

| Stage | Primary Action | Gate / Success Signal |
| :--- | :--- | :--- |
| **0. Pre-Flight** | Complete [03-execution-plan.md §5](./03-execution-plan.md#5-development-readiness-checklist-pre-flight): raise Docker Desktop RAM to `16 GiB` (`lite`) or `28–32 GiB` (`ha`), add `/etc/hosts` line, start LM Studio `Qwen 4`, create `aiops/aiops-llm-secrets`. | `docker info` shows `>= 16 GiB`; `curl localhost:1234/v1/models` succeeds. |
| **1. Phase 1** | Initialize `go.work` (`go 1.26`), implement `pkg/telemetry` & `pkg/events`, apply `deploy/observability` & `deploy/storage`. | `go test -race` passes; Grafana 4 Dark Mode dashboards live with Loki→Jaeger links. |
| **2. Phase 2** | Implement `pkg/gitea-adapter` & `pkg/k8s-deployer`, create 4 independent `samples/*` repos, run `cmd/bootstrap --domain=<d> --profile=lite`. | All 4 polyglot repos build via Kaniko cache, sign w/ Cosign, emit 4-hop trace `Go → Node → Java + Python`; Telepresence works in `dev`/`stage`, blocked in `prod`. |
| **3. Phase 3** | Build `adk-orchestrator`, `a2a-sync-agent`, `incident-engine`, and `ui-dashboard` (Dark Mode Drag-and-Drop Board + 11 routes). | Breaking `java-inventory-svc/openapi.yaml` spawns linked A2A Sync Train PRs; `isolation_test.go`, `store_parity_test.go`, and all 6 UI acceptance checks pass. |
| **4. Phase 4** | Self-host all 4 control-plane services via Kaniko CI under `--profile=ha` (Postgres+`pgvector`, 3-node NATS Raft, HPA `2..N`, PDBs). | Killing 1 `adk-orchestrator` pod mid-Canary & mid-Sync-Train causes zero downtime & zero dropped checkpoints. |
| **5. Phase 5** | Run `dev`/`stage`-only polyglot Chaos suite, FinOps right-sizing PRs, `/evals` (`Qwen 4` vs `Gemini`), human RCA feedback, and `/reports` exports. | All 5 chaos faults diagnosed accurately; `prod` 3-layer chaos block verified; deterministic JSON/MD reports exported. |
| **6. Phase 6 (Tier B)** | Swap in Temporal, Cilium Hubble/Beyla/Pyroscope/Tetragon, Kyverno, Keycloak, OpenBao+ESO, and Multi-Cluster `ClusterRegistry`. | Zero core control-plane refactors — clean adapter swaps behind locked Phase 1–5 Go interfaces. |

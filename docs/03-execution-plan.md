# 03 — Phased Execution Plan, Coding Agent Implementation Guide & Readiness Checklist

> **Document ID:** `03-execution-plan.md`  
> **Audience:** Human Platform Engineers, Tech Leads & Autonomous Coding Agents  
> **Status:** Cross-Verified Authoritative Execution Blueprint (Strictly Planning Documentation — Zero Application Code Written Yet)  
> **Companion Specifications:** [README.md](./README.md) · [01-research-and-blockers.md](./01-research-and-blockers.md) · [02-ui-ux-spec.md](./02-ui-ux-spec.md)

This document translates the verified technical contracts in [01-research-and-blockers.md](./01-research-and-blockers.md) and the Dark Mode UI/UX & BFF contracts in [02-ui-ux-spec.md](./02-ui-ux-spec.md) into a deterministic, step-by-step **Phased Execution Plan (Phases 1–5 + Phase 6 Tier B Enterprise Scale-Out)**, a **per-module Coding Agent Implementation Guide**, a **Consolidated Risk & Contradiction Resolution Log**, and a **Pre-Flight Development Readiness Checklist**.

---

## Table of Contents

1. [Master Execution Dependency DAG (Phases 1–6)](#1-master-execution-dependency-dag-phases-16)
2. [Workspace Autonomy & Per-Folder Contract](#2-workspace-autonomy--per-folder-contract)
3. [Phased Execution Plan & Coding Agent Implementation Guide](#3-phased-execution-plan--coding-agent-implementation-guide)
   - [Phase 1: 8-Module Go Workspace, Core Packages & Observability/Storage Foundation](#phase-1-8-module-go-workspace-core-packages--observabilitystorage-foundation)
   - [Phase 2: Pure-Go Platform Stack & 4 Independent Polyglot Sample Repos](#phase-2-pure-go-platform-stack--4-independent-polyglot-sample-repos)
   - [Phase 3: Distributed A2A Control Plane & Dark Mode Drag-and-Drop UI](#phase-3-distributed-a2a-control-plane--dark-mode-drag-and-drop-ui)
   - [Phase 4: Self-Hosting, Multi-Replica HA (`--profile=ha`) & Checkpointed Canaries](#phase-4-self-hosting-multi-replica-ha---profileha--checkpointed-canaries)
   - [Phase 5: Polyglot Chaos Harness, FinOps Right-Sizing & ADK Eval Scoreboard](#phase-5-polyglot-chaos-harness-finops-right-sizing--adk-eval-scoreboard)
   - [Phase 6 (Tier B): Multi-Cluster, Kernel eBPF & Enterprise IAM Scale-Out](#phase-6-tier-b-multi-cluster-kernel-ebpf--enterprise-iam-scale-out)
4. [Consolidated Risk & Contradiction Resolution Log](#4-consolidated-risk--contradiction-resolution-log)
5. [Development Readiness Checklist (Pre-Flight)](#5-development-readiness-checklist-pre-flight)

---

## 1. Master Execution Dependency DAG (Phases 1–6)

Every phase is structured into parallelizable waves with hard exit gates so multiple coding agents can work concurrently on independent folders without file contention.

```mermaid
flowchart TD
    Pre["Pre-Flight: Docker RAM >=16/32 GiB · /etc/hosts · LM Studio Qwen 4 · Gemini Secret"]

    subgraph P1["Phase 1: Workspace, Core Libraries & Infra Data Plane"]
        P1W["Root go.work (go 1.26) · Makefile · runbooks/"]
        P1Tel["pkg/telemetry (DLP · RedactingSpanExporter · SLO · Prober · Profiler)"]
        P1Evt["pkg/events (JetStream Streams · 11 KV Buckets · CAS Leases · MemoryMock)"]
        P1Obs["deploy/observability (OTel · Jaeger · VM · Loki · Grafana 4 UIDs)"]
        P1Sto["deploy/storage (Postgres 17+pgvector HA · NATS JetStream lite|ha)"]
        P1W --> P1Tel
        P1Tel --> P1Evt
        P1W --> P1Obs & P1Sto
    end

    subgraph P2["Phase 2: Pure-Go Platform Stack & 4 Polyglot Sample Repos"]
        P2Git["pkg/gitea-adapter (RepoReader / RepoPROpener · Custom CA)"]
        P2K8s["pkg/k8s-deployer (ClusterReader / ClusterMutator · TLS CA · Gateway API · RBAC · NetPol · Telepresence)"]
        P2Boot["cmd/bootstrap (--domain · --profile=lite|ha · --rotate-certs · Kind Registry Preflight)"]
        P2Go["samples/go-gateway-svc (Go 1.26)"]
        P2Node["samples/node-orders-svc (Node 22/TS)"]
        P2Java["samples/java-inventory-svc (Java 21/Spring 3)"]
        P2Py["samples/python-ml-risk-svc (Python 3.12/FastAPI)"]
        P2Git & P2K8s --> P2Boot
        P2Boot --> P2Go & P2Node & P2Java & P2Py
    end

    subgraph P3["Phase 3: Distributed A2A Control Plane & Dark Mode UI"]
        P3Orch["services/adk-orchestrator (Dual LLM · Dual Store · Guardrails · A2A Coordinator · API · MCP)"]
        P3Sync["services/a2a-sync-agent (A2A v2 · oasdiff · Timeout Math · SyncTrain PRs)"]
        P3Inc["services/incident-engine (A2A v2 · Pull Consumers · Causal Graph · Hybrid RAG · Read-Only AST)"]
        P3UI["services/ui-dashboard (BFF Session · KV/SSE · Dead-Man 10s/30s · Drag-Drop Board · 11 Routes)"]
    end

    subgraph P4["Phase 4: Self-Hosting, HA Scaling & Checkpointed Canaries"]
        P4CI["Independent Kaniko CI + Trivy + Syft + Cosign for All 4 Services"]
        P4HA["In-Cluster --profile=ha (Postgres+pgvector · 3-Node NATS · HPA 2..N · PDB · Tail Sampling)"]
        P4Fail["Pod-Kill Failover Test (Zero Lost Canary/Train Checkpoints)"]
        P4CI --> P4HA --> P4Fail
    end

    subgraph P5["Phase 5: Polyglot Chaos, FinOps & ADK Eval Scoreboard"]
        P5Chaos["dev/stage-Only Polyglot Chaos Harness (3-Layer prod Block Verified)"]
        P5Fin["FinOps Right-Sizing PRs (Go/Node/Java JVM/Python)"]
        P5Eval["LM Studio Qwen 4 vs Gemini /evals Scoreboard + Human RCA Feedback + /reports Exports"]
    end

    subgraph P6["Phase 6 (Tier B): Enterprise Multi-Cluster & eBPF Adapter Swap"]
        P6Swap["Temporal · Cilium Hubble/Beyla/Pyroscope/Tetragon · Kyverno · Keycloak · OpenBao+ESO · ClusterRegistry"]
    end

    Pre --> P1W
    P1Tel & P1Evt --> P2Git & P2K8s
    P1Obs & P1Sto --> P2Boot
    P2Git & P2K8s --> P3Orch
    P2Git --> P3Sync
    P2Git & P2K8s --> P3Inc
    P1Evt --> P3UI
    P3Orch & P3Sync & P3Inc & P3UI --> P4CI
    P4Fail --> P5Chaos & P5Fin & P5Eval
    P5Eval --> P6Swap
```

---

## 2. Workspace Autonomy & Per-Folder Contract

The repository is a **distributed multi-component workspace** (NOT a monolithic Go app). Coding agents MUST enforce this exact directory layout and autonomy contract from Day 1.

### 2.1 Complete Repository Tree (14 Autonomous Component Folders)

```text
kubernetes-go-programming/
├── go.work                                     # MUST pin `go 1.26` (required by google.golang.org/adk/v2; B-01)
├── Makefile                                    # Thin delegator running `$(MAKE) -C <dir> <target>` over all 14 folders
├── README.md                                   # Root repo index (links into docs/README.md)
├── docs/                                       # Authoritative planning specs (README.md, 01, 02, 03)
├── runbooks/                                   # Pre-seeded K8s & polyglot RCA runbooks (README.md + *.md)
├── deploy/
│   ├── observability/                          # README.md, Makefile, Jaeger, OTel Collector, VM, KSM, Loki, Grafana OSS (4 dashboards)
│   └── storage/                                # README.md, Makefile, Postgres 17+pgvector (HA) & NATS JetStream (lite|ha)
├── pkg/                                        # 4 Independent Reusable Go Libraries (each has go.mod `go 1.26`)
│   ├── telemetry/                              # README.md, Makefile, go.mod
│   ├── events/                                 # README.md, Makefile, go.mod
│   ├── gitea-adapter/                          # README.md, Makefile, go.mod
│   └── k8s-deployer/                           # README.md, Makefile, go.mod
├── services/                                   # 4 Independently Deployable & Scalable Control-Plane Microservices
│   ├── adk-orchestrator/                       # README.md, Makefile, go.mod, Dockerfile, .aiops.yaml, .gitea/workflows/ci.yaml
│   ├── a2a-sync-agent/                         # README.md, Makefile, go.mod, Dockerfile, .aiops.yaml, .gitea/workflows/ci.yaml
│   ├── incident-engine/                        # README.md, Makefile, go.mod, Dockerfile, .aiops.yaml, .gitea/workflows/ci.yaml
│   └── ui-dashboard/                           # README.md, Makefile, go.mod, Dockerfile, .aiops.yaml, .gitea/workflows/ci.yaml
└── samples/                                    # 4 Independent Polyglot Sample Microservice Repos (pushed separately to Gitea!)
    ├── go-gateway-svc/                         # README.md, Makefile, go.mod, Dockerfile, openapi.yaml, .aiops.yaml, .gitea/workflows/ci.yaml, k8s/{dev,stage,prod}/
    ├── node-orders-svc/                        # README.md, Makefile, package.json, tsconfig.json, Dockerfile, openapi.yaml, .aiops.yaml, .gitea/workflows/ci.yaml, k8s/{dev,stage,prod}/
    ├── java-inventory-svc/                     # README.md, Makefile, pom.xml, Dockerfile, openapi.yaml, .aiops.yaml, .gitea/workflows/ci.yaml, k8s/{dev,stage,prod}/
    └── python-ml-risk-svc/                     # README.md, Makefile, pyproject.toml, Dockerfile, openapi.yaml, .aiops.yaml, .gitea/workflows/ci.yaml, k8s/{dev,stage,prod}/
```

### 2.2 Mandatory Per-Folder `README.md` & `Makefile` Target Matrix

Every single one of the 14 component folders MUST ship both a self-contained `README.md` (purpose, architecture, env vars, endpoints/interfaces, local quickstart, tests) and a `Makefile` implementing the identical contract:

| Target | `pkg/*` (4 Go Libs) | `services/*` (4 Go Services) | `samples/*` (Go / Node / Java / Python) | `deploy/*` (2 Infra Bundles) |
| :--- | :--- | :--- | :--- | :--- |
| `make help` | Prints documented targets | Prints documented targets | Prints documented targets | Prints documented targets |
| `make build` | `go build ./...` | `CGO_ENABLED=0 go build ./cmd/...` (+ frontend asset bundle for `ui-dashboard`) | Go: `go build ./...`<br>Node: `npm run build`<br>Java: `mvn package -DskipTests`<br>Python: `uv build` | Renders/validates manifests with `AIOPS_BASE_DOMAIN` |
| `make test` | `go test -race -cover ./...` | `go test -race -cover ./...` (incl. `isolation_test.go` + `store_parity_test.go` + UI tests) | Go: `go test -race -cover ./...`<br>Node: `npm test` (`vitest`)<br>Java: `mvn test`<br>Python: `uv run pytest` | `kubectl apply --dry-run=client` + Grafana JSON/PromQL validation |
| `make lint` | `golangci-lint run` (fallback `go vet ./...`) | `golangci-lint run` (fallback `go vet ./...`) + frontend ESLint/a11y lint | Go: `golangci-lint`/`go vet`<br>Node: `npm run lint` (`eslint`)<br>Java: `mvn checkstyle:check`<br>Python: `uv run ruff check .` | YAML & kubeconform/schema validation |
| `make contract-check` | N/A | Validates `.aiops.yaml` schema + `openapi.yaml` subset | Validates `.aiops.yaml` + OpenAPI 3.0.3/3.1.0 `kin-openapi`-safe subset + CDCT assertions | N/A |
| `make docker` | N/A | Multi-arch (`linux/arm64,linux/amd64`) distroless build tagged `$(IMAGE_REPO):$(GIT_SHA)` | Multi-arch (`linux/arm64,linux/amd64`) non-root build tagged `$(IMAGE_REPO):$(GIT_SHA)` | N/A |
| `make clean` | Removes coverage/tmp files | Removes `bin/` & build artifacts | Removes `bin/` / `dist/` / `target/` / `.pytest_cache/` | Removes rendered temp manifests |

> [!IMPORTANT]
> **Zero-Helm Enforcement (B-08)**: Neither root `Makefile`, `deploy/*/Makefile`, nor `pkg/k8s-deployer` may call `helm`. All Kubernetes deployments use plain YAML (`kubectl apply`) or pure-Go `k8s.io/client-go` Server-Side Apply.

---

## 3. Phased Execution Plan & Coding Agent Implementation Guide

### Phase 1: 8-Module Go Workspace, Core Packages & Observability/Storage Foundation

**Goal**: Stand up the Go `1.26` multi-module workspace, implement & race-test `pkg/telemetry` and `pkg/events`, and deploy the Dark Mode observability stack (`deploy/observability`) + HA-capable storage plane (`deploy/storage`).

#### Implementation Wave Order (Execute in Sequence; Modules in Same Wave Run in Parallel)
- **Wave 1A (Workspace Skeleton)**: Root `go.work` (`go 1.26`), root `Makefile`, root `README.md`, `runbooks/` (`README.md` + initial Go/Node/Java/Python/K8s troubleshooting runbooks), and initial `go.mod` + `README.md` + `Makefile` stubs across all 8 Go modules.
- **Wave 1B (Core Libraries + Infra Bundles — Parallel)**:
  1. `pkg/telemetry`
  2. `pkg/events` (depends on `pkg/telemetry` DLP engine)
  3. `deploy/observability`
  4. `deploy/storage`

#### Coding Agent Per-Module Specifications

| Module | Files & Interfaces to Implement First | Mandatory Guardrails & Verified Traps | Verification Command |
| :--- | :--- | :--- | :--- |
| **`pkg/telemetry`** | 1. `dlp.go` (`Scrubber`: `Scrub(string) string`, `ScrubJSON([]byte) []byte`)<br>2. `otel.go` (`RedactingSpanExporter` + `redactedSpan` decorator; W3C `TraceContext`+`Baggage`; `trace.WithLinks` helpers)<br>3. `slo.go` (PromQL client + 5m/1h/6h multi-window burn-rate math)<br>4. `prober.go` (30s Synthetic DNS/TCP/TLS/TTFB prober exporting `aiops_synthetic_up`, `aiops_synthetic_latency_seconds`, `aiops_tls_cert_expiry_days`)<br>5. `jaeger.go` (`/api/dependencies` client)<br>6. `profiler.go` (`Profiler` interface, `ProfileSnapshot` with canonical `source`: `pprof` \| `v8_heap` \| `actuator_threaddump` \| `tracemalloc`)<br>7. `network_observer.go` (Phase 6 `NetworkObserver` interface + Phase 1–5 VictoriaMetrics/OTel `spanmetrics` adapter) | • **B-05**: `ReadOnlySpan` is immutable — MUST redact inside `RedactingSpanExporter` decorator, NOT `SpanProcessor.OnEnd`!<br>• **Canonical DLP tokens**: `[REDACTED:SECRET]`, `[REDACTED:PII:EMAIL]`, `[REDACTED:PII:PAN]` (Luhn-checked!), `[REDACTED:PII:SSN]`. Increment `aiops_dlp_redactions_total{boundary,category}`.<br>• Go RE2 linear-time regexes only (zero backtracking). | `make -C pkg/telemetry test lint` |
| **`pkg/events`** | 1. `subjects.go` (`SanitizeToken(string) string` replacing `.`, `/`, `*`, `>`, spaces with `-`)<br>2. `client.go` (modern `nats.go/jetstream.New(nc)` — NOT legacy `nc.JetStream()`; 4 streams: `AIOPS_EVENTS`, `AIOPS_LOGS`, `AIOPS_INCIDENTS`, `AIOPS_ROLLOUTS`; all **11 KV buckets** per `01` §4.12)<br>3. `publisher.go` (Boundary #2 `dlp.ScrubJSON` middleware on every publish)<br>4. `consumer.go` (durable pull consumers with `AckExplicitPolicy`, `AckWait: 30s`, `MaxDeliver: 5`, `MaxAckPending: 64`)<br>5. `lease.go` (`LeaseManager`: `Acquire`, `Renew`, `Release`, `Supersede` over `aiops_leases` KV CAS revisions)<br>6. `mock.go` (in-memory `MemoryMock` for unit tests without live NATS) | • **KV Bucket Names (exact 11)**: `aiops_health`, `aiops_repos`, `aiops_deployments`, `aiops_canaries`, `aiops_drift`, `aiops_intercepts`, `aiops_approvals`, `aiops_sync_trains`, `aiops_incidents`, `aiops_workspace_sync`, `aiops_leases`.<br>• **Lease keys**: `lease.<env>.<owner>.<repo>` and `train.<sync_train_id>`.<br>• **`AIOPS_LOGS` limits**: `MaxAge: 6h`, `MaxBytes: 1GB`. | `make -C pkg/events test lint` |
| **`deploy/observability`** | 1. Namespace `observability` + `ResourceQuota`/`LimitRange`<br>2. OTel Collector Contrib (`:4317` OTLP gRPC, `spanmetrics` connector, `transform` DLP defense-in-depth, exporters to Jaeger + Loki + VictoriaMetrics)<br>3. Jaeger v2 (`:16686`, `/api/dependencies`)<br>4. VictoriaMetrics (`:8428`) + `kube-state-metrics` + scrape configs (CoreDNS `:9153`, Traefik, pods)<br>5. Grafana Loki single-binary (`:3100`, 7–30d retention, strict low-cardinality labels `{env,owner,repo,pod,container,level}` — NEVER `trace_id` as label!)<br>6. Grafana OSS (`observability/grafana-admin-secret`, `GF_USERS_DEFAULT_THEME=dark`, `GF_USERS_ALLOW_SIGN_UP=false`, `GF_SECURITY_ALLOW_EMBEDDING=true`, **`GF_SECURITY_COOKIE_SAMESITE=none`**, **`GF_SECURITY_COOKIE_SECURE=true`**, dynamic `frame-ancestors 'self' https://ui.<domain>`) + 3 GitOps datasources (Loki Derived Field `trace_id`→Jaeger) + **4 dashboards with exact UIDs**: `aiops-rollout-progress`, `aiops-loki-logs`, `aiops-network-traffic`, `aiops-contract-health` | • Zero hardcoded `demo.test` — template `AIOPS_BASE_DOMAIN`.<br>• Size RWO PVCs Day 1 (`AllowVolumeExpansion: false` on Docker Desktop `rancher.io/local-path`!): Loki `10Gi`, VM `10Gi`.<br>• Never ship `admin/admin` Grafana defaults. | `make -C deploy/observability test` + live `kubectl -n observability get pods` |
| **`deploy/storage`** | 1. `nats-lite.yaml` (1-node JetStream `5Gi` RWO PVC) & `nats-ha.yaml` (3-node Raft StatefulSet + PDB + anti-affinity)<br>2. `postgres-pgvector.yaml` (PostgreSQL 17 + `pgvector` StatefulSet, `10Gi` RWO PVC, init script `CREATE EXTENSION IF NOT EXISTS vector;`) | • `storageClassName` parameterized via `AIOPS_STORAGE_CLASS` (default empty → cluster default).<br>• Both profiles expose unified service DNS (`nats.messaging.svc.cluster.local:4222`, `postgres.storage.svc.cluster.local:5432`). | `make -C deploy/storage test` |

#### Phase 1 Exit Criteria
- [ ] `go work sync && make -C pkg/telemetry test && make -C pkg/events test` pass with `-race` and zero skipped security tests (DLP secrets + Luhn PAN + SSN + `RedactingSpanExporter` + KV CAS lease contention).
- [ ] `deploy/observability` pods all `Ready` in `observability` namespace; VictoriaMetrics scrapes CoreDNS `:9153` and `kube-state-metrics`.
- [ ] All 4 Grafana dashboards load with exact UIDs (`aiops-rollout-progress`, `aiops-loki-logs`, `aiops-network-traffic`, `aiops-contract-health`), Dark Mode default, and Loki → Jaeger `trace_id` Derived Field configured.

---

### Phase 2: Pure-Go Platform Stack & 4 Independent Polyglot Sample Repos

**Goal**: Implement `pkg/gitea-adapter` and `pkg/k8s-deployer`, run `cmd/bootstrap --domain=<domain> --profile=lite|ha` to stand up the entire zero-Helm platform stack, and build/push/deploy all 4 independent interdependent polyglot sample microservices (`Go → Node → Java + Python`).

#### Implementation Wave Order
- **Wave 2A (Platform Libraries — Parallel)**: `pkg/gitea-adapter` and `pkg/k8s-deployer`.
- **Wave 2B (Bootstrapper)**: `services/adk-orchestrator/cmd/bootstrap` (wires `k8s-deployer` + `gitea-adapter` + `deploy/*`).
- **Wave 2C (4 Independent Polyglot Sample Repos — Parallel)**: `samples/go-gateway-svc`, `samples/node-orders-svc`, `samples/java-inventory-svc`, `samples/python-ml-risk-svc`.

#### Coding Agent Per-Module Specifications

| Module | Files & Interfaces to Implement First | Mandatory Guardrails & Verified Traps | Verification Command |
| :--- | :--- | :--- | :--- |
| **`pkg/gitea-adapter`** | 1. `reader.go` (`RepoReader` strictly read-only: `DiscoverRepos`, `GetFileContents`, `ListCommits`, `GetCommitDiff`, `ListPullRequests`, `GetPullRequestDiff`, `GetCommitChecks`)<br>2. `pr_opener.go` (`RepoPROpener` embedding `RepoReader`: `CreateBlankRepo`, `EnsureWebhook`, `DeleteWebhook`, `OpenFixPR`, `MergePullRequest` [squash/merge/rebase], `ClosePullRequest`, `ReviewPullRequest`, `OpenRevertPR`, `CherryPickToBranch`, `CreateTag`, `SetCommitStatus`)<br>3. `client.go` (custom `http.Client` trusting `aiops-root-ca-pub`!)<br>4. `gitea_init.go` (automated admin user, API/runner tokens, `imagePullSecrets` sync, `aiops-cache` org creation) | • **Zero `os/exec` git CLI**: all revert/cherry-pick/tag/branch/PR ops use Gitea HTTP API.<br>• `blank_minimal` creates initial `README.md` on `main`; `blank_empty` creates bare repo.<br>• **TLS Trap**: MUST pass `gitea.SetHTTPClient(customCAClient)` trusting `aiops-root-ca-pub`. | `make -C pkg/gitea-adapter test lint` |
| **`pkg/k8s-deployer`** | 1. `reader.go` (`ClusterReader`: `ListPods`, `StreamPodLogs`, `GetDeploymentState`, `GetHTTPRoute`, `ListEvents`, `DetectDrift`, `ListActiveIntercepts`)<br>2. `mutator.go` (`ClusterMutator` embedding `ClusterReader`: `ApplyWorkload`, `SetCanaryWeights`, `AbortCanary`, `RollbackDeployment`, `ScaleDeployment`, `ReconcileDrift`, `UpsertAppSecrets`, `DeleteAppSecret`, `StagePendingProdSecret`, `CommitPendingProdSecret`, `CleanupPendingProdSecret`, `ListAppSecretFingerprints`, `UpsertAppConfig`, `GetAppConfig`, `SyncContractNetworkPolicy`, `DeleteRepoWorkloads`)<br>3. `registry.go` (Phase 6 `ClusterRegistry` interface + Phase 1–5 single-cluster multi-ns adapter)<br>4. `tls_ca.go` (ECDSA P-256 10y Root CA + 365d Multi-SAN leaf for `--domain` + `--rotate-certs` + CoreDNS `# BEGIN AIOPS-DOMAIN` rewrite + Kind containerd `hosts.toml` generator & pull preflight probe!)<br>5. `rbac.go` (5+2 least-privilege ServiceAccounts per `01` §4.1: `aiops-orchestrator-sa`, read-only `aiops-incident-engine-sa`, zero-RBAC `aiops-a2a-sync-sa` / `aiops-ui-dashboard-sa` / `aiops-code-sa`, `gitea`-only `act-runner-builder-sa`, non-prod-only `telepresence-traffic-manager-sa`)<br>6. `networkpolicy.go` (default-deny `prod` ingress + contract-synthesized intra-`prod` polyglot allow rules)<br>7. `gateway.go` (Traefik v3 + Gateway API v1.2 CRDs + infinite-repo `PathPrefix: /<repo>` + `URLRewrite: /` + weighted Canary `HTTPRoute`)<br>8. `platform_stack.go` (pure-Go apply of Traefik, NATS, Gitea `INSTALL_LOCK=true`, `host`-mode `act_runner`, Dark Mode `openvscode-server` + `workspace-sync` sidecar consuming `aiops.events.repos.>`, OSS Telepresence)<br>9. `scaling.go` (HPA `autoscaling/v2`, PDB `policy/v1`, `TopologySpreadConstraints`, `PriorityClass`, `ResourceQuota`/`LimitRange`)<br>10. `informer_watcher.go` (SharedInformer log tail → Boundary #1 `dlp.Scrub` → Loki + `AIOPS_LOGS`; Drift Detector stripping `traffic-agent` sidecars & Telepresence annotations; active intercepts → `aiops_intercepts` KV)<br>11. `backup.go` (atomic `batch/v1` `CronJob` running SQLite `VACUUM INTO` / Postgres `pg_dump` + Gitea snapshot + Root CA checksum → `aiops_health/backup_status`) | • **B-07 (Kind Containerd)**: `cmd/bootstrap` MUST run the Registry Pull Preflight Probe and output exact `hosts.toml` trust instructions if any Kind node fails TLS/DNS pull.<br>• **Fencing Token Check**: `SetCanaryWeights` & `ApplyWorkload` check `aiops.io/fencing-token` annotation and reject stale `< current` tokens.<br>• **`prod` Telepresence Wall**: stamp `telepresence.getambassador.io/inject-traffic-agent: "disabled"` on every `prod` Deployment template.<br>• **Gateway API Rule**: TLS secret `aiops-wildcard-tls` lives in `traefik` ns with `allowedRoutes.namespaces.from: All`. | `make -C pkg/k8s-deployer test lint` (uses `client-go/kubernetes/fake` + `gateway-api/.../versioned/fake`) |
| **`samples/go-gateway-svc`** | Go 1.26 (`net/http` `:8080`, internal admin `:6060` `/debug/pprof`), calls `node-orders-svc` & `java-inventory-svc` with W3C `traceparent`, OTel Go SDK, `/metrics`, `/livez`, `/readyz`, `openapi.yaml` (3.0.3/3.1.0 subset), `.aiops.yaml`, non-blocking `kin-openapi` runtime response validator (`dev`/`stage`), `/chaos/*` ONLY mounted when `APP_ENV != "prod"`, multi-arch `Dockerfile`, Kaniko+Trivy+Syft+Cosign `.gitea/workflows/ci.yaml`, `k8s/{dev,stage,prod}/` | • All hypermedia/OpenAPI links MUST be relative (for `ReplacePrefixMatch: /`).<br>• Kaniko CI uses `--cache=true --cache-repo=gitea.<domain>/aiops-cache/kaniko --digest-file=/workspace/image-digest.txt`.<br>• Timeout/retry budgets in `.aiops.yaml` MUST satisfy $A(P) \le 4$ (`01` §4.10). | `make -C samples/go-gateway-svc test lint contract-check` |
| **`samples/node-orders-svc`** | Node 22 / TS (`Fastify` `:3001`, internal admin `:3002` `/debug/heap` via `v8` + 3s sampling `inspector`), calls `java-inventory-svc` & `python-ml-risk-svc`, OTel JS SDK, `prom-client` `/metrics`, `ajv` runtime response validator (`dev`/`stage`), `APP_ENV != "prod"` `/chaos/*`, `vitest`, `eslint`, `openapi.yaml`, `.aiops.yaml`, `k8s/{dev,stage,prod}/` | • Set `"engines": {"node": ">=22.0.0"}` (host is Node 26 — avoid Node 26-only APIs).<br>• Use sampling heap profiler ONLY (never stop-the-world snapshot). | `make -C samples/node-orders-svc test lint contract-check` |
| **`samples/java-inventory-svc`** | Java 21 (`Spring Boot 3.4+` `:8081`, internal `management.server.port=8082` `/actuator/prometheus` + `/actuator/threaddump`), leaf provider, OTel Java SDK, Atlassian `swagger-request-validator` (`dev`/`stage`), `APP_ENV != "prod"` `/chaos/*`, `pom.xml`, `openapi.yaml`, `.aiops.yaml`, `k8s/{dev,stage,prod}/` | • **B-08**: MUST set `<maven.compiler.release>21</maven.compiler.release>` in `pom.xml` so host Java 27 builds Java 21 bytecode cleanly! | `make -C samples/java-inventory-svc test lint contract-check` |
| **`samples/python-ml-risk-svc`** | Python 3.12 (`FastAPI`/`uvicorn` `:8000`, internal admin `:8001` `/debug/memory` via `tracemalloc.start(5)` + `gc`), leaf provider, OTel Python SDK, `prometheus-client`, `openapi-core` runtime validator (`dev`/`stage`), `APP_ENV != "prod"` `/chaos/*`, `pyproject.toml`, `pytest`, `ruff`, `openapi.yaml`, `.aiops.yaml`, `k8s/{dev,stage,prod}/` | • Set `requires-python = ">=3.12"` (host is Python 3.13).<br>• `tracemalloc.start(5)` keeps memory overhead `< 3%`. | `make -C samples/python-ml-risk-svc test lint contract-check` |

#### Phase 2 Exit Criteria
- [ ] `make -C pkg/gitea-adapter test && make -C pkg/k8s-deployer test` pass with `-race`.
- [ ] `make test && make contract-check` pass independently inside all 4 `samples/*` folders.
- [ ] `go run ./services/adk-orchestrator/cmd/bootstrap --domain=demo.test --profile=lite` succeeds end-to-end (zero Helm calls, Registry Pull Preflight Probe green, Gitea auto-initialized, all 4 sample repos pushed independently).
- [ ] All 4 sample repos build via ephemeral Kaniko Jobs (with cache repo warm on 2nd run), sign with Cosign, deploy to `https://{dev,stage,prod}.demo.test/<repo>/`, and emit an unbroken 4-hop trace (`Go → Node → Java + Python`) visible in Jaeger `/api/dependencies` & Grafana `aiops-network-traffic`.
- [ ] `telepresence intercept go-gateway-svc -n dev` succeeds (with zero false Drift alarms), while `telepresence intercept go-gateway-svc -n prod` is rejected by K8s RBAC + pod annotation.

---

### Phase 3: Distributed A2A Control Plane & Dark Mode Drag-and-Drop UI

**Goal**: Implement all 4 horizontally scalable control-plane microservices (`adk-orchestrator`, `a2a-sync-agent`, `incident-engine`, `ui-dashboard`) adhering strictly to the verified cross-spec contracts in `01` §4.12 and `02` §6.

#### Implementation Wave Order
- **Wave 3A (Shared Contracts & Persistence First)**: `services/adk-orchestrator/internal/{store,guardrails,llm,config}` (establish dual `postgres`/`sqlite` parity + `AuthorizedAction` + `DLPBudgetedLLM` + Cosign verifier).
- **Wave 3B (All 4 Microservices — Parallel across separate folders!)**:
  1. `services/adk-orchestrator` (A2A Coordinator, API Router, Prompt Router, Canary Workflow, Reports, Generic Signed Webhook, Read-Only `/mcp`)
  2. `services/a2a-sync-agent` (A2A v2 Server, `oasdiff` Breaking-Change Diff, Timeout/Retry-Storm Math, SyncTrain PR Opener & Topological Planner)
  3. `services/incident-engine` (A2A v2 Server, JetStream Pull Consumers, Causal Cascade Collapse, Hybrid RAG Memory, Polyglot Profiler Client, Versioned `prompts/*.tmpl`)
  4. `services/ui-dashboard` (Go BFF + Static Dark Mode Web App covering all 11 routes, Drag-and-Drop Board, self-hosted `vs-dark` Monaco, Dead-Man's Switch, WCAG 2.1 AA)

#### Coding Agent Per-Module Specifications

| Service | Interfaces & Components to Implement First | Mandatory Guardrails & Verified Traps | Verification Command |
| :--- | :--- | :--- | :--- |
| **`services/adk-orchestrator`** | 1. `internal/store`: `Store` & `MemoryStore` with **both** `sqlite` (`modernc.org/sqlite`, WAL + `SetMaxOpenConns(1)` + FTS5 + Float32 cosine RRF) and `postgres` (`pgxpool` + `pgxvector.RegisterTypes` in `AfterConnect` + `tsvector` + HNSW `<=>` RRF) + **`store_parity_test.go`**<br>2. `internal/guardrails`: non-forgeable `AuthorizedAction`, `PolicyEngine` (Phase 6 seam), `verify_image.go` (Cosign `IgnoreTlog: true` + custom CA + `cosign-pub-key` + Trivy `CRITICAL == 0`), DB migration lock (`MIGRATION_CONFIRM_REQUIRED` `409`), `10m` rollback cooldown & oscillation breaker<br>3. `internal/llm`: Dual router (`dev` → `openaimodel` with **`API: openaimodel.APIChatCompletions`** for LM Studio `Qwen 4`; `stage`/`prod` → `gemini` fail-closed) wrapped in `DLPBudgetedLLM` (Boundary #4 DLP + `max_tool_calls: 8`, `max_llm_turns: 6`, `max_tool_output_bytes: 4096`, `daily_gemini_usd_cap`)<br>4. `internal/a2a`: `google.golang.org/adk/v2/server/adka2a/v2` + `a2a-go/v2` client/server serving **both** `/.well-known/agent-card.json` & `/.well-known/agent.json`, injecting W3C `traceparent` + internal Bearer<br>5. `internal/rollout`: `WorkflowRunner` (Phase 6 seam) + checkpointed Gateway API Canary (`10→50→100` or `5→25→50→100` if `risk_score >= 70`) + per-target `LeaseManager` fencing tokens<br>6. `internal/server`: ALL canonical proxied `/api/v1/*` routes (`01` §4.12 B), canonical structured error envelope (`12` `UPPER_SNAKE` codes), `POST /webhooks/gitea` (HMAC-SHA256), `POST /mcp` (read-only SRE tools), stateless-HA `prod` HITL secret staging (`app-secrets-<repo>-pending-<approval_id>`) + 10s heartbeat to `aiops_health/adk-orchestrator` + infra health keys (`nats_raft`, `storage_status`, `backup_status`, `tls_expiry`)<br>7. `internal/reports`: Deterministic DORA, SLO, Security/SBOM, FinOps, Postmortem Archive (`GET /reports/postmortems` & `/postmortem/{id}`), AI Eval JSON & Markdown exporters<br>8. `internal/notify`: Generic Signed Webhook (`X-AIOps-Signature-256`, exponential backoff)<br>9. **`isolation_test.go`**: AST forbids `os/exec` in `internal/agents` and enforces `AuthorizedAction` on `RollbackDeployment` | • **B-01/B-02/B-03/B-06**: `go 1.26`, `adka2a/v2`, `APIChatCompletions`, Cosign `IgnoreTlog: true`.<br>• **Chaos Layer 1**: `POST /api/v1/chaos/prod/...` returns `403 CHAOS_FORBIDDEN_IN_PROD` before any body/handler logic.<br>• **Prod Secrets**: NEVER persist secret plaintext to Postgres/SQLite/JetStream/RAM/logs/spans; stage in unmounted `app-secrets-<repo>-pending-<approval_id>` K8s Secret with TTL GC.<br>• **Crash Logs (`previous=true`)**: `GET /api/v1/repos/{o}/{r}/logs/tail?previous=true` fetches via `ClusterReader.StreamPodLogs(Previous: true)` + Boundary #1 DLP scrub. | `make -C services/adk-orchestrator test lint contract-check` (includes `isolation_test.go` & `store_parity_test.go`) |
| **`services/a2a-sync-agent`** | 1. `internal/a2a`: A2A v2 server (`/.well-known/agent-card.json` + `/.well-known/agent.json`), skills `check_contract_breaking_change`, `sync_dependent_repos`, `plan_topological_rollout`, `coordinate_cross_repo_rollback`<br>2. `internal/contracts`: `oasdiff` (`diff.NewConfig().WithCheckBreaking()` — NEVER `&diff.Config{}`!) + `budgets.go` (exact timeout headroom & $A(P) = \prod (1+\text{max\_retries}) \le 4$ math per `01` §4.10)<br>3. `internal/graph` & `internal/train`: Polyglot DAG + Kahn's topological rollout (`Python+Java → Node → Go`) & reverse-topological rollback + `aiops_sync_trains` KV + `aiops_leases` (`train.<id>`)<br>4. `internal/prsync`: Opens linked compatibility PRs via `RepoPROpener`, sets Gitea commit status `aiops/sync-train` & `aiops/timeout-budget`<br>5. 10s heartbeat to `aiops_health/a2a-sync-agent`<br>6. **`isolation_test.go`**: AST forbids `pkg/k8s-deployer`, `k8s.io/client-go`, `gateway-api`, `os/exec` | • **Zero K8s RBAC** (`automountServiceAccountToken: false`).<br>• Never allow independent merge of breaking PR while `SyncTrain` is incomplete (`SYNC_TRAIN_BLOCKED` `409`). | `make -C services/a2a-sync-agent test lint contract-check` |
| **`services/incident-engine`** | 1. `internal/a2a`: A2A v2 server (`/.well-known/agent-card.json` + `/.well-known/agent.json`), skills `diagnose_incident`, `query_causal_topology`, `snapshot_profile`, `generate_postmortem`<br>2. `internal/watcher` & `internal/slo`: JetStream durable pull consumers (`AIOPS_LOGS`, `AIOPS_EVENTS`) + VictoriaMetrics multi-window SLO burn-rate + Synthetic prober evaluator; strictly pauses watchers for `state="blank"` & `state="detached"` repos!<br>3. `internal/topology`: Jaeger `/api/dependencies` + `.aiops.yaml` causal graph collapsing downstream cascade alerts (`Go`/`Node` victims) into 1 Root Incident (`Python`/`Java` culprit) with OTel Span Links (`T1→T2→T3`)<br>4. `internal/rca` & `internal/memory`: Read-only ADK RCA agent (`DLPBudgetedLLM`, versioned `prompts/*.tmpl` + deterministic replay tests), Hybrid RAG (`store.MemoryStore` seeded from `runbooks/`), human feedback `RecordRCAFeedback(..., actualRootService, ...)`<br>5. `internal/finops`: VictoriaMetrics P95 CPU/Mem + Java JVM heap right-sizing recommendations<br>6. 10s heartbeat to `aiops_health/incident-engine` + writes `aiops_incidents` KV<br>7. **`isolation_test.go`**: AST forbids `ClusterMutator`, `RepoPROpener`, `os/exec`, K8s write helpers | • **Compile-time & Runtime Read-Only**: imports ONLY `ClusterReader` & `RepoReader`; K8s SA has zero write verbs & zero `secrets` access.<br>• Blank/detached repos MUST emit zero false SLO/Drift alarms. | `make -C services/incident-engine test lint contract-check` |
| **`services/ui-dashboard`** | 1. `cmd/ui/main.go` (Go BFF):<br>   - Dynamic `AIOPS_BASE_DOMAIN` config (`GET /api/v1/ui-config` + inline `#aiops-config`)<br>   - BFF Auth (`POST/DELETE /api/v1/auth/session` setting `HttpOnly; Secure; SameSite=Lax; Path=/` `__Host-aiops_session` cookie; translates cookie → `Authorization: Bearer` + `X-Operator-ID` on proxied mutations)<br>   - `GET /api/v1/state/snapshot` reading all 11 KV buckets<br>   - `GET /api/v1/events/stream` filtered SSE + 15s keepalive + `resync_required` gap detection<br>   - Independent Dead-Man's Switch poller (`5s` check on `aiops_health/adk-orchestrator`, `> 30s` crimson alert)<br>   - `GET /api/v1/repos/{o}/{r}/logs/tail`: serves `previous=false` directly from JetStream `AIOPS_LOGS`, reverse-proxies `previous=true` to `adk-orchestrator`!<br>   - Dynamic CSP (`frame-src https://code.<d> https://grafana.<d>; worker-src 'self' blob:; font-src 'self' data:; script-src 'nonce-...' 'strict-dynamic'`)<br>   - **`isolation_test.go`**: AST forbids `pkg/k8s-deployer`, `pkg/gitea-adapter`, `k8s.io/client-go`, `os/exec`<br>2. `web/` (Dark Mode Frontend per `02-ui-ux-spec.md`):<br>   - All 11 routes (`/`, `/repos/{o}/{r}/pipeline`, `/dev`, `/stage`, `/prod`, `/repos/{o}/{r}/logs`, `/code`, `/grafana`, `/incidents`, `/reports`, `/evals`)<br>   - WCAG 2.1 AA Dark tokens (`color-scheme: dark`, zero `oklch` gray mixing), native `<dialog>` (`showModal()`, `autofocus` on Cancel for destructive dialogs), Popover API, self-hosted `vs-dark` Monaco (`web/assets/monaco/`), Sanitizer API (`setHTML()` + lazy `DOMPurify` fallback), centralized root ARIA live regions<br>   - 5-swimlane Drag-and-Drop Board + A2A Sync Train Banner + keyboard move parity + Confirmation Drawers (NEVER silent `prod` mutation!)<br>   - Strict `/prod` DOM exclusion of Chaos & Telepresence components<br>   - Write-Only Secrets UI (`secrets` map + `reason`; `items[]` fingerprints only; clears password input on 200/202)<br>   - DLP pill highlighter matching `\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]` | • **Zero hardcoded `demo.test`** in `web/`.<br>• **Zero K8s/Gitea RBAC** (`automountServiceAccountToken: false`).<br>• Never render Telepresence or Chaos in `/prod` DOM.<br>• Never mutate `prod` on bare drag-drop mouse-up.<br>• Never persist Bearer token in `localStorage` or plaintext secrets in client state. | `make -C services/ui-dashboard test lint` + all 6 acceptance tests in `02` §7.5 (zero hardcoded domains, `/prod` DOM isolation, no silent `prod` mutation, write-only secrets, Dead-Man's Switch >30s, `axe-core` WCAG 2.1 AA & keyboard audit) |

#### Phase 3 Exit Criteria
- [ ] All 4 control-plane `isolation_test.go` AST checks and `store_parity_test.go` (SQLite + Postgres) pass.
- [ ] **A2A Sync Train End-to-End Proof**: Renaming a response field in `java-inventory-svc/openapi.yaml` causes `a2a-sync-agent` to block independent merge (`aiops/sync-train = pending`) and open linked compatibility PRs in `node-orders-svc` & `go-gateway-svc`; `/pipeline` renders the A2A Sync Train Banner and merges/promotes in topological order (`Java → Node → Go`).
- [ ] **Cascade Collapse Proof**: Injecting an error in `python-ml-risk-svc` collapses downstream `node-orders-svc` & `go-gateway-svc` alerts into 1 Root Incident blaming `python-ml-risk-svc` with Span Link `T1 → T2`.
- [ ] **UI Safety Proof**: All 6 tests in `02` §7.5 pass; stopping `adk-orchestrator` triggers the crimson Dead-Man's Switch banner within `<= 35s` while KV reads stay live.

---

### Phase 4: Self-Hosting, Multi-Replica HA (`--profile=ha`) & Checkpointed Canaries

**Goal**: Eliminate all local single-replica shortcuts by building, scanning, signing, and running all 4 control-plane services in-cluster under **`--profile=ha`** (`PostgreSQL 17 + pgvector`, 3-node Raft NATS JetStream, HPA `2..N`, PDBs, `TopologySpreadConstraints`, and OTel Collector `tail_sampling`).

#### Coding Agent Tasks
1. **Self-Hosted Control-Plane CI**: Push `services/{adk-orchestrator,a2a-sync-agent,incident-engine,ui-dashboard}` to Gitea with independent `.gitea/workflows/ci.yaml` (unit tests + `isolation_test.go` + Kaniko multi-arch distroless with `--cache-repo` + Trivy `CRITICAL == 0` + Syft SBOM + Cosign sign).
2. **HA Storage & Messaging Promotion**: Run `cmd/bootstrap --domain=<domain> --profile=ha` enabling `STORE_DRIVER=postgres` (`pgxpool` + `pgvector` HNSW), 3-node Raft NATS JetStream (`Replicas: 3` across `desktop-control-plane`, `desktop-worker`, `desktop-worker2`), and HPA (`2..10` for `orchestrator`/`a2a-sync`/`ui-dashboard`; `2..20` for `incident-engine`) + `PodDisruptionBudget (minAvailable: 1)` + `TopologySpreadConstraints`.
3. **Observability Hardening**: Enable OTel Collector `tail_sampling` (100% errors, 100% slow `> 500ms`, 100% deploy/incident traces, 10% baseline healthy) and verify `backup.go` `CronJob` (`pg_dump` + Gitea dump + Root CA checksum) updates `aiops_health/backup_status`.
4. **Live Chaos Failover Drill**: Start a Gateway API Canary (`10% → 50% → 100%`) and an A2A Sync Train, then `kubectl -n aiops delete pod` on 1 replica of `adk-orchestrator` AND 1 replica of `incident-engine` mid-rollout.

#### Phase 4 Exit Criteria
- [ ] All 4 control-plane services run `>= 2` Ready replicas in `aiops` namespace backed by `STORE_DRIVER=postgres` (`pgvector`) and 3-node Raft NATS.
- [ ] Killing 1 `adk-orchestrator` replica mid-Canary / mid-Sync-Train causes **zero UI downtime, zero duplicate mutations (fencing token verified), and automatic checkpoint resumption** by the surviving replica.
- [ ] Pending `prod` HITL secret write queued on `adk-orchestrator` Pod A commits cleanly when approved on Pod B via unmounted `app-secrets-<repo>-pending-<approval_id>` Secret (and deletes the staging Secret immediately after).
- [ ] Atomic backup `CronJob` completes cleanly and reports fresh timestamp on `/` Self-Health Strip & `/reports` Security tab.

---

### Phase 5: Polyglot Chaos Harness, FinOps Right-Sizing & ADK Eval Scoreboard

**Goal**: Exercise the full closed-loop AIOps intelligence across all 4 polyglot stacks in `dev`/`stage`, prove `prod` remains completely immune to Chaos, validate FinOps PR recommendations, and objectively benchmark **LM Studio (`Qwen 4`)** vs. **Google Gemini** on `/evals`.

#### Coding Agent Tasks
1. **Polyglot Chaos Suite (`dev` & `stage` ONLY)**:
   - Implement and run all 5 ground-truth fault scenarios across the 4 stacks: (a) Python HTTP 500 cascade (`python-ml-risk-svc` → `node`/`go` victims), (b) Java JVM OOM/GC pressure (`java-inventory-svc`), (c) Go goroutine/heap leak captured by `pprof` (`go-gateway-svc`), (d) Node CrashLoopBackOff verified via `Jump to Crash (Previous: true)` (`node-orders-svc`), (e) Out-of-band `kubectl scale` GitOps Drift.
   - Run automated security test verifying `POST /api/v1/chaos/prod/...` returns `403 CHAOS_FORBIDDEN_IN_PROD`, `/chaos/*` returns `404` on all 4 `prod` pods, and cross-ns calls into `prod` are blocked by `NetworkPolicy`.
2. **FinOps Right-Sizing Engine**: Wire `incident-engine/internal/finops` to query VictoriaMetrics P95 CPU/Memory + Java Micrometer JVM heap (`jvm_memory_used_bytes`) and trigger `POST /api/v1/repos/{o}/{r}/envs/{env}/finops/rightsize-pr` opening clean K8s resource-limit PRs.
3. **ADK Eval Scoreboard & Executive Reports**:
   - Execute paired benchmark runs on `/evals` scoring **LM Studio (`Qwen 4`)** vs. **Google Gemini** on RCA Accuracy %, False-Positive Rate, MTTD, MTTR, and Token/USD Spend (verifying `daily_gemini_usd_cap` `429 LLM_BUDGET_CAP_REACHED` circuit breaker).
   - Exercise human RCA correction feedback (`POST /api/v1/incidents/{id}/feedback` with `verdict: "wrong"`, `actual_root_service`, `correction_note`) and verify Hybrid RAG memory retrieval improves on replay.
   - Export all 6 deterministic reports (`DORA`, `SLO`, `Security/SBOM`, `FinOps`, `Postmortem`, `AI Eval`) in both JSON & Markdown from `/reports` and verify Read-Only SRE MCP (`POST /mcp`) from an external client.

#### Phase 5 Exit Criteria
- [ ] All 5 polyglot chaos scenarios produce accurate Root Incidents, profiler hotspots (`pprof`/`v8_heap`/`actuator_threaddump`/`tracemalloc`), and postmortems in `dev`/`stage`.
- [ ] 3-layer `prod` chaos block verified by automated tests (`403` API + `404` app + `NetworkPolicy` drop + zero `/prod` UI DOM controls).
- [ ] `/evals` displays populated side-by-side `LM Studio (Qwen 4)` vs. `Google Gemini` metrics and `/reports` exports deterministic JSON & Markdown across all 6 tabs.

---

### Phase 6 (Tier B): Multi-Cluster, Kernel eBPF & Enterprise IAM Scale-Out

Because Phases 1–4 already solve HA PostgreSQL + `pgvector`, stateless HPA microservices, distributed JetStream pull consumers, and 4-layer A2A contracts, Phase 6 requires **zero core architecture refactors** — only swapping 5 enterprise adapters behind the Go interfaces locked in [01-research-and-blockers.md §5.2](./01-research-and-blockers.md#52-phase-6-tier-b-enterprise-go-interface-contracts):

| Locked Go Interface | Phase 1–5 Adapter | Phase 6 Enterprise OSS Adapter (100% OSI) | Unlock Scope |
| :--- | :--- | :--- | :--- |
| `rollout.WorkflowRunner` | Checkpointed Postgres/SQLite + JetStream KV Canary Runner | **Temporal** (MIT) | Multi-region durable rollouts & long-running Saga trains |
| `telemetry.NetworkObserver` & `telemetry.Profiler` | OTel `spanmetrics` + Traefik + CoreDNS + On-Demand Polyglot Profiler | **Cilium Hubble** + **OTel Beyla** + **Grafana Pyroscope** + **Tetragon** | Native Linux kernel eBPF packet-drop visibility, continuous fleet profiling, runtime syscall security |
| `guardrails.PolicyEngine` | In-process Cosign + Trivy + Migration Lock + Drift Detector | **Kyverno** (CNCF Apache 2.0) | K8s ValidatingAdmissionWebhook blocking raw `kubectl apply` bypasses |
| `auth.AuthProvider` & `auth.VaultProvider` | Static Bearer + `X-Operator-ID` & Write-Only K8s Secrets | **Keycloak** (OIDC/SSO RBAC) + **OpenBao** (MPL-2.0) + **External Secrets Operator** | Multi-team role separation (SRE vs AppDev vs Auditor) & dynamic short-lived vault credentials |
| `k8sdeployer.ClusterRegistry` | Single-cluster multi-namespace (`dev`/`stage`/`prod`) | **Multi-Cluster Federation** | Physically isolated `dev`, `stage`, and `prod` Kubernetes clusters |

---

## 4. Consolidated Risk & Contradiction Resolution Log

Every item below was uncovered during live host/SDK verification ([01-research-and-blockers.md](./01-research-and-blockers.md)) or adversarial cross-document critique between `01-research-and-blockers.md` and `02-ui-ux-spec.md`, and is now **resolved and locked** across all `/docs` specs:

| ID | Category | Contradiction / Risk Uncovered | Canonical Resolution Locked Across All Specs |
| :---: | :--- | :--- | :--- |
| **R-01** | **Go / ADK SDK** | Baseline planned `go 1.25`, `server/adka2a`, and `/.well-known/agent.json`; verified `google.golang.org/adk/v2` requires **`go 1.26+`**, deprecates `server/adka2a` for **`server/adka2a/v2`**, and A2A v1.0 standardizes **`/.well-known/agent-card.json`**. | Pin `go 1.26` in `go.work` & all 8 `go.mod` files; import `server/adka2a/v2` + `a2a-go/v2`; serve AgentCard at **both** `/.well-known/agent-card.json` and `/.well-known/agent.json`. |
| **R-02** | **LM Studio API** | `openaimodel` defaults to OpenAI `/v1/responses`, returning `404` against LM Studio `Qwen 4`. | Explicitly set `API: openaimodel.APIChatCompletions` for `dev` (`http://host.docker.internal:1234/v1` in-cluster / `http://localhost:1234/v1` host). |
| **R-03** | **Docker Desktop RAM Trap** | Local Docker Desktop runs 3 Kind nodes sharing ONE `7.75 GiB` LinuxKit VM, causing K8s to misreport `3 × 7.75 = 23.25 GiB` allocatable and risking silent LinuxKit OOM-kills. | Mandatory Pre-Flight: raise Docker Desktop VM RAM to **`16 GiB`** (`--profile=lite`) or **`28–32 GiB`** (`--profile=ha`), preserving Apple Silicon unified memory for LM Studio `Qwen 4`. Size all RWO PVCs Day 1 (`AllowVolumeExpansion: false`). |
| **R-04** | **Kind Containerd & Private Cosign** | Multi-node Kind containerd ignores CoreDNS & host `/etc/hosts`; `cosign.VerifyImageSignatures` defaults to public Rekor & system CAs, rejecting private Gitea images. | Pair CoreDNS rewrite with containerd `hosts.toml` + `ca.crt` + `cmd/bootstrap` Registry Pull Preflight Probe; configure Cosign with `IgnoreTlog: true`, `cosign-pub-key`, and custom CA transport. |
| **R-05** | **OTel Span Immutability** | `sdktrace.ReadOnlySpan` is immutable — cannot scrub attributes inside `SpanProcessor.OnEnd`. | Implement `RedactingSpanExporter` returning a `redactedSpan` decorator scrubbing `Attributes()`, `Events()`, and `Status()` via `pkg/telemetry/dlp.go`. |
| **R-06** | **HTTP API Route & Error Drift** | Initial `01` vs `02` diverged on 9 routes (`/gitea/repos/discover`, `/prs/` vs `/pulls/`, `/prompt` vs `/prompts`, `/chaos/inject` vs `/chaos/{env}/{o}/{r}`, `/merge-and-deploy` vs `/{merge\|promote\|rollback}`, `/envs/{env}/` prefixes, missing `/topology`, `/preflight`, `/postmortems`) and flat vs structured errors. | Unified 100% of routes in `01` §4.12 & `02` §6.2 (splitting `UI BFF` vs `Proxy` owners) and standardized structured `{"error":{"code","message","details","retryable","trace_id"}}` with 12 `UPPER_SNAKE` codes (incl. `409 MIGRATION_CONFIRM_REQUIRED`). |
| **R-07** | **Prod HITL Secret Staging (HA Security)** | Queuing a `prod` secret write (`202 hitl_pending`, 15m TTL) across HPA `2..10` replicas conflicted with *"secret values never stored in Postgres/SQLite/JetStream/RAM"*. | Stage pending `prod` secret values in an **unmounted** K8s Secret `app-secrets-<repo>-pending-<approval_id>` in `prod` (TTL GC on reject/expiry); store ONLY key names + `sha256_prefix` in DB/KV `PendingApproval`. Unified `PUT` (`{"secrets":{...},"reason":"..."}`) & `GET` (`items[]` + `updated_by`). |
| **R-08** | **Dead-Man's Switch Timing & KV Parity** | `01` specified 30s heartbeat / 45s alert while `02` alerted at `> 30s` (causing continuous false alarms!), and KV bucket/key sets differed (6 vs 10 buckets). | Fixed timing math: **`10s` heartbeat** (KV TTL `60s`), `ui-dashboard` **`5s` check**, alert at **`> 30s`** (3 missed beats). Reconciled all **11 KV buckets** (`aiops_leases` using `lease.<env>.<o>.<r>` & `train.<id>`) and **7 `aiops_health` keys**. |
| **R-09** | **`workspace-sync` Subject Bug** | `01` §4.8 subscribed `workspace-sync` to `aiops.repos.>`, matching zero streams (`AIOPS_EVENTS` captures `aiops.events.>`). | Fixed `workspace-sync` subscription to **`aiops.events.repos.>`** on `AIOPS_EVENTS` and added `aiops_workspace_sync` KV status reporting. |
| **R-10** | **`Jump to Crash` Zero-RBAC Split** | `ui-dashboard` has ZERO K8s RBAC, so serving `previous=true` crash tails directly from `AIOPS_LOGS` was impossible without violating RBAC isolation. | Split `GET .../logs/tail`: `previous=false` serves directly from JetStream `AIOPS_LOGS` in `ui-dashboard` BFF; `previous=true` reverse-proxies to `adk-orchestrator` → `ClusterReader.StreamPodLogs(Previous: true)` + Boundary #1 DLP scrub. |
| **R-11** | **DLP Token & Profiler Schema Parity** | `01` emitted `[REDACTED_EMAIL]` while `02` highlighted `[REDACTED:PII]`; `ProfileSnapshot` differed on `language`/`runtime`, `top_hotspots`/`hotspots`, and `source` values. | Standardized DLP tokens to `[REDACTED:SECRET]` & `[REDACTED:PII:EMAIL\|PAN\|SSN]` (UI regex `\[REDACTED:(SECRET\|PII)(?::[A-Z_]+)?\]`) and unified `ProfileSnapshot` JSON with canonical `source` enum (`pprof` \| `v8_heap` \| `actuator_threaddump` \| `tracemalloc`). |
| **R-12** | **Grafana Iframe Auth, CSP & SSE Cookie** | `01` had `SameSite=lax` (risks PSL/Safari iframe cookie drops) & lacked dashboard UIDs; `02` CSP omitted `worker-src 'self' blob:` (breaks Monaco workers) and native `EventSource` cannot send `Authorization: Bearer`. | Unified `GF_SECURITY_COOKIE_SAMESITE=none` + `GF_SECURITY_COOKIE_SECURE=true`, locked 4 exact Grafana UIDs, added `worker-src 'self' blob:; font-src 'self' data:;` to `ui-dashboard` CSP, and added BFF `POST/DELETE /api/v1/auth/session` setting `HttpOnly; Secure; SameSite=Lax` `__Host-aiops_session` cookie. |
| **R-13** | **Interface, RBAC & Toolchain Parity** | `ClusterMutator`, `RepoReader`/`RepoPROpener`, `MemoryStore.RecordRCAFeedback`, and `aiops-orchestrator-sa` missed methods/verbs needed by UI flows; host runs Java 27 / Python 3.13 / Node 26 without `helm`; `kin-openapi` lacks OpenAPI 3.1 `$dynamicRef`. | Expanded interfaces & `aiops-orchestrator-sa` RBAC (`pods`, `replicasets`, `events`, `cronjobs`) in `01` §4.1/§4.6; enforced `<maven.compiler.release>21</maven.compiler.release>`, `requires-python = ">=3.12"`, OpenAPI 3.0.3/3.1.0 subset, and pure-Go zero-Helm deployment. |

---

## 5. Development Readiness Checklist (Pre-Flight)

Complete every check below **before** running Phase 1 / Phase 2 coding implementation or `cmd/bootstrap`.

### 5.1 Host Toolchains & Versions
- [ ] **Go `>= 1.26`**: `go version` (verified host: `go1.27.4 darwin/arm64` — compatible with `go 1.26` workspace directive).
- [ ] **Docker & Kubernetes CLI**: `docker version && kubectl version --client && kubectl get nodes` (confirm 3 Kind nodes `Ready`).
- [ ] **Polyglot Toolchains**:
  - `node -v && npm -v` (`>= 22`, verified `v26.14.0`)
  - `java -version && mvn -v` (Java 21+ with `<maven.compiler.release>21</maven.compiler.release>`, verified `27.0.1.1`)
  - `python3 --version && uv --version` (`>= 3.12`, verified `3.13.3`)
- [ ] **Optional Local Dev CLIs**:
  - `telepresence version` (optional — install via `brew install telepresenceio/telepresence/telepresence-oss` ONLY when running Flow 5 local live debugging; not required for bootstrap or CI/CD).
  - `golangci-lint --version` (optional — `Makefile` falls back cleanly to `go vet ./...` locally).
- [ ] **Zero-Helm Confirmation**: Confirm NO `helm` commands exist in scripts or Makefiles.

### 5.2 Docker Desktop VM RAM & Storage Allocation (CRITICAL — Resolves B-04)
- [ ] Open **Docker Desktop → Settings → Resources → Memory** and raise VM RAM from the default `7.75 GiB` to:
  - **`16 GiB`** minimum for **`--profile=lite`** (`12 GiB` absolute floor)
  - **`28–32 GiB`** recommended for **`--profile=ha`** (`24 GiB` floor)
- [ ] Verify updated VM memory inside Docker:
  ```bash
  docker info --format '{{.MemTotal}}'
  # Expected: >= 17179869184 (16 GiB) for lite, >= 25769803776 (24-32 GiB) for ha
  ```
- [ ] Confirm `kubectl get storageclass` shows default StorageClass (`standard` / `rancher.io/local-path`). Remember `AllowVolumeExpansion: false` — never under-size PVCs.

### 5.3 Configurable Domain (`/etc/hosts`) & 3-Hop TLS Trust
- [ ] Choose your base domain (`AIOPS_BASE_DOMAIN`, default `demo.test`).
- [ ] Add the single one-time `/etc/hosts` line (zero future edits when adding Repo `#2..#N`!):
  ```text
  127.0.0.1 gitea.demo.test ui.demo.test code.demo.test grafana.demo.test dev.demo.test stage.demo.test prod.demo.test
  ```
  *(Replace `demo.test` with your custom `--domain` if overriding.)*
- [ ] After Phase 2 `cmd/bootstrap`, verify:
  - `~/.docker/certs.d/gitea.<domain>/ca.crt` exists (Hop 1 Docker trust).
  - `kube-system/coredns` contains `# BEGIN AIOPS-DOMAIN` rewrite (Hop 2 pod/Kaniko DNS).
  - `cmd/bootstrap` **Registry Pull Preflight Probe** passes across all 3 Kind nodes (Hop 3 containerd `hosts.toml` + `ca.crt`).
  - *(Optional browser convenience)* Trust `ca.crt` in macOS Keychain via the exact `security add-trusted-cert` command printed by `cmd/bootstrap` so `/code` and `/grafana` iframes load with zero certificate prompts.

### 5.4 Dual-Provider LLM Readiness (`dev`: LM Studio `Qwen 4` · `stage`/`prod`: Google Gemini)
- [ ] **LM Studio (`dev`)**:
  - Load **Qwen 4** in LM Studio and start the local OpenAI-compatible server on port `1234` (enable "Serve on Local Network" / bind `0.0.0.0:1234` so in-cluster pods can reach `http://host.docker.internal:1234/v1`).
  - Verify Chat Completions endpoint responds (remember B-03 — `/v1/chat/completions`, NOT `/v1/responses`):
    ```bash
    curl -s http://localhost:1234/v1/models | head -c 300
    ```
- [ ] **Google Gemini API Key (`stage` & `prod`)**:
  - Export `GEMINI_API_KEY` in your shell prior to secret creation (NEVER commit keys to Git or `.env` files in the repo!):
    ```bash
    kubectl create namespace aiops --dry-run=client -o yaml | kubectl apply -f -
    kubectl -n aiops create secret generic aiops-llm-secrets \
      --from-literal=GEMINI_API_KEY="${GEMINI_API_KEY}" \
      --dry-run=client -o yaml | kubectl apply -f -
    ```
  - Set desired daily spend ceiling via `AIOPS_DAILY_GEMINI_USD_CAP` (default `10.00`).

### 5.5 Operator Authentication & Supply-Chain Readiness
- [ ] Create operator Bearer token Secret (`aiops/aiops-operator-auth`, randomized 32-byte token — never commit) used to sign into `ui-dashboard` (`POST /api/v1/auth/session` + `X-Operator-ID`) and external Read-Only SRE MCP (`POST /mcp`).
- [ ] Confirm Phase 2 `cmd/bootstrap` generates separate Cosign signing keypair (`gitea/cosign-priv-key` accessible ONLY to `act-runner-builder-sa`; public-only `aiops/cosign-pub-key` mounted by `adk-orchestrator`) and randomized `observability/grafana-admin-secret`.
- [ ] Confirm **zero** application code files exist prior to Phase 1 kickoff — once approved, begin executing **Phase 1 Wave 1A**!

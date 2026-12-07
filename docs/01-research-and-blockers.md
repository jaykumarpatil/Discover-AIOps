# 01 — Technical Research, Verified Dependencies, Architecture Constraints & Blockers

> **Audience**: Human Platform Architects, SREs, and Downstream Autonomous Coding Agents
> **Status**: Authoritative Planning & Engineering Specification (Phases 1–5 Production Build + Phase 6 Tier B Enterprise Contracts)
> **Companion Documents**: [02-ui-ux-spec.md](./02-ui-ux-spec.md) · [03-execution-plan.md](./03-execution-plan.md) · [README.md](./README.md)

This document establishes the verified technical foundation, real Go/polyglot dependency matrix, host/cluster runtime realities, security invariants, edge-case mitigations, canonical Go interface/API/JetStream contracts, and Phase 6 enterprise scale-out seams for the **Next-Gen Distributed AIOps Platform**.

---

## Table of Contents

1. [Executive Summary of Critical Verified Findings](#1-executive-summary-of-critical-verified-findings)
2. [Technical Requirements & Verified Dependency Matrix](#2-technical-requirements--verified-dependency-matrix)
   - [2.1 Distributed 8-Module Go Workspace & 4 Polyglot Sample Repos](#21-distributed-8-module-go-workspace--4-polyglot-sample-repos)
   - [2.2 Verified Go Dependency Matrix & API Realities](#22-verified-go-dependency-matrix--api-realities)
   - [2.3 Verified Polyglot Sample Dependencies & Build Parity](#23-verified-polyglot-sample-dependencies--build-parity)
   - [2.4 Standard Per-Folder Autonomy Contract (`README.md` + `Makefile`)](#24-standard-per-folder-autonomy-contract-readmemd--makefile)
3. [Architecture Constraints & Local/Prod Runtime Realities](#3-architecture-constraints--localprod-runtime-realities)
   - [3.1 Observed Host Environment & Docker Desktop 3-Node RAM Trap](#31-observed-host-environment--docker-desktop-3-node-ram-trap)
   - [3.2 Zero-Helm Pure-Go Deployment & Missing Host Binaries](#32-zero-helm-pure-go-deployment--missing-host-binaries)
   - [3.3 Configurable Base Domain, Self-Signed TLS CA & 3-Hop DNS/Trust](#33-configurable-base-domain-self-signed-tls-ca--3-hop-dnstrust)
   - [3.4 Infinite-Repo Gateway API Path Routing & Multi-Arch Kaniko Caching](#34-infinite-repo-gateway-api-path-routing--multi-arch-kaniko-caching)
   - [3.5 Environment-Aware Dual-Provider LLM Routing](#35-environment-aware-dual-provider-llm-routing)
   - [3.6 100% OSI Open-Source Infrastructure BOM & Cluster Portability](#36-100-osi-open-source-infrastructure-bom--cluster-portability)
4. [Blockers, Edge Cases & Structural Mitigations (Go Interface & API Specs)](#4-blockers-edge-cases--structural-mitigations-go-interface--api-specs)
   - [4.1 Five-Identity Least-Privilege RBAC & Compile-Time Isolation](#41-five-identity-least-privilege-rbac--compile-time-isolation)
   - [4.2 Non-Forgeable Corroboration Token (`guardrails.AuthorizedAction`)](#42-non-forgeable-corroboration-token-guardrailsauthorizedaction)
   - [4.3 Three-Layer `prod` Chaos Exclusion & Intra-`prod` NetworkPolicy](#43-three-layer-prod-chaos-exclusion--intra-prod-networkpolicy)
   - [4.4 Four-Boundary Secret+PII DLP & Single-DLP Log Split (Loki vs JetStream)](#44-four-boundary-secretpii-dlp--single-dlp-log-split-loki-vs-jetstream)
   - [4.5 Pre-CD Cosign Verification, Trivy Gate & DB Migration Rollback Lock](#45-pre-cd-cosign-verification-trivy-gate--db-migration-rollback-lock)
   - [4.6 Per-Target Deploy Leases, Fencing Tokens & Dual Storage Parity](#46-per-target-deploy-leases-fencing-tokens--dual-storage-parity)
   - [4.7 LLM Step, Token & Daily Spend Circuit Breakers](#47-llm-step-token--daily-spend-circuit-breakers)
   - [4.8 Blank Repo Lifecycle, Write-Only Per-Env App Secrets & `workspace-sync`](#48-blank-repo-lifecycle-write-only-per-env-app-secrets--workspace-sync)
   - [4.9 OSS Telepresence Non-Prod Enforcement & Drift Exemption](#49-oss-telepresence-non-prod-enforcement--drift-exemption)
   - [4.10 A2A Cross-Repo Contract Sync, Runtime Drift & Timeout/Retry-Storm Math](#410-a2a-cross-repo-contract-sync-runtime-drift--timeoutretry-storm-math)
   - [4.11 Unified Polyglot Runtime Profiling (`pkg/telemetry/profiler.go`)](#411-unified-polyglot-runtime-profiling-pkgtelemetryprofilergo)
   - [4.12 Canonical Shared Event, KV, HTTP API & Grafana Contracts](#412-canonical-shared-event-kv-http-api--grafana-contracts)
5. [Prioritized Improvement Areas & Phase 6 Enterprise Scale-Out (Tier B)](#5-prioritized-improvement-areas--phase-6-enterprise-scale-out-tier-b)
   - [5.1 Prioritized P0 / P1 / P2 Pre-Implementation Actions](#51-prioritized-p0--p1--p2-pre-implementation-actions)
   - [5.2 Phase 6 Tier B Enterprise Go Interface Contracts](#52-phase-6-tier-b-enterprise-go-interface-contracts)

---

## 1. Executive Summary of Critical Verified Findings

Live inspection of the local host/cluster and verification of real Go module APIs surfaced **8 high-impact engineering blockers** that deviate from initial high-level assumptions and MUST be followed by all coding agents starting in Phase 1:

| ID | Severity | Verified Reality | Mandatory Architectural Resolution |
| :--- | :---: | :--- | :--- |
| **B-01** | **P0** | `google.golang.org/adk/v2` requires **Go `1.26` (`1.26.10+`)**, NOT `go 1.25`. Host runs **`go1.27.4 darwin/arm64`**. | Pin `go 1.26` in `go.work` and all 8 `go.mod` files (with `golang:1.26-bookworm` or `1.27` builder images) while staying source-compatible with Go 1.25 idioms. |
| **B-02** | **P0** | In ADK Go v2, `google.golang.org/adk/v2/server/adka2a` is deprecated in favor of **`google.golang.org/adk/v2/server/adka2a/v2`**; A2A v1.0 (`github.com/a2aproject/a2a-go/v2`) standardizes discovery at **`/.well-known/agent-card.json`** (not `/.well-known/agent.json`). | Import `google.golang.org/adk/v2/server/adka2a/v2` + `github.com/a2aproject/a2a-go/v2/{a2a,a2aclient,a2asrv,agentcard}`. Serve AgentCard on **both** `/.well-known/agent-card.json` (canonical) and `/.well-known/agent.json` (compatibility alias). |
| **B-03** | **P0** | `google.golang.org/adk/v2/model/openaimodel` defaults to OpenAI `/v1/responses`, causing `404` against LM Studio `/v1/chat/completions`. | Explicitly configure `API: openaimodel.APIChatCompletions` with `BaseURL: "http://host.docker.internal:1234/v1"` (in-cluster) or `"http://localhost:1234/v1"` (host) for `dev` (`Qwen 4`). |
| **B-04** | **P0** | Local Docker Desktop runs a **3-node Kind-backed K8s v1.37.0 cluster** (`desktop-control-plane`, `desktop-worker`, `desktop-worker2`) sharing **ONE LinuxKit VM (~7.75 GiB RAM)**. K8s misreports `3 × 7.75 GiB = 23.25 GiB` allocatable, risking silent LinuxKit OOM-kills. | Allocate **16 GiB** to Docker Desktop VM for `--profile=lite` and **24–32 GiB** for `--profile=ha` (out of 64 GB observed / 128 GB target host RAM, preserving unified memory for LM Studio `Qwen 4`). |
| **B-05** | **P0** | In `go.opentelemetry.io/otel/sdk/trace`, `ReadOnlySpan` is immutable — attributes **cannot** be mutated inside `SpanProcessor.OnEnd`. | Implement `RedactingSpanExporter` (and `RedactingSpanProcessor` delegating to it) wrapping each span in a `redactedSpan` struct embedding `sdktrace.ReadOnlySpan` and scrubbing `Attributes()`, `Events()`, and `Status()`. |
| **B-06** | **P0** | `cosign.VerifyImageSignatures` defaults to public Rekor transparency logs (`rekor.sigstore.dev`) and system root CAs, which **reject** self-hosted Gitea images signed with local `cosign-pub-key` over self-signed TLS. | Pass `IgnoreTlog: true`, `SigVerifier` loaded from mounted `cosign-pub-key` Secret, and `RegistryClientOpts: []ociremote.Option{ociremote.WithRemoteOptions(remote.WithTransport(customCATransport))}`. |
| **B-07** | **P0** | Containerd (`v2.3.4`) on multi-node Kind workers pulls images using **node DNS & `/etc/containerd/certs.d`**, NOT cluster CoreDNS or host `/etc/hosts`. | Pair CoreDNS `rewrite` (for pods/Kaniko) with documented containerd `hosts.toml` + `ca.crt` trust setup across all 3 Kind nodes (validated by `cmd/bootstrap` preflight image pull check). |
| **B-08** | **P1** | `kin-openapi` (backing `oasdiff`) does not resolve OpenAPI 3.1 `$dynamicRef`/`$dynamicAnchor` or `components.pathItems`. Host lacks `helm`, `cosign`, `telepresence`, `golangci-lint` and runs Java 27 / Python 3.13 / Node 26. | Enforce an **OpenAPI 3.0.3 / 3.1.0 Compatible Subset**; deploy 100% via pure Go `client-go` (zero Helm); set `<maven.compiler.release>21</maven.compiler.release>` and `requires-python = ">=3.12"` for clean host-vs-container parity. |

---

## 2. Technical Requirements & Verified Dependency Matrix

### 2.1 Distributed 8-Module Go Workspace & 4 Polyglot Sample Repos

The platform is **strictly distributed** — not a monolith. Local development links all 8 Go modules via root `go.work`, while CI/CD builds, versions, scans, signs, and deploys each service and sample microservice independently.

```mermaid
flowchart LR
    subgraph SharedPkgs["Shared Go Libraries (pkg/*)"]
        Tel["pkg/telemetry"]
        Evt["pkg/events"]
        Git["pkg/gitea-adapter"]
        K8s["pkg/k8s-deployer"]
    end

    subgraph ControlPlane["Scalable Control-Plane Services (services/*)"]
        Orch["services/adk-orchestrator (HPA 2..10)"]
        Sync["services/a2a-sync-agent (HPA 2..10)"]
        Inc["services/incident-engine (HPA 2..20)"]
        UI["services/ui-dashboard (HPA 2..10)"]
    end

    subgraph Samples["4 Independent Polyglot Sample Repos (samples/*)"]
        GoSvc["go-gateway-svc (Go :8080)"]
        NodeSvc["node-orders-svc (Node 22/Fastify :3001)"]
        JavaSvc["java-inventory-svc (Java 21/Spring 3 :8081)"]
        PySvc["python-ml-risk-svc (Python 3.12/FastAPI :8000)"]
    end

    Orch --> Tel & Evt & Git & K8s
    Sync --> Tel & Evt & Git
    Inc --> Tel & Evt & Git & K8s
    UI --> Tel & Evt

    GoSvc -->|"REST + traceparent"| NodeSvc
    GoSvc -->|"REST + traceparent"| JavaSvc
    NodeSvc -->|"REST + traceparent"| JavaSvc
    NodeSvc -->|"REST + traceparent"| PySvc
```

#### Module & Scaling Inventory

| Component Folder | Type | Runtime / Port | Allowed Imports / RBAC Boundary | HPA Range (`--profile=ha`) |
| :--- | :--- | :--- | :--- | :---: |
| `pkg/telemetry` | Go Module | Library | Pure Go (`otel`, `prometheus`, `dlp`, `prober`, `profiler`) | N/A |
| `pkg/events` | Go Module | Library | Pure Go (`nats.go/jetstream`, `pkg/telemetry` DLP) | N/A |
| `pkg/gitea-adapter` | Go Module | Library | Pure Go (`code.gitea.io/sdk/gitea`); exports `RepoReader` & `RepoPROpener` | N/A |
| `pkg/k8s-deployer` | Go Module | Library | Pure Go (`client-go`, `gateway-api`); exports `ClusterReader` & `ClusterMutator` | N/A |
| `services/adk-orchestrator` | Microservice | Go (`:8080` API/A2A, `:9090` metrics) | All 4 `pkg/*`; **only** service allowed to import `ClusterMutator` | `2..10` |
| `services/a2a-sync-agent` | Microservice | Go (`:8082` A2A, `:9090` metrics) | `telemetry`, `events`, `gitea-adapter` (`RepoReader`+`RepoPROpener`); **zero K8s imports** | `2..10` |
| `services/incident-engine` | Microservice | Go (`:8083` A2A, `:9090` metrics) | `telemetry`, `events`, `ClusterReader` **only**, `RepoReader` **only**; **zero `os/exec`** | `2..20` |
| `services/ui-dashboard` | Microservice | Go + Web Assets (`:8084`) | `telemetry`, `events` (read-only KV/SSE) + HTTP reverse proxy; **zero K8s/Gitea imports** | `2..10` |
| `samples/go-gateway-svc` | Sample Repo | Go 1.26 (`net/http`, `:8080`, admin `:6060`) | Independent repo; calls `node-orders-svc` & `java-inventory-svc` | `2..6` |
| `samples/node-orders-svc` | Sample Repo | Node 22 / TS (`Fastify`, `:3001`, admin `:3002`) | Independent repo; calls `java-inventory-svc` & `python-ml-risk-svc` | `2..6` |
| `samples/java-inventory-svc` | Sample Repo | Java 21 (`Spring Boot 3`, `:8081`, actuator `:8082`) | Independent repo; leaf provider | `2..6` |
| `samples/python-ml-risk-svc` | Sample Repo | Python 3.12 (`FastAPI`/`uvicorn`, `:8000`, admin `:8001`) | Independent repo; leaf provider | `2..6` |
| `deploy/observability` | Infra Bundle | YAML + Grafana JSON provisioning | Jaeger, OTel Collector, VictoriaMetrics, `kube-state-metrics`, Loki, Grafana OSS | N/A |
| `deploy/storage` | Infra Bundle | YAML + StatefulSets | PostgreSQL 17 + `pgvector` (HA) & NATS JetStream (`lite` 1-node / `ha` 3-node Raft) | N/A |

#### Go Workspace Version Resolution (`go.work`)
- **Critical Finding**: Initial plans targeted `go 1.25`, whereas verified `google.golang.org/adk/v2` specifies `go 1.26` (`1.26.10+`) in its upstream `go.mod`. Because Go workspaces enforce `go.work` directive `>=` the highest member `go.mod` directive, `go.work` and all 8 modules MUST declare `go 1.26` (compatible with host `go1.27.4` and Docker builder `golang:1.26-bookworm` / `golang:1.27-bookworm`).
- Every Go service builds with `CGO_ENABLED=0 GOOS=linux GOARCH=$(TARGETARCH)` into `gcr.io/distroless/static-debian12:nonroot` (multi-arch `linux/arm64` + `linux/amd64`).

---

### 2.2 Verified Go Dependency Matrix & API Realities

Coding agents MUST use these exact verified import paths and observe the documented API constraints.

| Domain | Verified Module & Exact Import Paths | Verified API Surface & Mandatory Coding-Agent Notes |
| :--- | :--- | :--- |
| **Google ADK Go v2** | `google.golang.org/adk/v2`<br>• `.../agent`<br>• `.../agent/llmagent`<br>• `.../model`<br>• `.../model/gemini`<br>• `.../model/openaimodel`<br>• `.../tool`<br>• **`.../server/adka2a/v2`**<br>• `google.golang.org/genai` | • Requires **Go `1.26+`** (`1.26.10+`).<br>• **Deprecation trap**: Do NOT import `.../server/adka2a`; use **`google.golang.org/adk/v2/server/adka2a/v2`** (`adka2a.NewExecutor`, `adka2a.BuildAgentSkills`, `adka2a.EventToMessage`).<br>• Core `model.LLM` interface: `Name() string` and `GenerateContent(ctx context.Context, req *model.LLMRequest, stream bool) iter.Seq2[*model.LLMResponse, error]`.<br>• **LM Studio trap**: `openaimodel.NewModel(ctx, "qwen-4", &openaimodel.ClientConfig{API: openaimodel.APIChatCompletions, BaseURL: ..., APIKey: "lm-studio"})` — MUST set `API: openaimodel.APIChatCompletions` because `/v1/responses` is default and unsupported by LM Studio.<br>• Wrap every `model.LLM` inside `DLPBudgetedLLM` (Boundary #4 DLP + turn/cost breaker). |
| **A2A Protocol SDK v2** | `github.com/a2aproject/a2a-go/v2`<br>• `.../a2a`<br>• `.../a2aclient`<br>• `.../a2asrv`<br>• `.../agentcard`<br>• `.../a2acrypto` | • Server wiring: `executor := adka2a.NewExecutor(...)` → `handler := a2asrv.NewHandler(executor)` → `a2asrv.NewJSONRPCHandler(handler)`.<br>• Client wiring: `card, err := agentcard.DefaultResolver.Resolve(ctx, baseURL)` → `client, err := a2aclient.NewFromCard(ctx, card, opts...)` → `client.SendMessage(ctx, &a2a.SendMessageRequest{Message: a2a.NewMessage(a2a.MessageRoleUser, a2a.NewTextPart(...))})`.<br>• **Discovery path trap**: A2A v1.0 standardizes **`/.well-known/agent-card.json`**. Mount `AgentCard` JSON at **both** `/.well-known/agent-card.json` and `/.well-known/agent.json` for full compatibility.<br>• Inject W3C `traceparent` + internal service `Authorization: Bearer` via custom `http.RoundTripper` passed through `a2aclient.FactoryOption`. |
| **Gitea Go SDK** | `code.gitea.io/sdk/gitea` | • `gitea.NewClient(url, gitea.SetToken(tok), gitea.SetHTTPClient(customCAClient))` — **MUST** pass custom `http.Client` trusting `aiops-root-ca`, otherwise TLS handshake fails against `https://gitea.<domain>`.<br>• Verified methods: `CreateRepo(gitea.CreateRepoOption)`, `CreateRepoHook` / `DeleteRepoHook`, `ListRepoPullRequests`, `CreatePullRequest`, `MergePullRequest(owner, repo, idx, gitea.MergePullRequestOption{Style: gitea.MergeStyleSquash\|MergeStyleMerge\|MergeStyleRebase})`, `GetContents`, `CreateFile`, `UpdateFile`, `CreateBranch`, `CreateStatus` (used to block breaking PRs via `aiops/sync-train` commit status).<br>• For revert & cherry-pick: use Gitea REST API commit/file operations (zero local `git` CLI / zero `os/exec` inside control-plane services!). |
| **NATS & JetStream** | `github.com/nats-io/nats.go`<br>• `github.com/nats-io/nats.go/jetstream` | • Use the **modern** `jetstream` package (`js, err := jetstream.New(nc)`), NOT legacy `nc.JetStream()`.<br>• Streams: `js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{...})`.<br>• Scaled workers (`incident-engine` HPA `2..20`, `a2a-sync-agent` HPA `2..10`): durable pull consumers via `js.CreateOrUpdateConsumer(ctx, stream, jetstream.ConsumerConfig{Durable: ..., AckPolicy: jetstream.AckExplicitPolicy, AckWait: 30*time.Second, MaxDeliver: 5, MaxAckPending: 64})` + `cons.Consume(...)`. Pull consumers natively load-balance across N replicas without QueueGroup push bottlenecks!<br>• Atomic leases/CAS: `kv, err := js.CreateOrUpdateKeyValue(...)`; `rev, err := kv.Create(ctx, key, val)` and `kv.Update(ctx, key, val, expectedRev)` (returns `jetstream.ErrKeyExists` / wrong last sequence on contention).<br>• Live UI hydration: `kv.Keys(ctx)` snapshot followed by `kv.Watch(ctx, ">")` streaming updates. |
| **Kubernetes & Gateway API** | `k8s.io/client-go`<br>`k8s.io/api`<br>`k8s.io/apimachinery`<br>`sigs.k8s.io/gateway-api`<br>• `.../apis/v1`<br>• `.../pkg/client/clientset/versioned`<br>• `.../pkg/client/clientset/versioned/fake` | • Cluster runs **K8s `v1.37.0`**; pin `k8s.io/client-go` v0.32+ (compatible across K8s API skew for `apps/v1`, `core/v1`, `autoscaling/v2`, `policy/v1`, `networking.k8s.io/v1`, `rbac.authorization.k8s.io/v1`, `batch/v1`).<br>• Gateway API typed client: `gwclient.NewForConfig(cfg)` (`sigs.k8s.io/gateway-api/pkg/client/clientset/versioned`). Unit tests use `.../versioned/fake` + `k8s.io/client-go/kubernetes/fake`.<br>• `HTTPRoute` uses `PathMatchPathPrefix` (`/<repo>`), `HTTPRouteFilterURLRewrite` with `PrefixMatchHTTPPathModifier` (`ReplacePrefixMatch: "/"`), and weighted `HTTPBackendRef` (`Weight: ptr(90)` / `ptr(10)`).<br>• **Gateway API rule**: `URLRewrite` and `RequestRedirect` are mutually exclusive in the same rule; place TLS Secret in the `Gateway`'s own namespace (`traefik`) and set `allowedRoutes.namespaces.from: All` to avoid cross-namespace `ReferenceGrant` failures. |
| **SQLite (Lite Driver)** | `modernc.org/sqlite` (via `database/sql`) | • 100% pure Go — compiles with **`CGO_ENABLED=0`** across `darwin/arm64`, `linux/arm64`, `linux/amd64`.<br>• **FTS5 is built in by default** (no build tags needed).<br>• Mandatory DSN pragmas: `file:<path>?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)`.<br>• **Concurrency rule**: Set `writeDB.SetMaxOpenConns(1)` for writes (eliminates `SQLITE_BUSY`), optionally paired with a separate `readDB` pool (`?_pragma=query_only(ON)`) for concurrent reads.<br>• Atomic hot backups: `VACUUM INTO '/backup/aiops-<ts>.db'` (safe while WAL writers are active). |
| **PostgreSQL 17 + `pgvector` (HA Driver)** | `github.com/jackc/pgx/v5`<br>• `.../pgxpool`<br>`github.com/pgvector/pgvector-go`<br>• `.../pgx` (aliased `pgxvector`) | • Register vector types on **every** pooled connection via `poolCfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error { return pgxvector.RegisterTypes(ctx, conn) }`.<br>• Bootstrap schema runs `CREATE EXTENSION IF NOT EXISTS vector;` before creating `HNSW` cosine index (`USING hnsw (embedding vector_cosine_ops)`).<br>• Hybrid RAG parity with SQLite: combine `tsvector`/`ts_rank_cd` BM25 + `embedding <=> $1` cosine distance via Reciprocal Rank Fusion (`k = 60`).<br>• Advisory lock fallback: `pg_try_advisory_lock(hashtext(leaseKey))`. |
| **OpenTelemetry Go** | `go.opentelemetry.io/otel`<br>• `.../sdk/trace`<br>• `.../exporters/otlp/otlptrace/otlptracegrpc`<br>• `.../propagation` | • **Immutability trap**: `sdktrace.ReadOnlySpan` cannot be mutated inside `SpanProcessor.OnEnd`. Wrap the exporter via `RedactingSpanExporter` returning a `redactedSpan` decorator that overrides `Attributes()`, `Events()`, and `Status()` through `pkg/telemetry/dlp.go`.<br>• Propagator: `otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))`.<br>• Cross-trace causality: pass `trace.WithLinks(trace.Link{SpanContext: deploySpanCtx})` when creating Incident Trace `T2` (linking to Deploy Trace `T1`) and Rollback Trace `T3` (linking to `T2`). |
| **Cosign & OCI Registry Verification** | `github.com/sigstore/cosign/v2/pkg/cosign` *(or `v3/pkg/cosign`)*<br>`github.com/sigstore/cosign/v2/pkg/signature`<br>`github.com/google/go-containerregistry/pkg/name`<br>`github.com/google/go-containerregistry/pkg/v1/remote` | • Signature: `cosign.VerifyImageSignatures(ctx, ref, co) ([]oci.Signature, bool, error)` and `cosign.VerifyImageAttestations(ctx, ref, co)` (for Trivy `CRITICAL == 0` attestation).<br>• **Private-registry trap**: MUST set `IgnoreTlog: true` in `*cosign.CheckOpts` (local Gitea keys do not log to public Rekor), load `SigVerifier` from mounted `cosign-pub-key` Secret (`signature.LoadPublicKeyRaw`), and inject custom CA TLS transport + Gitea registry credentials (`authn.FromConfig` / `imagePullSecret`) into `co.RegistryClientOpts`.<br>• Reject mutable tags (`:latest`, `:main`) in `prod` — require immutable `@sha256:<64-hex>` digest references (`name.NewDigest`). |
| **OpenAPI Diff & Runtime Schema Drift** | `github.com/oasdiff/oasdiff`<br>• `.../checker`<br>• `.../diff`<br>• `.../load`<br>`github.com/getkin/kin-openapi`<br>• `.../openapi3`<br>• `.../openapi3filter`<br>• `.../routers/gorillamux` | • Breaking-change check pattern:<br>  1. `diffCfg := diff.NewConfig().WithCheckBreaking()` *(NEVER `&diff.Config{}` — nil internal maps panic!)*<br>  2. `diffRes, opsSources, err := diff.GetPathsDiff(diffCfg, []*load.SpecInfo{base}, []*load.SpecInfo{rev})`<br>  3. `errs := checker.CheckBackwardCompatibility(checker.GetDefaultChecks(), diffRes, opsSources)`<br>• **OpenAPI 3.1 subset rule**: `kin-openapi` does NOT resolve `$dynamicRef`/`$dynamicAnchor` and drops `components.pathItems`. All repo `openapi.yaml` contracts MUST stick to the OpenAPI 3.0.3 / 3.1.0 compatible subset (standard `paths` + `components.schemas`).<br>• Runtime drift validator uses `openapi3filter.ValidateResponse` asynchronously in `dev`/`stage` (non-blocking, sampled/bounded buffer) incrementing `aiops_contract_violations_total`. |

---

### 2.3 Verified Polyglot Sample Dependencies & Build Parity

All 4 sample repositories under `samples/*` are **independent Git repositories** pushed separately to Gitea (`admin/<repo>`), each with its own dependency manifest, multi-arch `Dockerfile`, `openapi.yaml`, `.aiops.yaml`, `.gitea/workflows/ci.yaml`, and `k8s/{dev,stage,prod}/` manifests.

| Sample Repo | Container Base Image | Observed Host Toolchain Delta & Parity Rule | Core Libraries (HTTP, OTel, Metrics, Validation, Profiling) |
| :--- | :--- | :--- | :--- |
| **`samples/go-gateway-svc`** | Build: `golang:1.26-bookworm`<br>Run: `gcr.io/distroless/static-debian12:nonroot` | Host `go1.27.4` → pin `go 1.26` in `go.mod`. `CGO_ENABLED=0`. | `net/http` (`:8080`), internal admin `:6060` (`/debug/pprof`), `go.opentelemetry.io/otel` + `otelhttp`, `prometheus/client_golang`, `kin-openapi/openapi3filter` (`dev`/`stage` non-blocking validator). |
| **`samples/node-orders-svc`** | Build/Run: `node:22-alpine` (multi-stage, non-root `node` UID 1000) | Host `node v26.14.0` → set `"engines": {"node": ">=22.0.0"}` and avoid Node 26-only APIs; `npm ci` + `vitest` + `eslint`. | `fastify` (`:3001`), internal admin `:3002` (`/debug/heap` via `node:v8` + bounded `inspector`), `@opentelemetry/sdk-node` + `@opentelemetry/auto-instrumentations-node`, `prom-client`, `ajv` / `openapi-response-validator` (`dev`/`stage`). |
| **`samples/java-inventory-svc`** | Build: `maven:3.9-eclipse-temurin-21`<br>Run: `eclipse-temurin:21-jre-alpine` | Host `java 27.0.1.1` + `mvn` → **MUST** set `<maven.compiler.release>21</maven.compiler.release>` in `pom.xml` so host `mvn test`/`mvn package` compiles Java 21 bytecode cleanly! | `Spring Boot 3.4+` (`:8081`), `spring-boot-starter-actuator` bound to internal `management.server.port=8082` (`/actuator/prometheus`, `/actuator/threaddump`), `micrometer-registry-prometheus`, OTel Java Agent / `opentelemetry-spring-boot-starter`, Atlassian `swagger-request-validator` (`dev`/`stage`). |
| **`samples/python-ml-risk-svc`** | Build/Run: `python:3.12-slim` (with `uv` static binary copy, non-root UID 1000) | Host `Python 3.13.3` + `uv` → set `requires-python = ">=3.12"` in `pyproject.toml`; `pytest` + `ruff`. | `fastapi` + `uvicorn` (`:8000`), internal admin `:8001` (`/debug/memory` via stdlib `tracemalloc` + `gc`), `opentelemetry-distro` + `opentelemetry-instrumentation-fastapi` + `opentelemetry-instrumentation-httpx`, `prometheus-client`, `openapi-core` (`dev`/`stage`). |

**Universal Endpoint Contract Across All 4 Polyglot Samples**:
- Public App Port: `/livez` (200 JSON), `/readyz` (200/503 checking downstream reachability where applicable), `/metrics` (Prometheus text format — or `/actuator/prometheus` scraped by VictoriaMetrics via pod annotations), business routes declared in `openapi.yaml`, and `/chaos/{500,latency,oom,crash}` **ONLY registered when `APP_ENV != "prod"`**.
- Cluster-Internal Admin Port (NEVER routed via Traefik `HTTPRoute`): language-native profiler snapshot endpoint (`/debug/pprof`, `/debug/heap`, `/actuator/threaddump`, `/debug/memory`), restricted via `NetworkPolicy` to `aiops` (`incident-engine`) and `observability` namespaces only.

---

### 2.4 Standard Per-Folder Autonomy Contract (`README.md` + `Makefile`)

Every directory under `pkg/*`, `services/*`, `samples/*`, and `deploy/*` is an autonomous unit implementing:
1. **`README.md`**: Purpose, architecture diagram/summary, local quickstart, env vars, endpoints/interfaces, and test instructions.
2. **`Makefile`** with deterministic targets:
   - `make help` — prints documented target list
   - `make build` — compiles native artifact (`go build`, `npm run build`, `mvn package -DskipTests`, `uv build`)
   - `make test` — runs unit tests with race detection/coverage (`go test -race -cover ./...`, `npm test` via `vitest`, `mvn test`, `uv run pytest`)
   - `make lint` — runs static analysis (`golangci-lint run` if installed, else clean fallback `go vet ./...`; `npm run lint`; `mvn checkstyle:check`; `uv run ruff check .`)
   - `make contract-check` *(all `services/*` and `samples/*`)* — validates `.aiops.yaml` schema, `openapi.yaml` OpenAPI subset validity, and Consumer-Driven Contract Tests (CDCT)
   - `make docker` — builds multi-arch (`linux/arm64,linux/amd64`) OCI image tagged with `$(IMAGE_REPO):$(GIT_SHA)`
   - `make clean` — deletes build outputs without touching source or configs
3. Root `Makefile` is strictly a thin orchestrator looping `$(MAKE) -C <dir> <target>` over all 14 component folders.

---

## 3. Architecture Constraints & Local/Prod Runtime Realities

### 3.1 Observed Host Environment & Docker Desktop 3-Node RAM Trap

Direct inspection of the target workstation revealed exact runtime conditions that coding agents and platform operators MUST respect:

| Host / Cluster Attribute | Observed Value | Engineering Implication |
| :--- | :--- | :--- |
| **OS & CPU Arch** | macOS (`darwin/arm64`, 16 vCPUs exposed to Docker VM) | All local containers MUST publish `linux/arm64` images (plus `linux/amd64` for cloud/Linux parity). Never hardcode `amd64`-only base images! |
| **Host Physical RAM** | `64 GB` observed (`68,719,476,736 B`); target workstation `128 GB` | Ample capacity for LM Studio (`Qwen 4`) + HA K8s **once Docker Desktop VM memory cap is raised**. |
| **Docker Desktop VM RAM** | **`7.75 GiB` (`8,318,640,128 B`) currently allocated** | **CRITICAL BLOCKER (B-04)**: Far too small for full platform + observability + 4 polyglot services + Kaniko! Must increase before Phase 2 bootstrap. |
| **Kubernetes Topology** | **3-node Kind-backed Docker Desktop cluster** (`desktop-control-plane`, `desktop-worker`, `desktop-worker2`), K8s **`v1.37.0`**, kernel `7.0.14-linuxkit (arm64)`, `containerd://2.3.4` | **Memory Double-Counting Trap**: Each of the 3 Kind node containers reports `Allocatable: 8,123,672 Ki` (`~7.75 GiB`), making K8s think the cluster has `23.25 GiB` total when all 3 share **1** LinuxKit VM! Setting pod `requests`/`limits` and `ResourceQuota` is mandatory to prevent LinuxKit OOM-kills. Positive upside: 3 real nodes validate `TopologySpreadConstraints`, `PDBs`, and 3-node Raft NATS JetStream authentically! |
| **StorageClass** | `standard` (default) & `hostpath` — both `rancher.io/local-path`, `ReclaimPolicy: Delete`, `VolumeBindingMode: WaitForFirstConsumer`, **`AllowVolumeExpansion: false`** | PVCs **cannot be expanded online** after creation. Size PVCs correctly on Day 1 (e.g., Postgres `10Gi`, Gitea `10Gi`, NATS `5Gi`, Loki `10Gi`, VictoriaMetrics `10Gi`, SQLite `2Gi`, Backup `5Gi`) and use `ReadWriteOnce` (`RWO`) only. |
| **CoreDNS** | `kube-dns.kube-system:53,9153`, `prometheus :9153` and `reload` plugin **already enabled** | VictoriaMetrics can scrape CoreDNS `:9153/metrics` immediately without editing the metrics directive; ConfigMap `rewrite` patches hot-reload automatically. |

#### Exact Docker Desktop Memory Allocation Guidance

| Deployment Profile | Target Stack Running Simultaneously | Sum of Pod Requests / Burst Peak | Required Docker Desktop VM RAM | Remaining Host RAM for macOS + LM Studio `Qwen 4` |
| :--- | :--- | :---: | :---: | :---: |
| **`--profile=lite`** | SQLite WAL, 1-node NATS, 1 replica × 4 control-plane services, 4 polyglot samples (1 replica/env in `dev`+`stage`+`prod` or active envs), Gitea + `act_runner`, Traefik, `openvscode-server`, Observability (OTel, Jaeger, VM, Loki, Grafana), 1 concurrent Kaniko Job | `~6.5 GiB` steady / `~11 GiB` peak | **16 GiB** *(12 GiB absolute floor)* | `48 GiB` (64 GB host) / `112 GiB` (128 GB host) |
| **`--profile=ha`** | PostgreSQL 17 + `pgvector` (HA StatefulSet), 3-node Raft NATS JetStream, HPA `2..N` replicas across all 4 control-plane services, 4 polyglot samples (multi-replica + PDBs), full Observability, up to 3 concurrent Kaniko Jobs (Java/Node/Go train) | `~14 GiB` steady / `~22 GiB` peak | **28–32 GiB** *(24 GiB floor)* | `32–36 GiB` (64 GB host) / `96–100 GiB` (128 GB host) |

> **Apple Silicon Unified Memory Note**: macOS caps GPU/Metal wired memory at ~75% of physical RAM (`sysctl iogpu.wired_limit_mb`). Keeping Docker Desktop VM at `16 GiB` (`lite`) or `28–32 GiB` (`ha`) guarantees LM Studio can keep `Qwen 4` weights fully resident in Metal unified memory without swap thrashing.

---

### 3.2 Zero-Helm Pure-Go Deployment & Missing Host Binaries

Observed host CLI audit:
- **Present**: `go` (`1.27.4`), `kubectl` (`v1.36.1`, Kustomize `v5.8.1`), `docker` (`29.10.1`), `make`, `node` (`v26.14.0`), `npm`, `java` (`27.0.1.1`), `mvn`, `python3` (`3.13.3`), `uv`.
- **Absent**: `helm`, `cosign`, `telepresence`, `golangci-lint`.

**Mandatory Design Rules**:
1. **Zero `helm` Dependency**: Neither `cmd/bootstrap`, `pkg/k8s-deployer`, nor any `Makefile` may invoke the `helm` binary. All platform infrastructure (Traefik v3 + Gateway API CRDs, NATS JetStream, PostgreSQL + `pgvector`, Gitea, `act_runner`, `openvscode-server`, Telepresence Traffic Manager, VictoriaMetrics, Jaeger, OTel Collector, Loki, Grafana OSS) MUST be rendered and applied purely via **`pkg/k8s-deployer`** (`k8s.io/client-go` Server-Side Apply / idempotent upsert) or plain `deploy/**/*.yaml` manifests (`kubectl apply`).
2. **In-Process Cosign Verification**: `adk-orchestrator` verifies Cosign signatures using the Go SDK (`github.com/sigstore/cosign/v2/pkg/cosign`), requiring zero `cosign` binary on the host or inside distroless containers. Inside CI (`act_runner` / Kaniko workflow), `cosign` runs via an official pinned OCI container image (`ghcr.io/sigstore/cosign/cosign:v2.4.1`) or CI step container.
3. **Telepresence CLI**: Optional host prerequisite strictly for Flow 5 local debugging (`brew install telepresenceio/telepresence/telepresence-oss`). Platform bootstrap, CI/CD, and automated tests MUST pass without host `telepresence` installed.
4. **Lint Fallback**: Go component `Makefile`s check `command -v golangci-lint` and fall back cleanly to `go vet ./...` when absent (while CI runs pinned `golangci-lint`).

---

### 3.3 Configurable Base Domain, Self-Signed TLS CA & 3-Hop DNS/Trust

Zero domains may be hardcoded anywhere in Go code, YAML templates, Traefik routes, CSP headers, Grafana config, or UI JavaScript. Every component reads **`AIOPS_BASE_DOMAIN`** (populated via `cmd/bootstrap --domain=<domain>`, default **`demo.test`**).

#### Dynamic Host Map

| Service | Dynamic URL | Namespace | TLS Secret / Routing |
| :--- | :--- | :---: | :--- |
| **Gitea Git + OCI Registry** | `https://gitea.<domain>` | `gitea` | `aiops-wildcard-tls` (in `traefik` ns) |
| **Dark Mode Control UI** | `https://ui.<domain>` | `aiops` | `aiops-wildcard-tls` (proxies `/api/*`, `/mcp`, `/webhooks/*`) |
| **Dark Mode VS Code** | `https://code.<domain>` | `aiops` | `aiops-wildcard-tls` + CSP `frame-ancestors 'self' https://ui.<domain>` |
| **Grafana OSS (4 Dashboards)** | `https://grafana.<domain>` | `observability` | `aiops-wildcard-tls` + CSP `frame-ancestors 'self' https://ui.<domain>` |
| **Infinite-Repo Workloads** | `https://{dev,stage,prod}.<domain>/<repo>/` | `dev` / `stage` / `prod` | `aiops-wildcard-tls` (`PathPrefix: /<repo>` + `URLRewrite: /`) |

#### Self-Signed Root CA & Rotation (`--rotate-certs`)
`pkg/k8s-deployer/tls_ca.go` generates:
1. **AIOps Root CA** (ECDSA P-256, 10-year validity, stored in `aiops/aiops-root-ca` Secret + public-cert-only ConfigMap `aiops-root-ca-pub` mirrored to `gitea`, `dev`, `stage`, `prod`, `observability`, `aiops`).
2. **Multi-SAN Leaf Certificate** (ECDSA P-256, 365-day validity; SANs: `*.<domain>`, `gitea.<domain>`, `ui.<domain>`, `code.<domain>`, `grafana.<domain>`, `dev.<domain>`, `stage.<domain>`, `prod.<domain>`, plus `*.dev.<domain>`, `*.stage.<domain>`, `*.prod.<domain>`). Stored in `traefik/aiops-wildcard-tls` (`kubernetes.io/tls`).
3. **`cmd/bootstrap --rotate-certs`**: Re-issues the leaf certificate (or full CA with `--rotate-ca`), updates `traefik/aiops-wildcard-tls` & `~/.docker/certs.d/gitea.<domain>/ca.crt`, and triggers zero-downtime Traefik TLS reload. `pkg/telemetry/prober.go` exports `aiops_tls_cert_expiry_days` to alert at `< 30` days.

#### Exact 3-Hop DNS & TLS Trust Architecture

```mermaid
flowchart TD
    subgraph Hop1["Hop 1: macOS Host (Browser, Docker CLI, Telepresence)"]
        Hosts["/etc/hosts: 127.0.0.1 gitea/ui/code/grafana/dev/stage/prod.<domain>"]
        DockerCert["~/.docker/certs.d/gitea.<domain>/ca.crt"]
    end

    subgraph Hop2["Hop 2: In-Cluster Pods (Kaniko, act_runner, ADK, Prober)"]
        CoreDNS["kube-system/coredns rewrite regex -> traefik.traefik.svc.cluster.local"]
        PodCA["Mounted aiops-root-ca-pub ConfigMap (SSL_CERT_FILE + Kaniko --registry-certificate)"]
    end

    subgraph Hop3["Hop 3: Kubelet / containerd on All 3 Kind Nodes"]
        NodeTrust["/etc/containerd/certs.d/gitea.<domain>/hosts.toml + ca.crt (all 3 nodes)"]
        PullSecret["Per-ns imagePullSecret gitea-regcred (dev/stage/prod/aiops)"]
    end

    Hop1 -->|"HTTPS :443 LoadBalancer"| Traefik["Traefik v3 Gateway (traefik ns)"]
    Hop2 -->|"ClusterIP HTTPS :443"| Traefik
    Hop3 -->|"TLS Image Pull"| Traefik
    Traefik --> GiteaReg["Gitea OCI Registry (gitea ns)"]
```

- **Hop 1 (macOS Host)**: `cmd/bootstrap` prints and verifies the single `/etc/hosts` entry (`127.0.0.1 gitea.<domain> ui.<domain> code.<domain> grafana.<domain> dev.<domain> stage.<domain> prod.<domain>`) and exports `ca.crt` to `~/.docker/certs.d/gitea.<domain>/ca.crt`. Never mutates macOS Keychain silently — prints the optional `security add-trusted-cert` command for browser trust.
- **Hop 2 (In-Cluster Pods & Kaniko)**: `pkg/k8s-deployer` idempotently patches `kube-system/coredns` `Corefile` inside `# BEGIN AIOPS-DOMAIN` / `# END AIOPS-DOMAIN` markers:
  ```corefile
  rewrite name regex (gitea|ui|code|grafana|dev|stage|prod)\.<escaped-domain> traefik.traefik.svc.cluster.local
  ```
  Every control-plane pod, `act_runner`, and Kaniko Job mounts `aiops-root-ca-pub` (`SSL_CERT_FILE=/etc/ssl/aiops/ca.crt` for Go/Python, `NODE_EXTRA_CA_CERTS` for Node, `--registry-certificate gitea.<domain>=/kaniko/ssl/certs/ca.crt` for Kaniko).
- **Hop 3 (Kubelet / containerd Node Image Pulls — Critical Multi-Node Kind Reality)**: On our 3-node Docker Desktop Kind cluster (`containerd://2.3.4`), Kubelet pulls images via node containerd, which ignores CoreDNS. `cmd/bootstrap` MUST:
  1. Generate a ready-to-apply `hosts.toml` + `ca.crt` bundle mapping `https://gitea.<domain>` to Traefik's cluster/host gateway endpoint with `ca = "/etc/containerd/certs.d/gitea.<domain>/ca.crt"`.
  2. Run a deterministic **Registry Pull Preflight Probe** (schedules a tiny test Pod referencing `gitea.<domain>/aiops-cache/preflight:latest`) and if node containerd fails DNS or TLS verification, emit the exact sanctioned `make trust-registry` instructions for Kind/Colima/k3s/Linux nodes rather than failing cryptically mid-Phase 2!

---

### 3.4 Infinite-Repo Gateway API Path Routing & Multi-Arch Kaniko Caching

#### Infinite-Repo Routing (`https://{dev,stage,prod}.<domain>/<repo>/`)
Adding Repository `#2..#N` requires **zero `/etc/hosts` edits** and **zero TLS certificate regeneration**. Each deployed repo receives a namespace-local CNCF Gateway API `HTTPRoute` (`gateway.networking.k8s.io/v1`):

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: route-go-gateway-svc
  namespace: prod
  labels:
    aiops.io/owner: admin
    aiops.io/repo: go-gateway-svc
    aiops.io/env: prod
spec:
  parentRefs:
    - name: aiops-gateway
      namespace: traefik
  hostnames:
    - "prod.demo.test" # dynamically rendered from AIOPS_BASE_DOMAIN
  rules:
    - matches:
        - path:
            type: PathPrefix
            value: /go-gateway-svc
      filters:
        - type: URLRewrite
          urlRewrite:
            path:
              type: ReplacePrefixMatch
              replacePrefixMatch: /
      backendRefs:
        - name: go-gateway-svc-stable
          port: 80
          weight: 90
        - name: go-gateway-svc-canary
          port: 80
          weight: 10
```

- **Path Rewrite Gotcha**: Services returning hypermedia links or OpenAPI docs MUST use relative URLs (never hardcoded root `/api/...` redirects) so `ReplacePrefixMatch: /` works cleanly under `/<repo>/`.
- **Traefik v3 Setup**: Enable `--providers.kubernetesgateway=true`, `--providers.kubernetesgateway.experimentalchannel=false`, and deploy Gateway API `v1.2+` Standard Install CRDs via `pkg/k8s-deployer`.

#### Multi-Arch Builds & Kaniko Registry Layer Caching
- Every CI pipeline runs inside an ephemeral Kaniko Kubernetes Job in `gitea` namespace under `act-runner-builder-sa` (zero Docker socket mount, zero privileged DinD!).
- Mandatory Kaniko flags:
  - `--cache=true`
  - `--cache-repo=gitea.<domain>/aiops-cache/kaniko`
  - `--cache-ttl=168h`
  - `--registry-certificate=gitea.<domain>=/kaniko/ssl/certs/ca.crt`
  - `--digest-file=/workspace/image-digest.txt` (emits exact `@sha256:...` digest passed to Cosign signing & Trivy/Syft attestation!)
- **Multi-Arch Build Reality**: Native Kaniko builds one architecture per executor invocation. To support both local Apple Silicon (`linux/arm64`) and cloud Linux (`linux/amd64`):
  - Local dev CI (`act_runner` on `arm64` Mac): builds `linux/arm64` natively in 10–25s using Kaniko Registry Cache; optional `--multi-arch` CI matrix spawns `linux/arm64` + `linux/amd64` Kaniko Jobs (or `docker buildx build --platform linux/arm64,linux/amd64` in `make docker`) and stitches an OCI image index via `crane index append` before Cosign signing the index digest.

---

### 3.5 Environment-Aware Dual-Provider LLM Routing

| Target Environment | LLM Provider | Model | Transport & Credential Source | Fail-Closed Guardrail |
| :--- | :--- | :--- | :--- | :--- |
| **`dev`** | Local **LM Studio** | **Qwen 4** | `google.golang.org/adk/v2/model/openaimodel` with **`API: openaimodel.APIChatCompletions`**, `BaseURL: ${LMSTUDIO_BASE_URL}` (`http://host.docker.internal:1234/v1` in-cluster, `http://localhost:1234/v1` host) | No external API spend; if LM Studio unreachable, returns deterministic `ErrLLMUnavailable` (never leaks dev telemetry to Gemini unless explicitly overridden via `/evals` benchmark mode). |
| **`stage`** | **Google Gemini API** | `gemini-2.5-pro` / `gemini-2.5-flash` | `google.golang.org/adk/v2/model/gemini` + `GEMINI_API_KEY` mounted from K8s Secret `aiops/aiops-llm-secrets` | **NEVER silently falls back to LM Studio** — missing/invalid `GEMINI_API_KEY` fails closed with actionable alert. |
| **`prod`** | **Google Gemini API** | `gemini-2.5-pro` | `google.golang.org/adk/v2/model/gemini` + `GEMINI_API_KEY` mounted from K8s Secret `aiops/aiops-llm-secrets` | **Hard fail-closed** on missing key, DLP error, or `daily_gemini_usd_cap` breach; deterministic SLO/prober alerting continues unaffected even if LLM is offline. |

- **Benchmark Mode (`/evals`)**: The Chaos Eval Harness explicitly invokes both providers side-by-side against identical `dev`/`stage` chaos fixtures to score RCA Accuracy %, MTTD, MTTR, False-Positive Rate, and Token/USD cost.

---

### 3.6 100% OSI Open-Source Infrastructure BOM & Cluster Portability

Every infrastructure component is 100% OSI-approved open source (no proprietary SaaS, no BSL/SSPL traps):
- **Alerts**: Generic Signed Webhook (HMAC-SHA256 `X-AIOps-Signature-256` header, exponential backoff, zero extra alertmanager pods).
- **Observability**: OpenTelemetry Collector Contrib (Apache 2.0, with `spanmetrics` connector + `transform` DLP + `tail_sampling`), Jaeger v2 (Apache 2.0, `/api/dependencies`), VictoriaMetrics single-node (Apache 2.0), `kube-state-metrics` (Apache 2.0), Grafana Loki single-binary (AGPLv3), Grafana OSS (AGPLv3), CoreDNS `:9153` (Apache 2.0).
- **Platform**: Gitea (MIT), `act_runner` (MIT), Kaniko (Apache 2.0), Trivy (Apache 2.0), Syft (Apache 2.0), Cosign (Apache 2.0), NATS JetStream (Apache 2.0), PostgreSQL 17 + `pgvector` (PostgreSQL License), `modernc.org/sqlite` (BSD-3), Traefik v3 (MIT), CNCF Gateway API (Apache 2.0), OSS Telepresence (Apache 2.0), `openvscode-server` (MIT), Monaco Editor (MIT).
- **Phase 6**: OpenBao (MPL-2.0), External Secrets Operator (Apache 2.0), Temporal (MIT), Kyverno (Apache 2.0), Keycloak (Apache 2.0), Cilium Hubble / OTel Beyla / Grafana Pyroscope / Tetragon (Apache 2.0 / AGPLv3).
- **Portability**: Zero Docker-Desktop-only APIs inside manifests (`storageClassName` configurable via `AIOPS_STORAGE_CLASS`, default empty → cluster default; `host.docker.internal` configurable via `LMSTUDIO_BASE_URL`). Runs identically on **Docker Desktop**, **Colima**, **Kind**, **k3s**, and **production Linux Kubernetes**.

---

## 4. Blockers, Edge Cases & Structural Mitigations (Go Interface & API Specs)

### 4.1 Five-Identity Least-Privilege RBAC & Compile-Time Isolation

#### Kubernetes ServiceAccount & RBAC Matrix

| # | ServiceAccount (Namespace) | Allowed K8s RBAC Scope | Explicitly Forbidden |
| :---: | :--- | :--- | :--- |
| **1** | `aiops-orchestrator-sa` (`aiops`) | Namespace-scoped Roles in `dev`, `stage`, `prod`, `aiops`: `deployments`, `services`, `configmaps`, `secrets` (write-only app secrets `app-secrets-*` & unmounted `app-secrets-*-pending-*` HITL staging secrets), `httproutes`, `networkpolicies`, `horizontalpodautoscalers`, `poddisruptionbudgets`, `pods`, `pods/log`, `replicasets`, `events` (`get/list/watch`); plus `batch/v1` `cronjobs` in `aiops` ns (atomic backup CronJob) | **NO `cluster-admin`** at runtime (only one-time host `cmd/bootstrap` uses operator kubeconfig); cannot touch `kube-system` or `gitea` signing keys (`cosign-priv-key` stays in `gitea` ns only; `adk-orchestrator` mounts **public** `cosign-pub-key` only!). |
| **2** | `aiops-incident-engine-sa` (`aiops`) | **STRICTLY READ-ONLY** (`get`, `list`, `watch`) on `pods`, `pods/log`, `events`, `deployments`, `replicasets`, `services`, `httproutes`, `horizontalpodautoscalers` in `dev`/`stage`/`prod`/`aiops` | ZERO `create`, `update`, `patch`, `delete` verbs anywhere; ZERO `secrets` read access! |
| **3** | `aiops-a2a-sync-sa` (`aiops`) | **ZERO Kubernetes API permissions** (`automountServiceAccountToken: false`) | Cannot connect to K8s API server at all; holds only scoped Gitea `RepoReader`+`RepoPROpener` token. |
| **4** | `aiops-ui-dashboard-sa` (`aiops`) | **ZERO Kubernetes API permissions** (`automountServiceAccountToken: false`) | Cannot connect to K8s API server or Gitea directly; stateless NATS KV/SSE reader + `/api/*` proxy to `adk-orchestrator`. |
| **5** | `act-runner-builder-sa` (`gitea`) | Namespace-scoped Role in `gitea` **ONLY**: `jobs`, `pods`, `pods/log` (to spawn & monitor ephemeral Kaniko Jobs) + read `cosign-priv-key` in `gitea` ns | ZERO access to `dev`, `stage`, `prod`, `aiops`, or `observability` namespaces! |
| *6* | `aiops-code-sa` (`aiops`, `openvscode-server` + `workspace-sync`) | **ZERO Kubernetes API permissions** (`automountServiceAccountToken: false`) | Holds only developer-scoped Gitea PAT; never sees K8s tokens or cluster secrets. |
| *7* | `telepresence-traffic-manager-sa` (`ambassador` / `aiops`) | Namespace-scoped Roles **ONLY** in `dev`, `stage`, `aiops` | **ZERO RBAC in `prod`** (plus `prod` pods stamped `telepresence.getambassador.io/inject-traffic-agent: disabled`). |

#### Compile-Time Interface Splits (Exact Go Contracts)

**`pkg/k8s-deployer` (`reader.go` vs `mutator.go`)**:
```go
package k8sdeployer

import (
	"context"
	"io"
)

// ClusterReader is strictly read-only. Imported by incident-engine and adk-orchestrator.
type ClusterReader interface {
	ListPods(ctx context.Context, env, owner, repo string) ([]PodSummary, error)
	StreamPodLogs(ctx context.Context, env, pod, container string, opts LogOptions) (io.ReadCloser, error)
	GetDeploymentState(ctx context.Context, env, owner, repo string) (*DeploymentState, error)
	GetHTTPRoute(ctx context.Context, env, owner, repo string) (*RouteState, error)
	ListEvents(ctx context.Context, env, owner, repo string) ([]K8sEvent, error)
	DetectDrift(ctx context.Context, env, owner, repo string, gitManifests []byte) (*DriftReport, error)
	ListActiveIntercepts(ctx context.Context, env string) ([]TelepresenceIntercept, error)
}

// ClusterMutator holds all write/mutation capabilities. ONLY adk-orchestrator may import this interface.
type ClusterMutator interface {
	ClusterReader
	ApplyWorkload(ctx context.Context, req ApplyWorkloadRequest) (*ApplyResult, error)
	SetCanaryWeights(ctx context.Context, env, owner, repo string, stableWeight, canaryWeight int32, fencingToken uint64) error
	AbortCanary(ctx context.Context, env, owner, repo, canaryID string, fencingToken uint64) error
	RollbackDeployment(ctx context.Context, req VerifiedRollbackRequest) (*RollbackResult, error)
	ScaleDeployment(ctx context.Context, env, owner, repo string, replicas int32, expectedResourceVersion string) error
	ReconcileDrift(ctx context.Context, env, owner, repo, expectedResourceVersion string) error
	UpsertAppSecrets(ctx context.Context, env, owner, repo string, kv map[string][]byte) ([]SecretFingerprint, error)
	DeleteAppSecret(ctx context.Context, env, owner, repo, key string) error
	StagePendingProdSecret(ctx context.Context, owner, repo, approvalID string, kv map[string][]byte) ([]SecretFingerprint, error)
	CommitPendingProdSecret(ctx context.Context, owner, repo, approvalID string) ([]SecretFingerprint, error)
	CleanupPendingProdSecret(ctx context.Context, owner, repo, approvalID string) error
	ListAppSecretFingerprints(ctx context.Context, env, owner, repo string) ([]SecretFingerprint, error)
	UpsertAppConfig(ctx context.Context, env, owner, repo string, data map[string]string) error
	GetAppConfig(ctx context.Context, env, owner, repo string) (map[string]string, error)
	SyncContractNetworkPolicy(ctx context.Context, env string, graph []ServiceEdge) error
	DeleteRepoWorkloads(ctx context.Context, env, owner, repo string) error
}
```

**`pkg/gitea-adapter` (`reader.go` vs `pr_opener.go`)**:
```go
package giteaadapter

import "context"

// RepoReader is strictly read-only. Imported by incident-engine, a2a-sync-agent, and adk-orchestrator.
type RepoReader interface {
	DiscoverRepos(ctx context.Context) ([]RepoMetadata, error)
	GetFileContents(ctx context.Context, owner, repo, ref, path string) ([]byte, error)
	ListCommits(ctx context.Context, owner, repo, branch string, limit int) ([]CommitSummary, error)
	GetCommitDiff(ctx context.Context, owner, repo, baseSHA, headSHA string) (*CommitDiff, error)
	ListPullRequests(ctx context.Context, owner, repo, state string) ([]PullRequestSummary, error)
	GetPullRequestDiff(ctx context.Context, owner, repo string, prIndex int64) (string, error)
	GetCommitChecks(ctx context.Context, owner, repo, sha string) (*CheckSummary, error)
}

// RepoPROpener performs Git/PR mutations strictly via Gitea HTTP API (zero os/exec git CLI).
type RepoPROpener interface {
	RepoReader
	CreateBlankRepo(ctx context.Context, req CreateRepoRequest) (*RepoMetadata, error)
	EnsureWebhook(ctx context.Context, owner, repo, callbackURL, hmacSecret string) (int64, error)
	DeleteWebhook(ctx context.Context, owner, repo string, hookID int64) error
	OpenFixPR(ctx context.Context, req OpenPRRequest) (*PullRequestSummary, error)
	MergePullRequest(ctx context.Context, req MergePRRequest) (*MergeResult, error)
	ClosePullRequest(ctx context.Context, owner, repo string, prIndex int64, comment string) error
	ReviewPullRequest(ctx context.Context, req ReviewPRRequest) error
	OpenRevertPR(ctx context.Context, owner, repo, sha, reason string) (*PullRequestSummary, error)
	CherryPickToBranch(ctx context.Context, owner, repo, sha, targetBranch string) (*PullRequestSummary, error)
	CreateTag(ctx context.Context, owner, repo, tagName, sha, message string) error
	SetCommitStatus(ctx context.Context, owner, repo, sha, contextName, state, description string) error
}
```

#### AST Isolation Verification (`isolation_test.go`)
Every service MUST ship a `go test` AST test (`go/parser` + `go/ast` scanning every `.go` file under the service tree) failing CI immediately if:
1. `services/incident-engine` references `ClusterMutator`, `RepoPROpener`, `os/exec`, or `k8s.io/client-go` mutation helpers.
2. `services/a2a-sync-agent` imports `pkg/k8s-deployer`, `k8s.io/client-go`, `sigs.k8s.io/gateway-api`, or `os/exec`.
3. `services/ui-dashboard` imports `pkg/k8s-deployer`, `pkg/gitea-adapter`, `k8s.io/client-go`, or `os/exec`.
4. `services/adk-orchestrator/internal/agents` imports `os/exec` or calls `ClusterMutator.RollbackDeployment` without a `guardrails.AuthorizedAction`.

---

### 4.2 Non-Forgeable Corroboration Token (`guardrails.AuthorizedAction`)

An LLM hallucinating an incident MUST NEVER be able to trigger an uncorroborated rollback or mutate `prod` without an authenticated human approval.

```go
package guardrails

import (
	"context"
	"time"
)

// AuthorizedAction is structurally non-forgeable outside package guardrails:
// all fields are unexported and zero-value tokens are rejected by ClusterMutator.
type AuthorizedAction struct {
	id              string
	env             string
	owner           string
	repo            string
	targetRevision  string
	fencingToken    uint64
	operatorID      string // empty only for autonomous dev/stage actions
	corroboratedBy  string // "k8s_crashloop" | "vm_slo_burn" | "synthetic_down" | "hitl_approved"
	issuedAt        time.Time
	expiresAt       time.Time
	resourceVersion string
}

func (a AuthorizedAction) Valid() bool {
	return a.id != "" && !a.expiresAt.IsZero() && time.Now().UTC().Before(a.expiresAt)
}

type CorroborationEvidence struct {
	Env                string
	Owner              string
	Repo               string
	TargetRevision     string
	K8sCrashLoopCount  int
	SLOBurnRate5m      float64 // fast burn >= 14.4x
	SyntheticProbeDown bool
	TouchesMigrations  bool
	ResourceVersion    string
}

type HITLApproval struct {
	ApprovalID      string
	OperatorID      string // verified X-Operator-ID paired with valid Bearer token
	ApprovedAt      time.Time
	ExpiresAt       time.Time // max 15m TTL
	ResourceVersion string    // must match live K8s Deployment resourceVersion
}
```

**Hard Minting Invariants**:
1. **`prod` Never Mints Autonomous Tokens**: If `evidence.Env == "prod"`, `MintAutonomousRollback(...)` unconditionally returns `ErrProdRequiresHITL`. Only `MintHITLAction(ctx, approval, evidence)` can produce a `prod` token after verifying Bearer auth, non-empty `X-Operator-ID`, `now < approval.ExpiresAt` (`<= 15m` TTL), and live K8s `resourceVersion == approval.ResourceVersion` (preventing stale-state TOCTOU clicks!).
2. **DB Migration Lock**: If `evidence.TouchesMigrations == true`, `MintAutonomousRollback` returns `ErrMigrationRequiresHITL` even in `stage`!
3. **Hard Signal Corroboration**: Autonomous `dev`/`stage` rollbacks require at least one deterministic non-LLM signal (`K8sCrashLoopCount > 0 || SLOBurnRate5m >= 14.4 || SyntheticProbeDown`).
4. **Cooldown & Flip-Flop Circuit Breaker**: Per-`(env, owner, repo)` `10m` rollback cooldown AND revision-history check blocking oscillation (`v2 → v1 → v2 → v1` trips circuit breaker and escalates to human).

---

### 4.3 Three-Layer `prod` Chaos Exclusion & Intra-`prod` NetworkPolicy

| Layer | Enforcement Point | Exact Technical Control |
| :---: | :--- | :--- |
| **Layer 1 (API & UI)** | `services/adk-orchestrator` + `services/ui-dashboard` | `POST /api/v1/chaos/{env}/{owner}/{repo}` checks `if env == "prod"` first and returns **`HTTP 403 Forbidden`** with canonical error code **`CHAOS_FORBIDDEN_IN_PROD`** (`{"error":{"code":"CHAOS_FORBIDDEN_IN_PROD","message":"Chaos fault injection is prohibited in prod","details":{"env":"prod"},"retryable":false,"trace_id":"..."}}`). `/prod` UI never mounts chaos components. |
| **Layer 2 (Application Router)** | All 4 `samples/*` (`Go`, `Node`, `Java`, `Python`) | Startup checks `APP_ENV`. When `APP_ENV == "prod"`, `/chaos/*` handlers are **never registered** on the HTTP mux/router (returns `404` naturally; zero runtime feature-flag toggle). |
| **Layer 3 (Kubernetes `NetworkPolicy`)** | `pkg/k8s-deployer/networkpolicy.go` | Default-deny ingress `NetworkPolicy` in `prod` namespace, plus auto-synthesized allow rules ONLY from: (a) `traefik` namespace pods on public app port, (b) `observability` namespace pods on metrics port, (c) `aiops` (`incident-engine`) on internal profiler port, and (d) **contract-verified intra-`prod` polyglot edges** generated from `.aiops.yaml` `dependencies[]` (`go-gateway-svc → node-orders-svc, java-inventory-svc`; `node-orders-svc → java-inventory-svc, python-ml-risk-svc`). Cross-namespace calls from `dev`/`stage` into `prod` are kernel-dropped. |

---

### 4.4 Four-Boundary Secret+PII DLP & Single-DLP Log Split (Loki vs JetStream)

#### `pkg/telemetry/dlp.go` Pattern & Rule Engine
Mandatory redaction rules (compiled once at startup, tested against adversarial corpora with zero catastrophic regex backtracking — Go RE2 linear-time guarantee!):
- **Secrets** → replaced with **`[REDACTED:SECRET]`**: `Bearer <jwt/tok>`, `Authorization:` headers, Gitea/GitHub PATs (`ghp_`, `glpat-`, 40-char hex Gitea tokens in auth headers/URLs), Google Gemini keys (`AIza[0-9A-Za-z\-_]{35}`), OpenAI keys (`sk-[A-Za-z0-9\-_]{20,}`), AWS Access/Secret keys (`AKIA[0-9A-Z]{16}`), PEM blocks (`-----BEGIN .* PRIVATE KEY-----...-----END .* PRIVATE KEY-----`), `kubeconfig` `client-key-data`/`token:`, URL embedded credentials (`https://user:pass@host`).
- **PII** → canonical typed tokens matching `ui-dashboard` highlighter regex `\[REDACTED:(SECRET|PII)(?::[A-Z_]+)?\]`: Email addresses (**`[REDACTED:PII:EMAIL]`**), Luhn-checksum-validated credit card PANs (**`[REDACTED:PII:PAN]`** — Luhn check prevents false-positive redaction of commit SHAs/timestamps!), US SSNs (`\b\d{3}-\d{2}-\d{4}\b` → **`[REDACTED:PII:SSN]`**), and configurable custom rules.
- **Metrics Counter**: Every redaction increments `aiops_dlp_redactions_total{boundary,category}` exposed on `/metrics` and surfaced in `/reports` Security & Supply-Chain report.

#### Exact 4 Enforcement Boundaries
1. **Boundary 1 (Pod Log Ingestion)**: `pkg/k8s-deployer/informer_watcher.go` scrubs every raw container log line through `dlp.Scrub(line)` **before** any downstream sink sees it (backed by OTel Collector `transform` processor as defense-in-depth).
2. **Boundary 2 (Event Bus Publisher)**: `pkg/events` publisher middleware runs `dlp.ScrubJSON(payload)` on every JetStream publish (`AIOPS_LOGS`, `AIOPS_EVENTS`, `AIOPS_INCIDENTS`).
3. **Boundary 3 (OTel Tracing Pipeline)**: `pkg/telemetry/RedactingSpanExporter` wraps the OTLP gRPC exporter, cloning every `sdktrace.ReadOnlySpan` into a `redactedSpan` decorator that scrubs `Attributes()`, `Events()` (name + attributes + exception stacktrace), and `Status().Description`.
4. **Boundary 4 (LLM Prompt Middleware)**: `DLPBudgetedLLM` wraps `model.LLM.GenerateContent` across both `openaimodel` (`dev`) and `gemini` (`stage`/`prod`), scrubbing every user/system/tool message part **before** HTTP serialization so no secret or PII ever leaves the cluster to Gemini (or hits LM Studio logs).

#### Single-DLP Log Split (Zero Duplication Waste)

```mermaid
flowchart LR
    Pods["Pod stdout/stderr (dev/stage/prod/aiops)"] --> Scrubber["Single DLP Scrubber (dlp.go + OTel transform)"]
    Scrubber -->|"Indexed Historical Store (7-30d)"| Loki["Grafana Loki (LogQL + trace_id -> Jaeger)"]
    Scrubber -->|"Hot Ring Buffer (1-6h, MaxBytes capped)"| NATS["NATS JetStream AIOPS_LOGS"]
    NATS -->|"SSE Fanout"| UI["ui-dashboard /repos/:o/:r/logs"]
    NATS -->|"Pull Consumer (HPA 2..20)"| Inc["incident-engine Tier-1 Watcher"]
    Loki --> Grafana["Grafana OSS Log Explorer Dashboard"]
```

- **Cardinality Guardrail**: Loki stream labels are strictly bounded to `{env, owner, repo, pod, container, level}` — **NEVER** put `trace_id`, `request_id`, or `commit_sha` in Loki labels! Emit `trace_id` inside structured JSON log lines and extract it via Grafana Loki **Derived Fields** (`"trace_id":"([a-f0-9]{32})"`) to link straight to Jaeger.

---

### 4.5 Pre-CD Cosign Verification, Trivy Gate & DB Migration Rollback Lock

#### Pre-CD Supply-Chain Gate (`services/adk-orchestrator/internal/guardrails/verify_image.go`)
Before `adk-orchestrator` invokes `ClusterMutator.ApplyWorkload` in **`prod`** (and advisory-logged in `stage`):
1. **Digest Pinning**: Resolve/require immutable `gitea.<domain>/<owner>/<repo>@sha256:<digest>` (reject bare mutable tags).
2. **Cosign Signature Verification**: Call `cosign.VerifyImageSignatures(ctx, digestRef, &cosign.CheckOpts{SigVerifier: pubKeyVerifier, IgnoreTlog: true, RegistryClientOpts: customCAAndAuthOpts})`. Zero valid signatures → hard block (`HTTP 422 Unprocessable Entity`, canonical code **`COSIGN_VERIFY_FAILED`**).
3. **Trivy Attestation Gate**: Verify attached Trivy vulnerability attestation (or signed CI scan metadata in Gitea/OCI) asserting **`CRITICAL == 0`**. Any critical CVE → hard block (`HTTP 422 Unprocessable Entity`, canonical code **`TRIVY_CRITICAL_BLOCK`**).

#### DB Migration Rollback Lock
- `.aiops.yaml` declares optional `migrations.paths` (default `["migrations/*.sql", "db/migrate/*"]`) and `rollback_policy: "safe" | "hitl_required" | "forward_only"`.
- On every candidate deploy commit range (`prev_sha..target_sha`), `adk-orchestrator` inspects changed file paths via `RepoReader.GetCommitDiff`.
- If any changed file matches `migrations.paths` OR `rollback_policy != "safe"`, the deployment record is stamped `non_auto_rollbackable = true`:
  - Autonomous rollback is **disabled** even in `stage`.
  - Drag-and-Drop Rollback/Promote Drawer displays a red warning banner (`DB Schema Migration Detected — Point-in-Time Code Rollback May Break Schema Compatibility`) and requires explicit authenticated HITL confirmation (`"confirm_migration_risk": true` in `promote`/`rollback`/`approve` payloads; omitting it returns `HTTP 409 Conflict`, code **`MIGRATION_CONFIRM_REQUIRED`**).

---

### 4.6 Per-Target Deploy Leases, Fencing Tokens & Dual Storage Parity

#### Atomic Deploy Lease & Fencing Token Contract
Prevents race conditions when a Git webhook, a user Prompt-to-Change, an A2A Sync Train, and a Drag-and-Drop action target the same `(env, owner, repo)` simultaneously:

```go
package events

import (
	"context"
	"time"
)

type Lease struct {
	Key          string    `json:"key"`           // "lease.<env>.<owner>.<repo>" or "train.<sync_train_id>"
	HolderID     string    `json:"holder_id"`     // "<pod_name>:<run_id>"
	FencingToken uint64    `json:"fencing_token"` // strictly monotonic JetStream KV revision or DB sequence
	AcquiredAt   time.Time `json:"acquired_at"`
	ExpiresAt    time.Time `json:"expires_at"`    // TTL 120s, renewed via heartbeat every 30s
}

type LeaseManager interface {
	Acquire(ctx context.Context, key, holderID string, ttl time.Duration) (*Lease, error)
	Renew(ctx context.Context, lease *Lease, ttl time.Duration) (*Lease, error)
	Release(ctx context.Context, lease *Lease) error
	Supersede(ctx context.Context, key, newHolderID, reason string, ttl time.Duration) (*Lease, error)
}
```

- **Execution Rule**: `adk-orchestrator` passes `lease.FencingToken` into `k8s-deployer` (`SetCanaryWeights`, `ApplyWorkload`), which stamps annotation `aiops.io/fencing-token: "<N>"` on the target `HTTPRoute`/`Deployment` and refuses any mutation where incoming `fencingToken < currentAnnotationToken` (eliminates zombie-leader split-brain during pod restarts/HPA scaling!).
- **Dual Backend**: Primary implementation uses NATS JetStream KV bucket **`aiops_leases`** with `kv.Create` / `kv.Update(..., expectedRevision)` where JetStream's Raft-replicated revision serves directly as the monotonic fencing token; Postgres `deploy_leases` table (`UNIQUE(lease_key)` + `BIGSERIAL fencing_token` + `pg_try_advisory_lock`) / SQLite `deploy_leases` provides persistent audit/checkpoint parity.

#### Dual Storage Interface (`store.Store` & `store.MemoryStore`)
Both `STORE_DRIVER=postgres` (`--profile=ha`, PostgreSQL 17 + `pgvector` via `pgxpool`) and `STORE_DRIVER=sqlite` (`--profile=lite` & unit tests, `modernc.org/sqlite` WAL + FTS5) MUST pass an identical Go contract test suite (`store_parity_test.go`):

```go
package store

import "context"

type Store interface {
	// Managed Repos & Lifecycle
	UpsertRepo(ctx context.Context, r ManagedRepo) error
	GetRepo(ctx context.Context, owner, repo string) (*ManagedRepo, error)
	ListRepos(ctx context.Context) ([]ManagedRepo, error)
	UpdateRepoState(ctx context.Context, owner, repo string, state RepoState) error

	// Checkpointed Rollouts & A2A Sync Trains
	SaveRolloutCheckpoint(ctx context.Context, cp RolloutCheckpoint) error
	GetActiveRollout(ctx context.Context, env, owner, repo string) (*RolloutCheckpoint, error)
	SaveSyncTrain(ctx context.Context, train SyncTrain) error
	GetSyncTrain(ctx context.Context, trainID string) (*SyncTrain, error)

	// HITL Approvals & Immutable Audit Trail
	CreatePendingApproval(ctx context.Context, a PendingApproval) error
	ConsumeApproval(ctx context.Context, approvalID, operatorID, liveRV string) (*PendingApproval, error)
	AppendAuditLog(ctx context.Context, entry AuditEntry) error

	// Incidents, Spend Tracking & Eval Runs
	UpsertIncident(ctx context.Context, inc Incident) error
	ListIncidents(ctx context.Context, filter IncidentFilter) ([]Incident, error)
	RecordLLMSpend(ctx context.Context, rec LLMSpendRecord) error
	GetDailySpendUSD(ctx context.Context, provider, yyyyMMDD string) (float64, error)
	SaveEvalRun(ctx context.Context, run EvalRun) error

	Close() error
}

// MemoryStore provides Hybrid BM25 + Vector Cosine RRF RAG over runbooks & postmortems.
// SQLite: FTS5 + Float32 cosine in Go. Postgres: tsvector + pgvector HNSW (<=>).
type MemoryStore interface {
	IndexDocument(ctx context.Context, doc MemoryDocument, embedding []float32) error
	HybridSearch(ctx context.Context, query string, queryEmbedding []float32, topK int) ([]MemoryHit, error)
	RecordRCAFeedback(ctx context.Context, incidentID string, accurate bool, actualRootService, correctionNote, operatorID string) error
}
```

---

### 4.7 LLM Step, Token & Daily Spend Circuit Breakers

Implemented in `services/adk-orchestrator/internal/agents/budget.go` (and shared via `DLPBudgetedLLM` in `incident-engine` and `a2a-sync-agent`):
- **`max_tool_calls`**: Hard cap `8` per agent invocation (prevents infinite tool-retry loops).
- **`max_llm_turns`**: Hard cap `6` turns per invocation.
- **`max_tool_output_bytes`**: `4096` bytes (`~1,000` tokens) per tool response — deterministic middle-truncation preserves stacktrace head & tail while bounding context explosion.
- **`daily_gemini_usd_cap`**: Configurable via `AIOPS_DAILY_GEMINI_USD_CAP` (default `$10.00/day`). Checked atomically before every Gemini call via `store.GetDailySpendUSD`; breaching the cap cleanly halts Gemini invocations, emits a Generic Webhook alert (`budget_cap_reached`), and escalates open incidents directly to humans without crashing the control plane.

---

### 4.8 Blank Repo Lifecycle, Write-Only Per-Env App Secrets & `workspace-sync`

#### Blank Repo Lifecycle State Machine

```mermaid
stateDiagram-v2
    [*] --> blank: "POST /api/v1/repos/create (blank_minimal or blank_empty)"
    [*] --> configured: "POST /api/v1/repos (Add Existing Repo with .aiops.yaml)"
    blank --> configured: "First commit with .aiops.yaml + k8s/ manifests pushed or scaffolded"
    configured --> active: "First successful CI build + deployment to dev/stage/prod"
    active --> detached: "DELETE /api/v1/repos/:o/:r?teardown=false (Soft Detach default)"
    active --> deleting: "DELETE /api/v1/repos/:o/:r?teardown=true (dev/stage now, prod via HITL)"
    blank --> detached: "Remove unused blank repo"
    configured --> detached: "Remove before first deploy"
    detached --> active: "Re-onboard existing repo"
    deleting --> [*]
```

| State | SLO / Prober / Drift Watchers | UI Rendering | `workspace-sync` Action |
| :--- | :--- | :--- | :--- |
| **`blank`** | **PAUSED** (zero false alerts!) | Badge `Blank Repo` + CTA *"Open in VS Code"* or *"Prompt to Scaffold"* | Clones repo into `/home/workspace/<owner>/<repo>` (works immediately for `blank_minimal` because initial `README.md` establishes `HEAD` on `main`; `blank_empty` runs `git init` + `git remote add origin`). |
| **`configured`** | **PAUSED** until first workload deploys | Badge `Configured` + CI/Starter PR status | Keeps origin fetched cleanly. |
| **`active`** | **ACTIVE** across deployed envs | Full cards on `/dev`, `/stage`, `/prod`, `/pipeline`, `/logs`, `/grafana` | Periodic safe `git fetch --all` (never overwrites dirty working tree!). |
| **`detached`** | **STOPPED** (webhook deleted, live K8s pods untouched) | Hidden from active env views; shown in archived/discoverable list | Leaves developer local edits intact; stops polling. |

#### Write-Only Per-Env App Secrets (`app-secrets-<repo>`) & Per-Env Config (`app-config-<repo>`)
- **Write**: `PUT /api/v1/repos/{owner}/{repo}/envs/{env}/secrets` accepts `{"secrets": {"DB_URL": "...", "API_KEY": "..."}, "reason": "..."}`. `DELETE /api/v1/repos/{owner}/{repo}/envs/{env}/secrets/{key}` removes a single key. Non-secret runtime config uses `GET/PUT /api/v1/repos/{owner}/{repo}/envs/{env}/config` backed by K8s `ConfigMap` `app-config-<repo>`.
- **Storage (`dev`/`stage`)**: Written strictly to K8s Secret `app-secrets-<repo>` in target namespace via `ClusterMutator.UpsertAppSecrets`, mounted via `envFrom: [{secretRef: {name: app-secrets-<repo>, optional: true}}]` on the Deployment. **NEVER** persisted to SQLite, Postgres, JetStream, pod memory caches, logs, or OTel spans!
- **Stateless-HA `prod` HITL Secret Staging (Critical Security/HA Invariant)**: Because `adk-orchestrator` scales horizontally (`HPA 2..10`), a pending `prod` secret write (`HTTP 202 Accepted`, `status: "hitl_pending"`, 15m TTL) MUST NOT be held in pod RAM or written into Postgres/SQLite/JetStream. Instead, `adk-orchestrator` stages values in an **unmounted** Kubernetes Secret **`app-secrets-<repo>-pending-<approval_id>`** in `prod` (stamped with `aiops.io/expires-at` for background TTL GC on reject/expiry), storing ONLY key names + `sha256_prefix` in DB/KV `PendingApproval`. Upon HITL approval, any `adk-orchestrator` replica atomically commits the staged Secret into `app-secrets-<repo>` and immediately deletes the pending Secret.
- **Read**: `GET /api/v1/repos/{owner}/{repo}/envs/{env}/secrets` returns ONLY key metadata & fingerprints:
  ```json
  {
    "env": "stage",
    "secret_name": "app-secrets-node-orders-svc",
    "items": [
      {
        "key": "STRIPE_WEBHOOK_SECRET",
        "sha256_prefix": "sha256:9f86d081",
        "updated_at": "2026-12-07T20:00:00Z",
        "updated_by": "jay"
      }
    ]
  }
  ```
  Raw secret values are **structurally unreadable** through the UI or API.

#### `workspace-sync` Sidecar for `openvscode-server`
- Runs in the same Pod as `openvscode-server` (`aiops` ns, `aiops-code-sa`, zero K8s RBAC) mounting shared PVC `/home/workspace`.
- Consumes JetStream **`aiops.events.repos.>`** events from the **`AIOPS_EVENTS`** stream (`aiops.events.repos.created`, `aiops.events.repos.added`, `aiops.events.repos.removed`), reconciles `/home/workspace/<owner>/<repo>`, and publishes sync status to KV bucket **`aiops_workspace_sync`**:
  - On `repo.created` / `repo.added`: clones with scoped Gitea PAT using `GIT_SSL_CAINFO=/etc/ssl/aiops/ca.crt`.
  - **Dirty-Tree Protection**: Before any sync/fetch, checks `git status --porcelain`. Only runs `git fetch --prune`; **NEVER** runs `git reset --hard`, `git checkout -- .`, or `git clean` so developer edits in Dark Mode VS Code are never lost!

---

### 4.9 OSS Telepresence Non-Prod Enforcement & Drift Exemption

1. **Non-Prod RBAC Wall**: Traffic Manager is deployed by `pkg/k8s-deployer` with namespace-scoped Roles ONLY in `dev`, `stage`, and `aiops` (zero `ClusterRole` granting workload mutation in `prod`).
2. **Pod-Level `prod` Rejection**: Every `prod` Deployment template automatically stamps annotation `telepresence.getambassador.io/inject-traffic-agent: "disabled"`. Any `telepresence intercept <svc> -n prod` fails immediately at the Kubernetes API layer.
3. **Drift-Detector Exemption (`pkg/k8s-deployer/informer_watcher.go`)**: When comparing live K8s `Deployment`/`Pod` specs in `dev`/`stage` against Git manifests, `DetectDrift` explicitly strips:
   - Container named `traffic-agent`
   - Volumes prefixed `traffic-` / `tel-`
   - Annotations prefixed `telepresence.getambassador.io/`
   - Intercept-rewritten Service targetPort mappings when an active intercept exists
4. **Live UI Visibility**: Informer watches `traffic-agent` containers / Telepresence intercept status and writes active intercepts to JetStream KV bucket **`aiops_intercepts`** (key `<env>.<owner>.<repo>`), driving the live **"Intercepted → Local Machine"** badge on `/dev` and `/stage`.

---

### 4.10 A2A Cross-Repo Contract Sync, Runtime Drift & Timeout/Retry-Storm Math

#### Canonical `.aiops.yaml` Schema (Enforced by `make contract-check` & `a2a-sync-agent`)

```yaml
apiVersion: aiops.io/v1alpha1
service:
  name: node-orders-svc
  language: node # go | node | java | python
  port: 3001
  admin_port: 3002
  profiler_path: /debug/heap
contracts:
  openapi: openapi.yaml
  asyncapi: "" # optional AsyncAPI 3.0 spec
  inbound_timeout_ms: 4000
dependencies:
  - service: java-inventory-svc
    repo: admin/java-inventory-svc
    timeout_ms: 1000
    max_retries: 1
    backoff_ms: 100
    expected_provider_p99_ms: 300
  - service: python-ml-risk-svc
    repo: admin/python-ml-risk-svc
    timeout_ms: 1200
    max_retries: 1
    backoff_ms: 100
    expected_provider_p99_ms: 400
migrations:
  paths: ["migrations/*.sql"]
  rollback_policy: safe # safe | hitl_required | forward_only
slo:
  availability_target: 0.999
  p99_latency_ms: 500
```

#### Exact 4-Layer Contract Verification & Timeout/Retry-Storm Budget Math

1. **Static Structural Breaking-Change Diff (`services/a2a-sync-agent`)**:
   - Triggered via A2A task `check_contract_breaking_change` from `adk-orchestrator` on any Gitea PR webhook touching `openapi.yaml`, `asyncapi.yaml`, or `.aiops.yaml`.
   - Runs `oasdiff` (`diff.NewConfig().WithCheckBreaking()` → `checker.CheckBackwardCompatibility`).
   - If breaking: computes impacted consumers from the Polyglot Dependency Graph, mints a `SyncTrain` (`sync_train_id`), posts Gitea commit status `aiops/sync-train = pending` on the breaking PR (blocking independent merge!), opens synchronized compatibility PRs in every dependent repo via `RepoPROpener`, and computes Kahn's topological rollout order (`[python-ml-risk-svc, java-inventory-svc] → [node-orders-svc] → [go-gateway-svc]`) and reverse-topological rollback order (`[go-gateway-svc] → [node-orders-svc] → [java-inventory-svc, python-ml-risk-svc]`).
2. **Consumer-Driven Contract Tests (`make contract-check`)**:
   - Validates provider routes against `openapi.yaml` AND executes consumer contract assertions (e.g., `node-orders-svc` expectations against `java-inventory-svc` and `python-ml-risk-svc`) during CI.
3. **Runtime Response Schema Drift (`dev` & `stage` ONLY)**:
   - Lightweight non-blocking middleware samples responses (async channel with bounded drop-on-full buffer so it adds `< 0.5ms` p99 overhead and never drops user traffic!), validates against embedded `openapi.yaml`, and increments Prometheus counter:
     `aiops_contract_violations_total{env,service,method,route,status,reason}`.
4. **Deterministic Timeout & Retry-Storm Budget Math (`a2a-sync-agent/internal/contracts/budgets.go`)**:
   - **Per-Hop Budget Invariant**: For every edge `U → D`:
     $$T_{\text{worst}}(U \to D) = \text{timeout\_ms}_D \times (1 + \text{max\_retries}_D) + (\text{backoff\_ms}_D \times \text{max\_retries}_D)$$
     `a2a-sync-agent` deterministically blocks PRs (commit status `aiops/timeout-budget = failure`) if:
     - `U.inbound_timeout_ms <= D.timeout_ms * max_retries` (hard baseline floor), OR
     - `U.inbound_timeout_ms < T_worst(U -> D) + 200ms` (headroom rule for serial calls, or `max(T_worst)` for parallel fan-out), OR
     - `D.timeout_ms < 2 * D.expected_provider_p99_ms` (prevents premature timeout cascades on normal tail latency).
   - **End-to-End Retry Amplification Cap**: Across any directed path $P = (e_1, e_2, \dots, e_k)$ in the polyglot DAG (e.g., `Go → Node → Java`), cumulative amplification factor:
     $$A(P) = \prod_{i=1}^{k} (1 + \text{max\_retries}_{e_i}) \le 4$$
     *(Example: `Go→Node` `max_retries=1` × `Node→Java` `max_retries=1` gives $2 \times 2 = 4 \le 4$ PASS; `3×3 = 9` retry storm is **blocked at PR time**!)*
5. **Contract-Synthesized `NetworkPolicy`**: After contract checks pass, `pkg/k8s-deployer` reconciles Kubernetes `NetworkPolicy` allow-rules directly from `.aiops.yaml` `dependencies[]`, guaranteeing zero drift between declared API dependencies and actual L4 network reachability.

---

### 4.11 Unified Polyglot Runtime Profiling (`pkg/telemetry/profiler.go`)

```go
package telemetry

import "context"

type RuntimeLanguage string

const (
	LangGo     RuntimeLanguage = "go"
	LangNode   RuntimeLanguage = "node"
	LangJava   RuntimeLanguage = "java"
	LangPython RuntimeLanguage = "python"
)

type HotspotEntry struct {
	Symbol string  `json:"symbol"`
	Metric string  `json:"metric"` // e.g., "cpu_ms", "alloc_bytes", "blocked_threads"
	Pct    float64 `json:"pct"`
}

type ProfileSnapshot struct {
	Language      RuntimeLanguage `json:"language"`
	Source        string          `json:"source"` // "pprof" | "v8_heap" | "actuator_threaddump" | "tracemalloc"
	Pod           string          `json:"pod"`
	CapturedAt    string          `json:"captured_at"`
	TopHotspots   []HotspotEntry  `json:"top_hotspots"` // normalized across all 4 runtimes!
	HeapUsedBytes uint64          `json:"heap_used_bytes"`
	RawSummary    string          `json:"raw_summary"` // DLP-scrubbed, capped <= 4KB for LLM context
}

type Profiler interface {
	CaptureSnapshot(ctx context.Context, target PodProfileTarget) (*ProfileSnapshot, error)
}
```

| Language | Internal-Only Admin Endpoint | Capture Mechanism | Bounded Overhead Safety |
| :--- | :--- | :--- | :--- |
| **Go** | `http://<pod-ip>:6060/debug/pprof/{profile?seconds=5,heap}` | Native `net/http/pprof` parsed via `github.com/google/pprof/profile` | 5s CPU sample max; mutex-guarded single concurrent capture per pod. |
| **Node.js 22** | `http://<pod-ip>:3002/debug/heap` | `v8.getHeapStatistics()` + 3s `HeapProfiler.startSampling` via `node:inspector` | Sampling profiler (NOT full stop-the-world heap snapshot!) to avoid event-loop stalls. |
| **Java 21** | `http://<pod-ip>:8082/actuator/threaddump` + `/actuator/prometheus` | Spring Boot Actuator thread dump JSON + Micrometer `jvm_memory_used_bytes` / `jvm_gc_pause_seconds` | Bounded top-20 runnable/blocked threads; never runs full `jmap` heap dump on live pod. |
| **Python 3.12** | `http://<pod-ip>:8001/debug/memory` | Stdlib `tracemalloc.take_snapshot()` top-20 file:line stats + `gc.get_stats()` | `tracemalloc.start(5)` (5-frame limit) keeps memory overhead `< 3%`. |

---

### 4.12 Canonical Shared Event, KV, HTTP API & Grafana Contracts

> **Cross-Agent Synchronization Contract**: `services/ui-dashboard` (`02-ui-ux-spec.md`), `services/adk-orchestrator`, `services/a2a-sync-agent`, and `services/incident-engine` MUST use these exact names.

#### NATS JetStream Streams & Subject Naming
Subject tokens are sanitized via `pkg/events.SanitizeToken` (lowercase `[a-z0-9_-]`, replacing `.`, `/`, `*`, `>`, spaces with `-` so repo names never break NATS wildcards!):

| Stream Name | Subject Filter | Retention & Limits | Primary Consumers |
| :--- | :--- | :--- | :--- |
| **`AIOPS_EVENTS`** | `aiops.events.>` (e.g., `aiops.events.repos.created`, `aiops.events.deploy.<env>.<owner>.<repo>`, `aiops.events.sync.<train_id>`) | Limits, `MaxAge: 72h`, `MaxBytes: 512MB`, Replicas: `1` (`lite`) / `3` (`ha`) | `adk-orchestrator`, `a2a-sync-agent`, `workspace-sync`, `ui-dashboard` SSE |
| **`AIOPS_LOGS`** | `aiops.logs.<env>.<owner>.<repo>.<level>` | Limits (Ring Buffer), **`MaxAge: 6h`**, `MaxBytes: 1GB`, Replicas: `1` / `3` | `ui-dashboard` live SSE tail (200-line bounded hydrate), `incident-engine` pull consumer |
| **`AIOPS_INCIDENTS`** | `aiops.incidents.<env>.<owner>.<repo>.<event>` | Limits, `MaxAge: 168h`, `MaxBytes: 512MB`, Replicas: `1` / `3` | `adk-orchestrator`, `incident-engine`, Generic Webhook dispatcher, `ui-dashboard` SSE |
| **`AIOPS_ROLLOUTS`** | `aiops.rollouts.<env>.<owner>.<repo>.<step>` | Limits, `MaxAge: 168h`, `MaxBytes: 256MB`, Replicas: `1` / `3` | `adk-orchestrator` checkpoint resume, `ui-dashboard` Canary progress bar |

#### NATS JetStream KV Buckets (Complete 11-Bucket Registry for UI Hydration & Distributed State)

> **Dead-Man's Switch Timing Contract**: Every control-plane service publishes its heartbeat to `aiops_health` every **`10s`** (KV TTL **`60s`**). `ui-dashboard` evaluates freshness every **`5s`** and triggers the red Dead-Man's Switch banner when `adk-orchestrator` heartbeat age exceeds **`> 30s`** (3 consecutive missed beats).

| KV Bucket Name | Key Format | TTL / History | Owner (Writer) | Reader(s) |
| :--- | :--- | :---: | :--- | :--- |
| **`aiops_health`** | `adk-orchestrator`, `a2a-sync-agent`, `incident-engine`, `nats_raft`, `storage_status`, `backup_status`, `tls_expiry` | TTL `60s` (`10s` beat; `>30s` Dead-Man alert!) | Each control-plane service (`adk-orchestrator` publishes infra checks `nats_raft`, `storage_status`, `backup_status`, `tls_expiry`) | `ui-dashboard` (renders entire Self-Health Strip with zero K8s RBAC) |
| **`aiops_repos`** | `<owner>.<repo>` | No TTL (history 5) | `adk-orchestrator` | `ui-dashboard`, `incident-engine`, `a2a-sync-agent`, `workspace-sync` |
| **`aiops_deployments`** | `<env>.<owner>.<repo>` | No TTL (history 10) | `adk-orchestrator` | `ui-dashboard`, `incident-engine` |
| **`aiops_canaries`** | `<env>.<owner>.<repo>` | No TTL (history 10) | `adk-orchestrator` | `ui-dashboard` (live Gateway API canary progress bar) |
| **`aiops_drift`** | `<env>.<owner>.<repo>` | No TTL (history 5) | `adk-orchestrator` | `ui-dashboard` (drift badges; ignores Telepresence `traffic-agent`) |
| **`aiops_intercepts`** | `<env>.<owner>.<repo>` | TTL `60s` (refreshed by informer) | `adk-orchestrator` | `ui-dashboard` (`/dev`, `/stage` Telepresence badges) |
| **`aiops_approvals`** | `<approval_id>` | TTL `15m` (matches HITL TTL) | `adk-orchestrator` | `ui-dashboard` (`/prod` HITL banners — key names & `sha256_prefix` ONLY, zero secret values!) |
| **`aiops_sync_trains`** | `<sync_train_id>` | No TTL (history 10) | `a2a-sync-agent` | `adk-orchestrator`, `ui-dashboard` (`/pipeline` A2A Sync Train Banner) |
| **`aiops_incidents`** | `<incident_id>` | No TTL (history 10) | `incident-engine` | `adk-orchestrator`, `ui-dashboard` (`/incidents` & Self-Health Strip) |
| **`aiops_workspace_sync`** | `<owner>.<repo>` | No TTL (history 3) | `workspace-sync` sidecar | `ui-dashboard` (`/code` clone/sync readiness badge) |
| **`aiops_leases`** | `lease.<env>.<owner>.<repo>` / `train.<id>` | TTL `120s` (CAS fencing) | `adk-orchestrator` / `a2a-sync-agent` | `adk-orchestrator`, `a2a-sync-agent`, `ui-dashboard` (lock-holder indicator) |

#### Canonical HTTP API Surface (BFF vs Proxied `adk-orchestrator` Split)
All mutating routes require `Authorization: Bearer <token>` + `X-Operator-ID: <operator>`; `prod` mutations additionally enforce HITL approval verification (`approval_id`, `expected_resource_version`, `15m` TTL, and `"confirm_migration_risk": true` when `touches_migrations == true`).

**A. `services/ui-dashboard` Native BFF Endpoints (Zero K8s/Gitea RBAC)**:
- `POST /api/v1/auth/session` — validates Bearer token + `X-Operator-ID` and sets `HttpOnly; Secure; SameSite=Lax` `__Host-aiops_session` cookie so native browser `EventSource` authenticates cleanly while `ui-dashboard` attaches `Authorization: Bearer` + `X-Operator-ID` upstream.
- `GET /api/v1/events/stream` — filtered SSE fanout directly from JetStream streams & KV watchers (authenticated via `__Host-aiops_session`).
- `GET /api/v1/repos/{owner}/{repo}/logs/tail?env={env}&limit=200&previous=false` — serves bounded 200-line tail directly from JetStream **`AIOPS_LOGS`** ring buffer. **Zero-RBAC Split**: when **`previous=true`** ("Jump to Crash"), `ui-dashboard` MUST reverse-proxy the request upstream to `adk-orchestrator` → `ClusterReader.StreamPodLogs(Previous: true)` + Boundary #1 DLP scrub so `ui-dashboard` never holds Kubernetes RBAC!

**B. `services/adk-orchestrator` Endpoints (Proxied via `ui-dashboard` `/api/*`)**:

| Category | Canonical Endpoints | Notes |
| :--- | :--- | :--- |
| **Health & A2A** | `GET /livez`, `GET /readyz`, `GET /metrics`, `GET /.well-known/agent-card.json`, `GET /.well-known/agent.json`, `POST /a2a` | Exposed by `adk-orchestrator`, `a2a-sync-agent`, `incident-engine`. |
| **Topology & Discovery** | `GET /api/v1/topology?env={env}`, `GET /api/v1/repos/discover` | `topology` feeds `/` Polyglot A2A Dependency Graph (`Go → Node → Java + Python`). |
| **Repo Lifecycle, Secrets & Config** | `GET /api/v1/repos`, `POST /api/v1/repos/create`, `POST /api/v1/repos`, `DELETE /api/v1/repos/{owner}/{repo}?teardown=false\|true`, `GET/PUT /api/v1/repos/{owner}/{repo}/envs/{env}/secrets`, `DELETE /api/v1/repos/{owner}/{repo}/envs/{env}/secrets/{key}`, `GET/PUT /api/v1/repos/{owner}/{repo}/envs/{env}/config` | `PUT` secrets body: `{"secrets":{...},"reason":"..."}`; `GET` returns `items[]` with `sha256_prefix` only; `prod` secret writes stage in unmounted `app-secrets-<repo>-pending-<approval_id>` Secret under HITL; `teardown=true` prod requires HITL. |
| **Drag-and-Drop Pipeline, PRs & Commits** | `GET /api/v1/repos/{owner}/{repo}/pipeline`, `GET /api/v1/repos/{owner}/{repo}/pulls/{index}/diff`, `POST /api/v1/repos/{owner}/{repo}/pulls/{index}/{merge\|close\|review}`, `GET /api/v1/repos/{owner}/{repo}/commits/{sha}/preflight?target_env={env}`, `POST /api/v1/repos/{owner}/{repo}/commits/{sha}/{promote\|rollback\|revert\|cherry-pick\|tag}` | `preflight` returns `cosign_verified`, `trivy_critical`, `risk_score`, `touches_migrations`, `resource_version`, `requires_hitl`; `prod` NEVER mutates silently on drag-drop! |
| **Canaries, Drift, FinOps & Profiler** | `POST /api/v1/repos/{owner}/{repo}/envs/{env}/canaries/{id}/abort`, `POST /api/v1/repos/{owner}/{repo}/envs/{env}/drift/reconcile`, `POST /api/v1/repos/{owner}/{repo}/envs/{env}/finops/rightsize-pr`, `POST /api/v1/repos/{owner}/{repo}/envs/{env}/profiler/snapshot` | Profiler returns unified `{language, source, pod, captured_at, top_hotspots:[{symbol, metric, pct}], heap_used_bytes, raw_summary}`. |
| **A2A Sync Trains** | `GET /api/v1/sync-trains`, `GET /api/v1/sync-trains/{train_id}`, `POST /api/v1/sync-trains/{train_id}/{merge\|promote\|rollback}` | Separates linked PR `merge` from `stage → prod` HITL `promote` and reverse-topological `rollback`. |
| **HITL Approvals** | `GET /api/v1/approvals`, `POST /api/v1/approvals/{id}/{approve\|reject}` | Validates `Bearer`, `X-Operator-ID`, `expires_at` (`<=15m`), live `resource_version`, and `confirm_migration_risk` when applicable. |
| **Prompts, Chaos & Evals** | `POST /api/v1/prompts`, `POST /api/v1/chaos/{env}/{owner}/{repo}`, `GET /api/v1/evals`, `POST /api/v1/evals/run` | `POST /api/v1/chaos/prod/...` unconditionally returns `403 CHAOS_FORBIDDEN_IN_PROD`. |
| **Incidents, Crash Logs & Reports** | `GET /api/v1/incidents`, `GET /api/v1/incidents/{id}`, `POST /api/v1/incidents/{id}/feedback`, `GET /api/v1/repos/{owner}/{repo}/logs/tail?env={env}&pod={pod}&previous=true`, `GET /api/v1/reports/{dora\|slo\|security\|finops\|ai-eval}` (`?format=json\|md`), `GET /api/v1/reports/postmortems`, `GET /api/v1/reports/postmortem/{id}` | Reports are 100% deterministic from Store + VictoriaMetrics + KV; `postmortems` lists archive. |
| **Webhooks & MCP** | `POST /webhooks/gitea` (HMAC-SHA256 `X-Gitea-Signature`), `POST /mcp` (Read-Only SRE MCP Server, Bearer auth) | MCP exposes ONLY read-only tools (`list_incidents`, `get_repo_logs`, `get_slo_status`, `get_dependency_graph`, `get_report`). |

#### Canonical Structured Error Envelope & Codes
Every non-2xx JSON response across `ui-dashboard` BFF and `adk-orchestrator` MUST return:
```json
{
  "error": {
    "code": "COSIGN_VERIFY_FAILED",
    "message": "Image digest failed Cosign signature verification against cosign-pub-key",
    "details": {"image": "gitea.demo.test/admin/go-gateway-svc@sha256:..."},
    "retryable": false,
    "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
  }
}
```

| Canonical Error Code | HTTP Status | Trigger Condition |
| :--- | :---: | :--- |
| `CHAOS_FORBIDDEN_IN_PROD` | `403` | Any Chaos API call targeting `env == "prod"` |
| `COSIGN_VERIFY_FAILED` | `422` | Missing/invalid Cosign signature or mutable tag before `prod` CD |
| `TRIVY_CRITICAL_BLOCK` | `422` | Trivy attestation reports `CRITICAL > 0` before `prod` CD |
| `TIMEOUT_BUDGET_VIOLATION` | `422` | `.aiops.yaml` violates per-hop timeout headroom or retry amplification `> 4` |
| `CONFLICT_RESOURCE_VERSION` | `409` | Optimistic K8s `resourceVersion` mismatch on HITL approval or mutation |
| `LEASE_LOCKED` | `409` | Active per-target deploy lease or A2A Sync Train lock held by another run |
| `MERGE_CONFLICT` | `409` | Gitea reports PR merge conflict or failing required CI checks |
| `SYNC_TRAIN_BLOCKED` | `409` | Attempt to merge/deploy a breaking PR independently outside its `SyncTrain` |
| `MIGRATION_CONFIRM_REQUIRED` | `409` | Release touches `migrations/*.sql` and `confirm_migration_risk: true` was omitted |
| `APPROVAL_EXPIRED` | `410` | HITL approval exceeded its `15m` TTL |
| `LLM_BUDGET_CAP_REACHED` | `429` | Daily Gemini USD spend cap reached (`AIOPS_DAILY_GEMINI_USD_CAP`) |
| `ROLLBACK_COOLDOWN_ACTIVE` | `429` | Per-target `10m` rollback cooldown or oscillation circuit breaker tripped |

#### Grafana OSS Security, Embedding & Dashboard UID Contract (`deploy/observability/`)
- `cmd/bootstrap` generates a cryptographically random 32-byte admin password stored in `observability/grafana-admin-secret` (never `admin/admin`).
- Mandatory Grafana env vars:
  - `GF_USERS_DEFAULT_THEME=dark`
  - `GF_USERS_ALLOW_SIGN_UP=false`
  - `GF_SECURITY_ALLOW_EMBEDDING=true`
  - **`GF_SECURITY_COOKIE_SAMESITE=none`** + **`GF_SECURITY_COOKIE_SECURE=true`** *(all ingress is HTTPS; prevents PSL/Safari cross-subdomain iframe cookie blocking between `ui.<domain>` and `grafana.<domain>`)*
  - `GF_SECURITY_CONTENT_SECURITY_POLICY=true`
  - `GF_SECURITY_CONTENT_SECURITY_POLICY_TEMPLATE` dynamically includes `frame-ancestors 'self' https://ui.<domain>` (and `ui-dashboard` sets matching `frame-src https://grafana.<domain> https://code.<domain>` plus `worker-src 'self' blob:; font-src 'self' data:;` for self-hosted Monaco workers & codicons).
- GitOps-provisioned datasources: **VictoriaMetrics** (`http://victoriametrics.observability.svc.cluster.local:8428`), **Grafana Loki** (`http://loki.observability.svc.cluster.local:3100` with `trace_id` Derived Field linking to Jaeger), **Jaeger** (`http://jaeger-query.observability.svc.cluster.local:16686`).
- **4 GitOps-Provisioned Dashboards (Canonical UIDs)**:
  1. **`aiops-rollout-progress`** — *AIOps Rollout & Platform Progress* (Canary weights, Sync Trains, DORA, LLM latency/USD, NATS/Postgres)
  2. **`aiops-loki-logs`** — *Multi-Repo Log & Trace Explorer (Loki)* (`env`/`owner`/`repo`/`pod`/`level` filters + `trace_id` → Jaeger click-through)
  3. **`aiops-network-traffic`** — *Network & East-West Traffic Monitor* (OTel `spanmetrics` + Grafana Node Graph + Traefik + CoreDNS `:9153` + Synthetic DNS/TCP/TLS)
  4. **`aiops-contract-health`** — *Service-to-Service Contract Health* (`aiops_contract_violations_total`, CDCT pass rates, timeout budgets, Sync Trains)

---

## 5. Prioritized Improvement Areas & Phase 6 Enterprise Scale-Out (Tier B)

### 5.1 Prioritized P0 / P1 / P2 Pre-Implementation Actions

| Priority | Action Item | Owner Phase | Impact |
| :---: | :--- | :---: | :--- |
| **P0** | Raise Docker Desktop VM RAM from `7.75 GiB` → **`16 GiB`** (`lite`) or **`28–32 GiB`** (`ha`) before deploying platform workloads. | Pre-Phase 1 | Eliminates silent LinuxKit OOM-kills caused by 3-node Kind RAM over-reporting. |
| **P0** | Pin `go 1.26` in `go.work` & all 8 `go.mod` files, import `google.golang.org/adk/v2/server/adka2a/v2` + `github.com/a2aproject/a2a-go/v2`, serve both `/.well-known/agent-card.json` & `/.well-known/agent.json`, and set `openaimodel.APIChatCompletions`. | Phase 1 & 3 | Prevents Day-1 compile/404 failures with ADK Go v2, A2A v1.0, and LM Studio. |
| **P0** | Implement `RedactingSpanExporter` (wrapping immutable `ReadOnlySpan`), Cosign `IgnoreTlog: true` + custom CA transport, and Kind containerd registry trust preflight probe. | Phase 1–3 | Prevents silent DLP gaps, prod CD Cosign failures, and `ImagePullBackOff` on 3-node Kind workers. |
| **P1** | Add `store_parity_test.go` running identical CRUD + Hybrid RAG RRF assertions against both `modernc.org/sqlite` and `pgxpool`+`pgvector` (testcontainers/ephemeral Postgres). | Phase 1 & 3 | Guarantees seamless `--profile=lite` → `--profile=ha` migration with zero semantic drift. |
| **P1** | Enforce `<maven.compiler.release>21</maven.compiler.release>` in `samples/java-inventory-svc/pom.xml`, `requires-python = ">=3.12"` in `python-ml-risk-svc`, and OpenAPI 3.0.3/3.1.0 `kin-openapi`-safe subset in `make contract-check`. | Phase 2 | Eliminates host-vs-container toolchain drift and silent `oasdiff` schema drops. |
| **P2** | Add atomic `CronJob` backup verification (`pkg/k8s-deployer/backup.go` running SQLite `VACUUM INTO` / Postgres `pg_dump` + Gitea dump + Root CA checksum) with backup freshness metric exported to VictoriaMetrics & `/reports`. | Phase 2 & 4 | Protects Episodic Memory, audit trails, and Gitea repositories against `rancher.io/local-path` node loss. |
| **P2** | Configure OTel Collector `tail_sampling` (100% errors, 100% slow traces `>500ms`, 100% deploy/incident traces, 10% baseline healthy traces) to keep Jaeger RAM bounded under HA load. | Phase 4 | Prevents Jaeger memory growth during Phase 5 Chaos bursts. |

---

### 5.2 Phase 6 Tier B Enterprise Go Interface Contracts

Phases 1–5 already solve HA PostgreSQL + `pgvector`, stateless HPA microservices, distributed JetStream QueueGroups, and 4-layer A2A polyglot contract governance. To keep **Phase 6** a clean adapter swap with **zero core refactor**, Phases 1–5 MUST code strictly against these 5 Go interfaces:

#### 1. Distributed Workflow Engine (`rollout.WorkflowRunner` → Temporal MIT)
```go
package rollout

import "context"

// Phase 1-5 Adapter: Checkpointed SQLite/Postgres + JetStream KV Canary Runner.
// Phase 6 Adapter:   Temporal (MIT) durable workflow execution across regions.
type WorkflowRunner interface {
	StartCanaryRollout(ctx context.Context, spec CanaryRolloutSpec) (workflowID string, err error)
	StartTopologicalSyncTrain(ctx context.Context, train SyncTrainSpec) (workflowID string, err error)
	SignalHITLDecision(ctx context.Context, workflowID string, decision HITLDecision) error
	AbortAndRollback(ctx context.Context, workflowID, reason string) error
	GetWorkflowStatus(ctx context.Context, workflowID string) (*WorkflowStatus, error)
}
```

#### 2. Kernel eBPF Telemetry & Continuous Profiling (`telemetry.NetworkObserver` → OTel Beyla + Cilium Hubble + Pyroscope + Tetragon)
```go
package telemetry

import (
	"context"
	"time"
)

// Phase 1-5 Adapter: OTel spanmetrics east-west graph + Traefik + CoreDNS :9153 + Synthetic Prober.
// Phase 6 Adapter:   Cilium Hubble (L3/L4/L7 drops & NetworkPolicy verdicts) + OTel Beyla + Tetragon.
type NetworkObserver interface {
	QueryServiceEdges(ctx context.Context, env string, window time.Duration) ([]ServiceTrafficEdge, error)
	QueryDNSHealth(ctx context.Context, window time.Duration) (*DNSHealthSummary, error)
	QueryPolicyDrops(ctx context.Context, env string, window time.Duration) ([]PacketDropEvent, error) // empty slice in Phase 1-5; Hubble/Tetragon in Phase 6
}
```
*(Continuous fleet profiling in Phase 6 implements the existing `telemetry.Profiler` interface backed by **Grafana Pyroscope**.)*

#### 3. Admission & Supply-Chain Policy Engine (`guardrails.PolicyEngine` → Kyverno CNCF Apache 2.0)
```go
package guardrails

import "context"

// Phase 1-5 Adapter: In-process Cosign + Trivy + Migration Lock + Drift Detector inside adk-orchestrator.
// Phase 6 Adapter:   Kyverno cluster-wide K8s ValidatingAdmissionWebhook (blocks raw kubectl apply too).
type PolicyEngine interface {
	EvaluateRelease(ctx context.Context, req ReleasePolicyRequest) (*PolicyVerdict, error)
	SyncClusterPolicies(ctx context.Context, env string, policies []AdmissionPolicySpec) error
}
```

#### 4. Enterprise IAM & Dynamic Secrets (`server.AuthProvider` & `secrets.VaultProvider` → Keycloak OIDC/SSO + OpenBao MPL-2.0 + ESO)
```go
package auth

import (
	"context"
	"net/http"
)

// Phase 1-5 Adapter: Static Bearer Token + X-Operator-ID audit identity.
// Phase 6 Adapter:   Keycloak OIDC/JWT + RBAC group claims (SRE vs AppDev vs Auditor).
type AuthProvider interface {
	Authenticate(ctx context.Context, r *http.Request) (*Principal, error)
	Authorize(ctx context.Context, p *Principal, action, env, owner, repo string) error
}

// Phase 1-5 Adapter: Write-Only K8s Secrets (app-secrets-<repo>) with SHA-256 fingerprint reads.
// Phase 6 Adapter:   OpenBao (MPL-2.0) + External Secrets Operator (ExternalSecret CRD sync).
type VaultProvider interface {
	WriteAppSecrets(ctx context.Context, env, owner, repo string, kv map[string][]byte) ([]SecretFingerprint, error)
	ListSecretFingerprints(ctx context.Context, env, owner, repo string) ([]SecretFingerprint, error)
}
```

#### 5. Multi-Cluster Federation (`k8sdeployer.ClusterRegistry` → Physically Isolated `dev`/`stage`/`prod` Clusters)
```go
package k8sdeployer

import "context"

// Phase 1-5 Adapter: Single-cluster multi-namespace registry (dev/stage/prod namespaces on local/single cluster).
// Phase 6 Adapter:   Multi-cluster federation routing each env to isolated physical Kubernetes clusters.
type ClusterRegistry interface {
	ReaderForEnv(ctx context.Context, env string) (ClusterReader, error)
	MutatorForEnv(ctx context.Context, env string) (ClusterMutator, error)
	ClusterMetadata(env string) (ClusterInfo, error)
}
```

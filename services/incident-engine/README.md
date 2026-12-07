# `services/incident-engine`

Strictly read-only, horizontally scalable (HPA `2..20`) control-plane microservice for the **Next-Gen Distributed AIOps Platform**.

## Architecture & Security Isolation

- **Compile-Time & AST Read-Only Isolation (`isolation_test.go`)**: Imports **only** `k8sdeployer.ClusterReader` and `giteaadapter.RepoReader`. Automated Go `go/parser` AST tests forbid `ClusterMutator`, `RepoPROpener`, every K8s/Gitea mutation method, and `os/exec`.
- **Runtime K8s Isolation**: Deploys under `serviceAccountName: aiops-incident-engine-sa` (strictly `get/list/watch` only, zero write verbs, zero `secrets` RBAC), with `HPA 2..20`, `PDB minAvailable: 1`, and `TopologySpreadConstraints`.
- **Google A2A v2 Server (`internal/a2a`)**: Wired with `github.com/a2aproject/a2a-go/v2/{a2a,a2asrv}` and `google.golang.org/adk/v2/server/adka2a/v2`. Serves AgentCard at **both** `/.well-known/agent-card.json` and `/.well-known/agent.json` with Bearer auth, W3C `traceparent` propagation, `/livez`, `/readyz`, and `/metrics`.
- **JetStream Pull Watchers & Blank/Detached Safety (`internal/watcher`, `internal/slo`)**: Durable pull consumers on `AIOPS_LOGS` and `AIOPS_EVENTS` natively load-balanced across `2..20` replicas. Enforces **Critical Invariant #10**: strictly pauses SLO, Log, Prober, and Drift triggers for any repo in `state == "blank"`, `"configured"`, or `"detached"` in `aiops_repos` KV (zero false alarms).
- **Causal Cascade Collapse (`internal/topology`)**: Merges Jaeger `/api/dependencies` + `.aiops.yaml` edges to collapse cascading downstream alerts (e.g., `node-orders-svc` & `go-gateway-svc`) into **1 Root Incident** blaming the deepest upstream failing dependency (`python-ml-risk-svc`) with OTel Span Links (`T1 Deploy -> T2 Incident -> T3 Rollback`).
- **Hybrid BM25 + Vector RRF RAG (`internal/memory`)**: Pure-Go Okapi BM25 + normalized cosine similarity fused with Reciprocal Rank Fusion (`k=60`), pre-seeded at startup from `runbooks/*.md`, with `RecordRCAFeedback` boosting verified operator corrections on replay.
- **Read-Only RCA & Versioned Prompts (`internal/rca`, `prompts/`)**: Embedded `prompts/rca_v1.tmpl` & `prompts/postmortem_v1.tmpl` scrubbed through **Boundary #4 DLP** (`telemetry.BoundaryLLMPrompt`), supporting LM Studio `Qwen 4` (`openaimodel.APIChatCompletions`) in `dev` and fail-closed Gemini in `stage`/`prod`, publishing root incidents to `AIOPS_INCIDENTS` and `aiops_incidents` KV.
- **Polyglot FinOps Right-Sizing (`internal/finops`)**: Queries VictoriaMetrics P95 CPU/Memory + Java Micrometer JVM heap (`jvm_memory_used_bytes`) across Go, Node, Java, and Python to emit read-only `RightSizeRecommendation` payloads (delegated to `adk-orchestrator` for PR creation).
- **Dead-Man's Switch Heartbeat**: Publishes every `10s` to `aiops_health/incident-engine` KV.

## Exposed A2A v2 Skills & Endpoints (`:8083` / `:9090`)

| Endpoint / Skill | Description |
| :--- | :--- |
| `GET /.well-known/agent-card.json` | Canonical A2A v1.0 AgentCard |
| `GET /.well-known/agent.json` | Compatibility AgentCard alias |
| `POST /a2a` (`diagnose_incident`) | Correlates cascade alerts, collects read-only K8s/profiler evidence, runs Hybrid RAG RCA, publishes incident |
| `POST /a2a` (`query_causal_topology`) | Returns merged Jaeger + `.aiops.yaml` dependency graph and transitively impacted callers |
| `POST /a2a` (`snapshot_profile`) | Captures bounded DLP-scrubbed `pprof` / `v8_heap` / `actuator_threaddump` / `tracemalloc` snapshot |
| `POST /a2a` (`generate_postmortem`) | Renders deterministic DLP-scrubbed Markdown postmortem with `T1->T2->T3` trace links |
| `POST /api/v1/finops/recommendations` | Read-only FinOps right-sizing analysis across Go/Node/Java/Python |
| `POST /api/v1/incidents/feedback` | Records human operator RCA feedback into Hybrid RAG episodic memory |
| `GET /livez`, `GET /readyz`, `GET /metrics` | Liveness, readiness, and Prometheus metrics (also served on `:9090`) |

## Key Environment Variables

- `AIOPS_BASE_DOMAIN` (default `demo.test`)
- `APP_ENV` (`dev` | `stage` | `prod`, default `dev`)
- `A2A_LISTEN_ADDR` (default `:8083`), `METRICS_LISTEN_ADDR` (default `:9090`), `A2A_PUBLIC_URL`
- `NATS_URL`, `JAEGER_URL`, `VICTORIAMETRICS_URL`, `OTEL_EXPORTER_OTLP_ENDPOINT`
- `GITEA_URL`, `GITEA_TOKEN` (read-only), `GITEA_CA_CERT_FILE`
- `LMSTUDIO_BASE_URL` (default `http://host.docker.internal:1234/v1`), `LMSTUDIO_MODEL` (`qwen-4`)
- `GEMINI_API_KEY` (required fail-closed in `stage`/`prod`), `AIOPS_DAILY_GEMINI_USD_CAP` (default `10.0`)
- `AIOPS_INTERNAL_BEARER_TOKEN`, `RUNBOOKS_DIR`, `HEARTBEAT_INTERVAL` (default `10s`), `AIOPS_OFFLINE_MOCK`

## Local Quickstart & Verification

```bash
GOWORK=off make -C services/incident-engine help
GOWORK=off make -C services/incident-engine build
GOWORK=off make -C services/incident-engine test
GOWORK=off make -C services/incident-engine lint
GOWORK=off make -C services/incident-engine contract-check
```

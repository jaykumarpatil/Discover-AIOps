# `services/a2a-sync-agent`

Independently deployable control-plane microservice responsible for cross-repository OpenAPI contract governance, deterministic timeout/retry-storm amplification enforcement, polyglot dependency DAG topological planning, and distributed A2A `SyncTrain` orchestration.

## Architecture & Zero K8s RBAC Isolation

- **Zero Kubernetes API Access**: `a2a-sync-agent` runs under `aiops-a2a-sync-sa` with `automountServiceAccountToken: false`. Compile-time AST isolation ([isolation_test.go](./isolation_test.go)) rejects any import of `pkg/k8s-deployer`, `k8s.io/client-go`, `k8s.io/api`, `sigs.k8s.io/gateway-api`, or `os/exec`.
- **Google A2A v2 + ADK v2 Server (`internal/a2a`)**:
  - Uses `github.com/a2aproject/a2a-go/v2/{a2a,a2asrv}` and `google.golang.org/adk/v2/server/adka2a/v2`.
  - Serves `AgentCard` JSON on **both** `/.well-known/agent-card.json` (canonical A2A v1.0) and `/.well-known/agent.json` (compatibility alias).
  - Exposes all 4 canonical skills over JSON-RPC (`/a2a`):
    1. `check_contract_breaking_change`
    2. `sync_dependent_repos`
    3. `plan_topological_rollout`
    4. `coordinate_cross_repo_rollback`
  - Enforces internal service `Authorization: Bearer` authentication and propagates W3C `traceparent` headers.
- **Contract Breaking-Change & Timeout/Retry-Storm Engine (`internal/contracts`)**:
  - Uses `github.com/oasdiff/oasdiff/{checker,diff,load}` initialized via `diff.NewConfig()` (never `&diff.Config{}`) with B-08 OpenAPI 3.0.3/3.1.0 subset validation.
  - Enforces deterministic per-hop timeout headroom (`T_worst = timeout*(1+retries) + backoff*retries`), serial & parallel fan-out headroom (`+200ms`), provider p99 safety margin (`timeout >= 2 * expected_provider_p99_ms`), and end-to-end retry amplification `A(P) = prod(1 + max_retries) <= 4` across every DAG path (`TIMEOUT_BUDGET_VIOLATION` `422`).
- **Polyglot DAG & Distributed `SyncTrain` (`internal/graph`, `internal/train`, `internal/prsync`)**:
  - Parses `.aiops.yaml` manifests via `giteaadapter.RepoReader` and runs Kahn's topological sort for rollout (`providers -> consumers`) and reverse-topological rollback (`consumers -> providers`) with cycle detection.
  - Persists `SyncTrain` state in JetStream KV bucket `aiops_sync_trains`, coordinates exclusive mutations via `events.LeaseManager` (`train.<train_id>`), and blocks independent merges of incomplete trains (`SYNC_TRAIN_BLOCKED` `409`).
  - Opens linked compatibility PRs and sets Gitea commit statuses `aiops/sync-train` and `aiops/timeout-budget` strictly via `giteaadapter.RepoPROpener` (zero `os/exec`).
- **Heartbeat & Pull Consumer (`internal/worker`)**:
  - Publishes 10s Dead-Man's Switch heartbeats to `aiops_health/a2a-sync-agent`.
  - Consumes contract/PR events via a durable JetStream pull consumer (`AIOPS_EVENTS`, `aiops.events.contracts.>`).

## Endpoints

| Port | Path | Description |
| :---: | :--- | :--- |
| `:8082` | `GET /.well-known/agent-card.json` | Canonical A2A v1.0 AgentCard JSON |
| `:8082` | `GET /.well-known/agent.json` | Compatibility AgentCard JSON alias |
| `:8082` | `POST /a2a` | Authenticated A2A v2 JSON-RPC endpoint (`Authorization: Bearer`) |
| `:8082` | `POST /api/v1/sync-trains/check-merge` | Verifies whether a PR can merge independently (`409 SYNC_TRAIN_BLOCKED` if part of an incomplete train) |
| `:8082` | `GET /livez`, `GET /readyz` | Kubernetes liveness and readiness probes |
| `:9090` | `GET /metrics` | Prometheus metrics (`aiops_sync_agent_*`, `aiops_dlp_redactions_total`) |

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `AIOPS_BASE_DOMAIN` | `demo.test` | Dynamic base domain for Gitea & UI links |
| `A2A_LISTEN_ADDR` | `:8082` | A2A HTTP server bind address |
| `METRICS_LISTEN_ADDR` | `:9090` | Prometheus metrics server bind address |
| `A2A_PUBLIC_URL` | `http://a2a-sync-agent.aiops.svc.cluster.local:8082` | Public URL advertised in AgentCard |
| `AIOPS_INTERNAL_BEARER_TOKEN` | *(empty)* | Shared internal Bearer token for `/a2a` |
| `NATS_URL` | `nats://nats.messaging.svc.cluster.local:4222` | NATS JetStream endpoint |
| `GITEA_URL` | `https://gitea.<AIOPS_BASE_DOMAIN>` | Gitea API base URL |
| `GITEA_TOKEN` | *(empty)* | Scoped Gitea `RepoPROpener` PAT |
| `GITEA_CA_CERT_FILE` | *(empty)* | Custom Root CA PEM path (`/etc/ssl/aiops/ca.crt`) |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | *(empty)* | OTLP gRPC collector endpoint |
| `HEARTBEAT_INTERVAL` | `10s` | Heartbeat publish cadence to `aiops_health/a2a-sync-agent` |
| `AIOPS_OFFLINE_MOCK` | `false` | Run with in-memory Gitea/JetStream mocks for local dev |

## Local Quickstart & Verification

```bash
make help
make build
make test
make lint
make contract-check
```

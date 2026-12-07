# `services/ui-dashboard` — Stateless Dark Mode BFF & Operational Console

`services/ui-dashboard` is the horizontally scalable (`HPA 2..10`), **zero Kubernetes RBAC** Backend-for-Frontend (BFF) microservice serving the Dark Mode WCAG 2.1 AA operational console (`https://ui.<AIOPS_BASE_DOMAIN>`) for the Next-Gen Distributed AIOps Platform.

## Architectural & Security Invariants

1. **Zero K8s / Gitea RBAC & AST Isolation**:
   - Runs under `aiops-ui-dashboard-sa` with `automountServiceAccountToken: false` and zero Kubernetes `Role`/`ClusterRole` bindings.
   - `isolation_test.go` inspects every `.go` file via `go/parser` AST and fails the build if `pkg/k8s-deployer`, `pkg/gitea-adapter`, `k8s.io/client-go`, `k8s.io/api`, `sigs.k8s.io/gateway-api`, `code.gitea.io/sdk/gitea`, or `os/exec` is ever imported.
2. **Dynamic `AIOPS_BASE_DOMAIN` & Strict Per-Request CSP Nonce**:
   - Zero hardcoded domains in HTML/JS bundles. Runtime URLs derive from `AIOPS_BASE_DOMAIN` (fallback `demo.test`).
   - Every SPA route renders embedded `web/dist/index.html` with a cryptographic 128-bit per-request CSP `nonce`, live `<script id="aiops-config" type="application/json">`, strict dynamic `Content-Security-Policy` (`frame-src https://code.<domain> https://grafana.<domain>`), and security headers (`X-Content-Type-Options`, `Referrer-Policy`, `Permissions-Policy`).
3. **BFF HttpOnly Session Auth**:
   - `POST /api/v1/auth/session` validates `{operator_id, token}` and issues a hardened `__Host-aiops_session` (`HttpOnly; Secure; SameSite=Lax; Path=/`) cookie.
   - Reverse-proxied `/api/v1/*` requests translate `__Host-aiops_session` into upstream `Authorization: Bearer <token>` and `X-Operator-ID: <operator_id>` headers without ever exposing the Bearer token back to the browser.
4. **All 11 JetStream KV Buckets + Filtered SSE + Independent Dead-Man's Switch**:
   - `GET /api/v1/state/snapshot` hydrates all 11 canonical KV buckets via `pkg/events.Bus.SnapshotAll` alongside live Dead-Man's Switch telemetry.
   - Background poller checks `aiops_health/adk-orchestrator` every `5s` and sets `dead_man_alert=true` when missing or stale `> 30s` (3 missed `10s` beats), while keeping all read-only KV hydration live.
   - `GET /api/v1/events/stream` streams filtered KV/log updates (`?buckets=`, `?env=`, `?owner=`, `?repo=`, `?scope=`), emits `15s` `: keepalive` frames, broadcasts `dead_man_status` / `deadman_state`, and emits `event: resync_required` on sequence gaps or slow-client buffer overflow.
5. **Zero-RBAC `Jump to Crash` Log Tail Split (R-10)**:
   - `GET /api/v1/repos/{owner}/{repo}/logs/tail?previous=false` reads directly from JetStream `AIOPS_LOGS`.
   - `previous=true` reverse-proxies upstream to `adk-orchestrator` (`ClusterReader` + Boundary #1 DLP) with translated operator credentials.
6. **Defensive `prod` Chaos Gate**:
   - Rejects `/api/v1/chaos/prod/...` with `403 CHAOS_FORBIDDEN_IN_PROD` before ever proxying upstream.

## Endpoints

| Route | Owner | Description |
| :--- | :--- | :--- |
| `GET /`, `/repos/*`, `/dev`, `/stage`, `/prod`, `/code`, `/grafana`, `/incidents`, `/reports`, `/evals` | BFF SPA | Embedded `web/dist/index.html` with per-request CSP nonce & inline `#aiops-config` JSON |
| `GET /api/v1/ui-config` | BFF Native | Dynamic `base_domain`, surface URLs, `env_urls`, 4 Grafana UIDs, `auth_status` |
| `GET/POST/DELETE /api/v1/auth/session` | BFF Native | Hardened `__Host-aiops_session` cookie session lifecycle |
| `GET /api/v1/state/snapshot` | BFF Native | Atomic snapshot across all 11 JetStream KV buckets + Dead-Man's Switch status |
| `GET /api/v1/events/stream` | BFF Native | Filtered SSE stream (`?buckets=`, `?env=`, `?repo=`), 15s keepalive, `resync_required` |
| `GET /api/v1/repos/{owner}/{repo}/logs/tail` | BFF / Proxy Split | `previous=false` from JetStream `AIOPS_LOGS`; `previous=true` proxied to `adk-orchestrator` |
| `* /api/v1/*`, `/mcp`, `/webhooks/*` | Reverse Proxy | Proxies to `adk-orchestrator` with Bearer + `X-Operator-ID` + W3C `traceparent` |
| `GET /livez`, `GET /readyz`, `GET /metrics` | BFF Native | Kubernetes probes & Prometheus metrics |

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `AIOPS_BASE_DOMAIN` | `demo.test` | Base domain for all dynamic UI/Gitea/Code/Grafana/env URLs and CSP `frame-src` |
| `AIOPS_PROFILE` | `ha` | Deployment profile (`lite` or `ha`) |
| `AIOPS_UI_PORT` | `8084` | HTTP listen port |
| `AIOPS_ORCHESTRATOR_URL` | `http://adk-orchestrator.aiops.svc.cluster.local:8080` | Upstream `adk-orchestrator` base URL |
| `NATS_URL` | `nats://nats.messaging.svc.cluster.local:4222` | NATS JetStream cluster URL |
| `AIOPS_OPERATOR_TOKEN` | `""` | Optional static operator token (when empty, validates against `adk-orchestrator`) |
| `AIOPS_COOKIE_INSECURE` | `false` | Local HTTP-only dev override (keep `false` in production for `__Host-aiops_session`) |
| `AIOPS_TLS_CA_FILE` | `$SSL_CERT_FILE` | Optional custom root CA PEM for HTTPS upstream requests |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `""` | Optional OpenTelemetry OTLP/gRPC collector endpoint |

## Local Development & Verification

```bash
GOWORK=off make build          # Builds web/dist + static Go BFF binary
GOWORK=off make test           # Runs go test -race -cover ./... (incl. isolation_test.go) + npm test
GOWORK=off make lint           # Runs go vet / golangci-lint + npm run lint
GOWORK=off make contract-check # Verifies .aiops.yaml + Zero-RBAC K8s manifests
```

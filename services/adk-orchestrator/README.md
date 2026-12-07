# `services/adk-orchestrator`

Core control-plane microservice (and pure-Go zero-Helm `cmd/bootstrap` CLI) for the **Next-Gen Distributed AIOps Platform**.

## Architecture

- **Ports**: `:8080` (HTTP `/api/v1/*`, A2A v2 Coordinator `/.well-known/agent-card.json` + `/.well-known/agent.json` + `/a2a`, Gitea HMAC `/webhooks/gitea`, Read-Only SRE `/mcp`), `:9090` (Prometheus `/metrics`).
- **Dual-Driver Storage (`internal/store`)**:
  - `sqlite`: Pure-Go `modernc.org/sqlite` (`CGO_ENABLED=0`), `PRAGMA journal_mode=WAL`, `SetMaxOpenConns(1)`, FTS5 + Float32 cosine Reciprocal Rank Fusion (`k=60`).
  - `postgres`: `pgxpool` + `pgvector-go` (`pgxvector.RegisterTypes` in `AfterConnect`), `CREATE EXTENSION IF NOT EXISTS vector;`, `tsvector` + HNSW `<=>` RRF (`k=60`), and `pg_try_advisory_lock`.
  - Validated by shared contract suite `internal/store/store_parity_test.go`.
- **Guardrails & Supply-Chain Policy (`internal/guardrails`)**:
  - Structurally non-forgeable `AuthorizedAction` (unexported cryptographic seal; autonomous `prod` rollback/mutation impossible).
  - Pre-CD Cosign verifier (`IgnoreTlog: true`, public `cosign-pub-key` ONLY, custom CA transport, enforces `@sha256:<64-hex>` digest in `prod`, Trivy `CRITICAL == 0`).
  - DB Migration Rollback Lock (`migrations/*.sql`, `db/migrate/*` → `409 MIGRATION_CONFIRM_REQUIRED`).
  - `10m` rollback cooldown & oscillation circuit breaker (`409 ROLLBACK_COOLDOWN_ACTIVE`).
  - Locked Phase 6 `PolicyEngine` seam.
- **Dual-Provider LLM & Boundary #4 DLP (`internal/llm`)**:
  - `dev` → LM Studio `Qwen 4` via `google.golang.org/adk/v2/model/openaimodel` with **`API: openaimodel.APIChatCompletions`**.
  - `stage` / `prod` → Google Gemini **HARD FAIL-CLOSED** on missing `GEMINI_API_KEY` (never falls back to LM Studio).
  - Wrapped in `DLPBudgetedLLM` (`telemetry.BoundaryLLMPrompt`, `max_tool_calls=8`, `max_llm_turns=6`, `max_tool_output_bytes=4096` middle-truncation, `daily_gemini_usd_cap` → `429 LLM_BUDGET_CAP_REACHED`).
- **Checkpointed Canaries & Pod Failover (`internal/rollout`)**:
  - Locked Phase 6 `WorkflowRunner` interface + Phase 1–5 checkpointed Gateway API runner (`10→50→100` standard; `5→25→50→100` when `risk_score >= 70`), monotonic `events.LeaseManager` fencing tokens, durable `Store` + `aiops_canaries` KV checkpoints for zero-loss pod failover.
- **Stateless-HA `prod` HITL Secret Staging & Chaos Layer 1 (`internal/server`)**:
  - `POST /api/v1/chaos/prod/...` unconditionally returns `403 CHAOS_FORBIDDEN_IN_PROD` before body parsing.
  - `prod` secret writes stage plaintext strictly in unmounted K8s Secret `app-secrets-<repo>-pending-<approval_id>` (never in DB/KV/RAM/logs/spans) and commit cleanly from any replica on HITL approval.
  - Read-Only SRE `POST /mcp` JSON-RPC endpoint (zero mutating tools).
  - 10s heartbeat to `aiops_health/adk-orchestrator` + `nats_raft`, `storage_status`, `backup_status`, `tls_expiry`.
- **Deterministic Executive Reports & Signed Webhooks (`internal/reports`, `internal/notify`)**:
  - JSON & Markdown exporters for `DORA`, `SLO`, `Security/SBOM`, `FinOps`, `Postmortems`, and `AI Eval`.
  - HMAC-SHA256 (`X-AIOps-Signature-256`) Generic Signed Webhook notifier with exponential backoff.
- **Pure-Go Bootstrapper (`cmd/bootstrap`)**:
  - Zero Helm, zero `os/exec`; supports `--domain=<d>`, `--profile=lite|ha`, `--rotate-certs`, `--rotate-ca`, `--dry-run`.

## Quickstart & Verification

```bash
GOWORK=off make -C services/adk-orchestrator help
GOWORK=off make -C services/adk-orchestrator build test lint contract-check
```

## Key Environment Variables

| Variable | Default | Purpose |
| :--- | :--- | :--- |
| `AIOPS_BASE_DOMAIN` | `demo.test` | Dynamic base domain (zero hardcoded domains) |
| `AIOPS_PROFILE` | `lite` | `lite` (SQLite + 1-node NATS) or `ha` (Postgres+pgvector + 3-node NATS) |
| `STORE_DRIVER` | `sqlite` | `sqlite` or `postgres` |
| `POSTGRES_DSN` | `""` | PostgreSQL 17 + `pgvector` DSN (`--profile=ha`) |
| `LMSTUDIO_BASE_URL` | `http://host.docker.internal:1234/v1` | `dev` LM Studio endpoint (`APIChatCompletions`) |
| `GEMINI_API_KEY` | `""` | Required in `stage`/`prod` (hard fail-closed if unset) |
| `AIOPS_DAILY_GEMINI_USD_CAP` | `10.0` | Daily Gemini USD circuit-breaker cap |
| `COSIGN_PUB_KEY_PATH` | `/var/run/secrets/aiops/cosign-pub-key/cosign.pub` | Public Cosign verification key ONLY |

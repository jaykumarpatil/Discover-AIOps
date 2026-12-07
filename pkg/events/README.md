# `pkg/events` — NATS JetStream Event Bus, KV State, CAS Leases & Offline Mock

Shared Go (`1.26`) library providing the canonical NATS JetStream topology, Boundary #2 DLP publish middleware, durable pull consumers, 200-line log tail hydration, CAS fencing-token deploy leases, and a thread-safe in-memory `MemoryMock` for offline unit testing across the Next-Gen Distributed AIOps Platform.

## Architecture Summary

- **Modern JetStream API (`client.go`)**: Uses `github.com/nats-io/nats.go/jetstream` (`jetstream.New(nc)`) exclusively — never legacy `nc.JetStream()`.
- **4 Canonical JetStream Streams (`subjects.go`)**:
  - `AIOPS_EVENTS` (`aiops.events.>` — `MaxAge: 72h`, `MaxBytes: 512 MiB`, includes `WorkspaceSyncFilter = "aiops.events.repos.>"` per R-09)
  - `AIOPS_LOGS` (`aiops.logs.>` — `MaxAge: 6h`, `MaxBytes: 1 GiB` ring buffer)
  - `AIOPS_INCIDENTS` (`aiops.incidents.>` — `MaxAge: 168h`, `MaxBytes: 512 MiB`)
  - `AIOPS_ROLLOUTS` (`aiops.rollouts.>` — `MaxAge: 168h`, `MaxBytes: 256 MiB`)
- **11 Canonical JetStream KV Buckets (`subjects.go`)**:
  - `aiops_health` (TTL `60s`, 7 canonical keys: `adk-orchestrator`, `a2a-sync-agent`, `incident-engine`, `nats_raft`, `storage_status`, `backup_status`, `tls_expiry`)
  - `aiops_repos`, `aiops_deployments`, `aiops_canaries`, `aiops_drift`, `aiops_intercepts` (TTL `60s`), `aiops_approvals` (TTL `15m`), `aiops_sync_trains`, `aiops_incidents`, `aiops_workspace_sync`, `aiops_leases` (TTL `120s`)
- **Boundary #2 DLP + W3C Trace Propagation (`publisher.go`)**:
  - Every `Publish` / `PublishJSON` scrubs payloads through `telemetry.Scrubber.ScrubJSONWithBoundary(telemetry.BoundaryEventBus, ...)` before hitting JetStream or `MemoryMock`.
  - Automatically propagates W3C `traceparent` / `tracestate` / `baggage` headers via `telemetry.InjectTraceContext` and `telemetry.ExtractTraceContext`.
- **Durable Pull Consumers & Log Tailing (`consumer.go`)**:
  - `DefaultConsumerConfig` enforces `AckExplicitPolicy`, `AckWait: 30s`, `MaxDeliver: 5`, `MaxAckPending: 64`.
  - `TailLogs(ctx, subject, limit)` hydrates up to 200 recent log lines from `AIOPS_LOGS` for `ui-dashboard` BFF (`previous=false`).
- **CAS Fencing-Token Leases (`lease.go`)**:
  - `LeaseManager` (`Acquire`, `Renew`, `Release`, `Supersede`, `Get`) over `aiops_leases` using atomic KV `Create`/`Update`/`DeleteRevision` revisions as strictly monotonic fencing tokens (`lease.<env>.<owner>.<repo>` and `train.<sync_train_id>`).
- **Offline Testing (`mock.go`)**:
  - `MemoryMock` implements the complete `Bus`, `Publisher`, `KVStore`, `Consume`, `TailLogs`, and `LeaseManager` contracts in memory with race-free concurrency and deterministic clock injection.

## Environment Variables (Live Client Callers)

| Variable | Default | Description |
| :--- | :--- | :--- |
| `NATS_URL` | `nats://127.0.0.1:4222` (`nats.DefaultURL`) | Passed to `ClientConfig.URL` by calling services |
| `NATS_REPLICAS` | `1` (`lite`) / `3` (`ha`) | Passed to `ClientConfig.Replicas` for `EnsureTopology` |

## Local Quickstart & Verification

```bash
# Show targets
make help

# Build (standalone without root go.work)
GOWORK=off make build

# Run race-enabled unit tests with coverage
GOWORK=off make test

# Run static analysis (golangci-lint or go vet fallback)
GOWORK=off make lint

# Clean coverage artifacts
GOWORK=off make clean
```

## Example Usage (Offline Tests)

```go
mock := events.NewMemoryMock()
defer mock.Close()

_, err := mock.PublishJSON(ctx, events.RepoEventSubject("created"), map[string]string{
    "owner": "admin",
    "repo":  "go-gateway-svc",
})

lease, err := mock.Leases().Acquire(ctx, events.TargetLeaseKey("prod", "admin", "go-gateway-svc"), "orch-1:run-42", 120*time.Second)
```

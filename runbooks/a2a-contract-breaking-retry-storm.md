# Runbook: A2A Contract Breaking Changes, Sync Trains & Retry-Storm Timeouts

- **Runbook ID**: `RB-A2A-006`
- **Scope**: `services/a2a-sync-agent`, `.aiops.yaml`, `openapi.yaml` (`Go <-> Node <-> Java <-> Python`)
- **Signals**: Gitea commit status `aiops/sync-train = pending`, `aiops/timeout-budget = failure`, `HTTP 409 SYNC_TRAIN_BLOCKED`, `HTTP 422 TIMEOUT_BUDGET_VIOLATION`, `aiops_contract_violations_total`

---

## 1. Breaking OpenAPI Contract PR (`SYNC_TRAIN_BLOCKED`)

### Why the PR Is Blocked
When a PR modifies `openapi.yaml` in a provider service (e.g., renaming or removing a required response field in `java-inventory-svc` or `python-ml-risk-svc`):
1. `adk-orchestrator` dispatches A2A task `check_contract_breaking_change` to `a2a-sync-agent`.
2. `a2a-sync-agent` runs `oasdiff` (`diff.NewConfig().WithCheckBreaking()` → `checker.CheckBackwardCompatibility`).
3. Because breaking changes would crash downstream consumers (`node-orders-svc`, `go-gateway-svc`), `a2a-sync-agent`:
   - Posts Gitea commit status `aiops/sync-train = pending` (blocking independent merge with `409 SYNC_TRAIN_BLOCKED`).
   - Mints a `SyncTrain` in `aiops_sync_trains` KV + acquires lock `train.<sync_train_id>` in `aiops_leases`.
   - Opens linked compatibility PRs in every impacted consumer repo via `RepoPROpener`.

### Resolution Procedure
1. Open `/repos/{owner}/{repo}/pipeline` and inspect the **A2A Sync Train Banner**.
2. Review all linked PR diffs (provider + consumers) in Monaco Diff Drawer and confirm `make contract-check` passes on every repo in the train.
3. **Merge & Promote in Kahn's Topological Order** (`POST /api/v1/sync-trains/{train_id}/merge`, then `promote`):
   - **Rollout Order (Providers First)**: `[python-ml-risk-svc, java-inventory-svc] -> [node-orders-svc] -> [go-gateway-svc]`
   - **Rollback Order (Consumers First / Reverse Topological)**: `[go-gateway-svc] -> [node-orders-svc] -> [java-inventory-svc, python-ml-risk-svc]`
4. Note: `stage -> prod` Sync Train promotion ALWAYS requires authenticated HITL approval + Cosign signature + Trivy `CRITICAL == 0` checks on every image digest in the train.

---

## 2. Timeout Budget & Retry-Storm Violation (`TIMEOUT_BUDGET_VIOLATION`)

### Mathematical Invariants Enforced by `a2a-sync-agent`
For every caller-callee edge $U \to D$ declared in `.aiops.yaml`:
$$T_{\text{worst}}(U \to D) = \text{timeout\_ms}_D \times (1 + \text{max\_retries}_D) + (\text{backoff\_ms}_D \times \text{max\_retries}_D)$$

A PR is deterministically blocked (`422 TIMEOUT_BUDGET_VIOLATION`, `aiops/timeout-budget = failure`) if ANY rule fails:
1. **Hard Floor**: `U.inbound_timeout_ms <= D.timeout_ms * D.max_retries`
2. **Headroom Rule**: `U.inbound_timeout_ms < T_worst(U -> D) + 200ms` (for serial calls; `max(T_worst) + 200ms` for parallel fan-out)
3. **Tail-Latency Floor**: `D.timeout_ms < 2 * D.expected_provider_p99_ms` (prevents premature client timeouts during normal p99 latency)
4. **End-to-End Retry Amplification Cap**: Across every directed path $P = (e_1, \dots, e_k)$ in the DAG:
   $$A(P) = \prod_{i=1}^{k} (1 + \text{max\_retries}_{e_i}) \le 4$$
   - *Valid*: `Go -> Node` (`max_retries: 1`) × `Node -> Java` (`max_retries: 1`) = $2 \times 2 = 4 \le 4$.
   - *Blocked*: `max_retries: 2` × `max_retries: 2` = $3 \times 3 = 9 > 4$ (retry storm!).

### Remediation
- Reduce `max_retries` along deep paths (prefer `max_retries: 1` on leaf hops and `0` or `1` on gateway hops) so $A(P) \le 4$.
- Raise caller `inbound_timeout_ms` or tighten downstream `timeout_ms` while keeping `timeout_ms >= 2 * expected_provider_p99_ms`.
- Re-run `make contract-check` locally before pushing.

---

## 3. Runtime Schema Drift in `dev` / `stage`

### VictoriaMetrics PromQL
```promql
# Non-blocking runtime OpenAPI response validation violations
sum by (env, service, route, reason) (increase(aiops_contract_violations_total[15m])) > 0
```
- Runtime validation runs asynchronously in `dev` and `stage` ONLY (`< 0.5ms` p99 overhead, bounded drop-on-full buffer).
- Inspect `route` and `reason` labels on Grafana dashboard `aiops-contract-health` and update either the service serializer or `openapi.yaml` (triggering a Sync Train if breaking).
- Ensure `openapi.yaml` stays within the `kin-openapi`-safe OpenAPI `3.0.3` / `3.1.0` subset (standard `paths` + `components.schemas`; NO `$dynamicRef`, `$dynamicAnchor`, or `components.pathItems`).

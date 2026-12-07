# `pkg/k8s-deployer`

Pure-Go Kubernetes & CNCF Gateway API shared library (`github.com/discover-aiops/aiops/pkg/k8s-deployer`) for the **Next-Gen Distributed AIOps Platform**. Zero Helm binary and zero `os/exec` calls — built exclusively on `k8s.io/client-go` and `sigs.k8s.io/gateway-api`.

## Architecture & Compile-Time Isolation

- **`reader.go` (`ClusterReader`)**: Strictly read-only Kubernetes interface imported by `services/incident-engine` (compile-time AST isolation) and embedded by `ClusterMutator`. `NewReadOnlyClient` and `AsReadOnly` return an unexported wrapper that cannot be type-asserted to `ClusterMutator`.
- **`mutator.go` (`ClusterMutator`)**: Write/mutation interface imported ONLY by `services/adk-orchestrator` (and one-time `cmd/bootstrap`). Enforces:
  - Monotonic `aiops.io/fencing-token` checks (rejecting stale tokens with `ErrStaleFencingToken`).
  - Unconditional `telepresence.getambassador.io/inject-traffic-agent: "disabled"` annotation & `APP_ENV=prod` on every `prod` Deployment pod template.
  - Write-only per-env app secrets (`app-secrets-<repo>`) returning ONLY `SecretFingerprint` (`key`, `sha256_prefix`, `updated_at`, `updated_by` — never plaintext).
  - Stateless-HA `prod` HITL secret staging in unmounted `prod/app-secrets-<repo>-pending-<approval_id>` with TTL GC (`StagePendingProdSecret`, `CommitPendingProdSecret`, `CleanupPendingProdSecret`, `GCExpiredPendingProdSecrets`).
- **`registry.go` (`ClusterRegistry`)**: Locked Phase 6 multi-cluster federation seam (`ReaderForEnv`, `MutatorForEnv`, `ClusterMetadata`) with Phase 1–5 `SingleClusterRegistry` adapter (`dev`/`stage`/`prod`/`aiops`).
- **`tls_ca.go`**: Pure-Go ECDSA P-256 10-year Root CA & 365-day Multi-SAN leaf generator for dynamic `AIOPS_BASE_DOMAIN`, `--rotate-certs` / `--rotate-ca` rotation, idempotent CoreDNS `# BEGIN AIOPS-DOMAIN` rewrite, Kind containerd `hosts.toml` generator, and B-07 Registry Pull Preflight Probe.
- **`rbac.go`**: Pure-Go 5+2 least-privilege ServiceAccounts, namespace-scoped Roles, and RoleBindings (zero `ClusterRole`, read-only `aiops-incident-engine-sa` with zero secrets access, `automountServiceAccountToken: false` zero-RBAC SAs, `gitea`-only `act-runner-builder-sa`, non-prod-only `telepresence-traffic-manager-sa`).
- **`networkpolicy.go`**: Default-deny `prod` ingress policy + contract-synthesized intra-`prod` allow rules from `.aiops.yaml` dependency edges.
- **`gateway.go`**: CNCF Gateway API v1.2 `GatewayClass`, `Gateway` (`traefik/aiops-wildcard-tls`, `allowedRoutes.namespaces.from: All`), infinite-repo `HTTPRoute` (`PathPrefix: /<repo>` + `URLRewrite: ReplacePrefixMatch: /`), and weighted Canary routing.
- **`platform_stack.go`**: Pure-Go deployment builders & applier for platform namespaces, Traefik v3, Gitea (`INSTALL_LOCK=true`), `host`-mode `act_runner`, Dark Mode `openvscode-server` + `workspace-sync` sidecar (`aiops.events.repos.>`), OSS Telepresence (non-prod only), and Cosign keypair split (`gitea/cosign-priv-key` vs `aiops/cosign-pub-key`).
- **`scaling.go`**: HPA (`autoscaling/v2`), PDB (`policy/v1`), `TopologySpreadConstraints`, `PriorityClass`, and B-04-safe `ResourceQuota`/`LimitRange`.
- **`informer_watcher.go`**: Boundary #1 DLP log scrubbing (`ScrubbingReadCloser`, `LogIngestor` single-DLP split to Loki with bounded 6 low-cardinality labels + JetStream `AIOPS_LOGS`), Telepresence-exempt Drift Detector (`StripTelepresenceArtifacts`), active intercept KV sync (`aiops_intercepts`), and `SharedInformerFactory` wrapper.
- **`backup.go`**: Atomic `batch/v1` `CronJob` (`lite`: SQLite `VACUUM INTO`; `ha`: Postgres `pg_dump` + Gitea dump + Root CA SHA-256) and `PublishBackupStatus` (`aiops_health/backup_status`).

## Verification & Local Commands

```bash
GOWORK=off make -C pkg/k8s-deployer help
GOWORK=off make -C pkg/k8s-deployer build
GOWORK=off make -C pkg/k8s-deployer test
GOWORK=off make -C pkg/k8s-deployer lint
GOWORK=off make -C pkg/k8s-deployer clean
```

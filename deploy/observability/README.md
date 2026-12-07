# `deploy/observability` — Dark Mode Observability Data Plane

Autonomous, **100% OSI open-source**, plain-YAML Kubernetes observability bundle for the Next-Gen Distributed AIOps Platform.

---

## Components Deployed (`observability` Namespace)

| Component | Port(s) | Storage / Retention | Key Role |
| :--- | :--- | :--- | :--- |
| **OTel Collector Contrib** | `:4317` (OTLP gRPC), `:4318` (HTTP), `:8889` (`spanmetrics`) | Stateless (`lite`: 1 replica; `ha`: 2 replicas + PDB + `tail_sampling`) | `spanmetrics` connector, defense-in-depth `transform/dlp` scrubber, exporters to Jaeger, Loki, and VictoriaMetrics |
| **Jaeger v2** | `:16686` (UI & `/api/dependencies`), `:4317` (OTLP) | In-memory ring (`max_traces: 100000`) | Distributed trace store & causal service dependency graph for `incident-engine` |
| **VictoriaMetrics** | `:8428` | `10Gi` RWO PVC (Day-1 sized), `30d` retention | Metrics store scraping CoreDNS `:9153`, Traefik, `kube-state-metrics`, OTel `spanmetrics`, and annotated pods across all namespaces |
| **`kube-state-metrics`** | `:8080`, `:8081` | Stateless (read-only ClusterRole) | Exports K8s Deployment, Pod, CrashLoopBackOff, HPA, and PDB state |
| **Grafana Loki** | `:3100`, `:9096` | `10Gi` RWO PVC (Day-1 sized), `14d` (`336h`) retention | Indexed historical logs with strict low-cardinality labels `{env, owner, repo, pod, container, level}` (never `trace_id` as label) |
| **Grafana OSS** | `:3000` (`https://grafana.<AIOPS_BASE_DOMAIN>`) | GitOps-provisioned datasources & 4 Dark Mode dashboards | Dark Mode default, `SameSite=none; Secure`, dynamic `frame-ancestors 'self' https://ui.<AIOPS_BASE_DOMAIN>`, randomized `grafana-admin-secret` |

---

## GitOps-Provisioned Dashboards (Canonical UIDs)

1. **`aiops-rollout-progress`** — *AIOps Rollout & Platform Progress* (Canary weights, DORA, Sync Trains, Dual-LLM latency & USD spend, DLP redactions)
2. **`aiops-loki-logs`** — *Multi-Repo Log & Trace Explorer (Loki)* (`{env, owner, repo, pod, level}` filters + `trace_id` Derived Field → Jaeger)
3. **`aiops-network-traffic`** — *Network & East-West Traffic Monitor* (Jaeger Node Graph, OTel `spanmetrics`, Traefik, CoreDNS `:9153`, Synthetic DNS/TCP/TLS)
4. **`aiops-contract-health`** — *Service-to-Service Contract Health* (`aiops_contract_violations_total`, CDCT pass rate, retry amplification $A(P) \le 4$, Sync Trains)

---

## Security Prerequisites Before `make apply`

Grafana never ships default credentials. Provision `observability/grafana-admin-secret` via `cmd/bootstrap` (or manually with a random 32-byte password):

```bash
kubectl create namespace observability --dry-run=client -o yaml | kubectl apply -f -
kubectl -n observability create secret generic grafana-admin-secret \
  --from-literal=admin-user=aiops-admin \
  --from-literal=admin-password="$(openssl rand -base64 32)"
```

---

## Local Commands (100% Offline Validation Supported)

```bash
# Render manifests for a custom domain and optional StorageClass
make build AIOPS_BASE_DOMAIN=ops.example.local AIOPS_STORAGE_CLASS= AIOPS_PROFILE=lite

# Render HA profile (enables OTel tail_sampling + 2 replicas + PDB)
make build AIOPS_BASE_DOMAIN=ops.example.local AIOPS_PROFILE=ha

# Offline validation (YAML, K8s client dry-run, Grafana JSON, UIDs, PromQL/LogQL, DLP/CSP invariants)
make test
make lint

# Apply rendered manifests to a live cluster
make apply AIOPS_BASE_DOMAIN=ops.example.local

# Remove rendered artifacts
make clean
```

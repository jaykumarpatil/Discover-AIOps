# Runbook: Kubernetes GitOps Drift, `NetworkPolicy`, CoreDNS & Telepresence Boundaries

- **Runbook ID**: `RB-K8S-005`
- **Scope**: Kubernetes (`dev`, `stage`, `prod`, `aiops`, `observability`, `traefik`), Gateway API `HTTPRoute`, CoreDNS `:9153`, TLS CA, OSS Telepresence
- **Signals**: `aiops_drift` KV, `aiops_intercepts` KV, `aiops_synthetic_up`, `aiops_tls_cert_expiry_days`, `coredns_dns_responses_total{rcode="NXDOMAIN|SERVFAIL"}`

---

## 1. GitOps Drift Triage (`aiops_drift` KV)

### Common Drift Causes
1. Out-of-band `kubectl scale`, `kubectl edit`, or `kubectl set image` mutating live `Deployment` / `HTTPRoute` state vs. Git `k8s/{env}/` manifests.
2. **False-Positive Check — Telepresence in `dev` / `stage`**:
   - When an engineer runs `telepresence intercept <svc> -n dev`, Telepresence injects a `traffic-agent` sidecar, `traffic-*`/`tel-*` volumes, and `telepresence.getambassador.io/*` annotations.
   - `pkg/k8s-deployer/informer_watcher.go` **MUST strip** these fields before computing drift, and instead display the magenta **"Intercepted -> Local Machine"** badge from `aiops_intercepts` KV.
   - If drift fires during an active `dev`/`stage` intercept, verify the informer's Telepresence exemption filter rather than reconciling away the developer's intercept!
3. **Blank / Detached Repo Check**:
   - Repos in `state="blank"` or `state="detached"` MUST have drift and SLO alerts paused (`Paused / N/A`).

### Remediation
- Inspect the side-by-side live-vs-Git diff in the UI Drift Modal (`/` or `/{env}`).
- In `dev`/`stage`: trigger `POST /api/v1/repos/{owner}/{repo}/envs/{env}/drift/reconcile` (acquires `aiops_leases` fencing token and re-applies Git manifest via Server-Side Apply).
- In `prod`: reconcile ONLY after operator review & HITL confirmation (`Bearer` + `X-Operator-ID` + live `resourceVersion`).

---

## 2. `prod` `NetworkPolicy` & Telepresence Wall

### Expected `prod` Policy Posture (Invariant #5)
- `prod` namespace enforces **default-deny ingress** `NetworkPolicy`.
- Allowed ingress edges are **contract-synthesized** from `.aiops.yaml` `dependencies[]`:
  1. `traefik` namespace → public app port.
  2. `observability` namespace → `/metrics` (or `/actuator/prometheus`).
  3. `aiops` namespace (`incident-engine`) → internal admin profiler port (`:6060`, `:3002`, `:8082`, `:8001`).
  4. Declared intra-`prod` polyglot edges (`go-gateway-svc -> node-orders-svc, java-inventory-svc`; `node-orders-svc -> java-inventory-svc, python-ml-risk-svc`).
- Cross-namespace traffic from `dev`/`stage` into `prod` is kernel-dropped.
- Every `prod` Deployment stamps `telepresence.getambassador.io/inject-traffic-agent: "disabled"` and Traffic Manager holds **zero** `prod` RBAC.

### Triage When Legitimate `prod` Calls Fail With Connection Timeout
1. Verify the caller-callee edge is declared in `.aiops.yaml` `dependencies[]`.
2. Check that `SyncContractNetworkPolicy` reconciled the `NetworkPolicy` in `prod` after the latest A2A Sync Train merge.
3. Confirm target Service port matches `.aiops.yaml` `service.port` (never the internal `admin_port`).

---

## 3. 3-Hop DNS, CoreDNS & Self-Signed TLS CA Triage

### VictoriaMetrics PromQL
```promql
# CoreDNS SERVFAIL / NXDOMAIN spike
sum by (rcode) (rate(coredns_dns_responses_total{rcode=~"SERVFAIL|NXDOMAIN"}[5m]))

# Synthetic endpoint down or TLS certificate expiring within 30 days
aiops_synthetic_up == 0
aiops_tls_cert_expiry_days < 30
```

### Checklist Across All 3 Hops
1. **Hop 1 (Host)**: Confirm `/etc/hosts` maps `127.0.0.1` to `gitea`, `ui`, `code`, `grafana`, `dev`, `stage`, `prod` under `${AIOPS_BASE_DOMAIN}` and `~/.docker/certs.d/gitea.${AIOPS_BASE_DOMAIN}/ca.crt` exists.
2. **Hop 2 (Pods / Kaniko)**: Verify `kube-system/coredns` contains the `# BEGIN AIOPS-DOMAIN` rewrite rule pointing to `traefik.traefik.svc.cluster.local` and pods mount `aiops-root-ca-pub`.
3. **Hop 3 (Kind Node containerd)**: If pods show `ImagePullBackOff` with `x509: certificate signed by unknown authority` or DNS lookup failure for `gitea.${AIOPS_BASE_DOMAIN}`, run `make trust-registry AIOPS_BASE_DOMAIN=<domain>` to install `hosts.toml` + `ca.crt` on all Kind nodes.
4. **TLS Expiry (`< 30d`)**: Run `cmd/bootstrap --domain=<domain> --rotate-certs` to re-issue the 365-day multi-SAN leaf cert in `traefik/aiops-wildcard-tls` with zero-downtime Traefik reload.

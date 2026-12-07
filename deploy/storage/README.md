# `deploy/storage` — Messaging & Persistence Data Plane

Autonomous, **100% OSI open-source**, plain-YAML Kubernetes manifests for **NATS JetStream** (`lite` 1-node and `ha` 3-node Raft) and **PostgreSQL 17 + `pgvector`** (`ha`).

---

## Unified Cluster Service DNS

Both `lite` and `ha` profiles expose identical in-cluster DNS endpoints so control-plane microservices switch cleanly with zero code changes:

| Service | Unified DNS Endpoint | Namespace | Storage / Topology |
| :--- | :--- | :---: | :--- |
| **NATS JetStream (`lite`)** | `nats.messaging.svc.cluster.local:4222` (monitor `:8222`) | `messaging` | 1-node StatefulSet, `5Gi` RWO PVC (Day-1 sized) |
| **NATS JetStream (`ha`)** | `nats.messaging.svc.cluster.local:4222` (cluster `:6222`, monitor `:8222`) | `messaging` | 3-node Raft StatefulSet, `5Gi` RWO PVC/replica, `PodDisruptionBudget (minAvailable: 2)`, `podAntiAffinity` & `TopologySpreadConstraints` |
| **PostgreSQL 17 + `pgvector`** | `postgres.storage.svc.cluster.local:5432` | `storage` | `pgvector/pgvector:pg17` StatefulSet, `10Gi` RWO PVC (Day-1 sized), `PodDisruptionBudget`, init SQL `CREATE EXTENSION IF NOT EXISTS vector;` |

---

## Security Prerequisites (`ha` Profile)

PostgreSQL credentials are never hardcoded in YAML manifests. Provision `storage/postgres-credentials` via `cmd/bootstrap` (or manually before `make apply AIOPS_PROFILE=ha`):

```bash
kubectl create namespace storage --dry-run=client -o yaml | kubectl apply -f -
kubectl -n storage create secret generic postgres-credentials \
  --from-literal=username=aiops \
  --from-literal=password="$(openssl rand -base64 32)"
```

---

## Local Commands (100% Offline Validation Supported)

```bash
# Render lite profile (1-node NATS JetStream)
make build AIOPS_PROFILE=lite AIOPS_STORAGE_CLASS=

# Render ha profile (3-node Raft NATS + PostgreSQL 17 + pgvector)
make build AIOPS_PROFILE=ha AIOPS_STORAGE_CLASS=

# Validate both lite & ha profiles offline (PyYAML schema + kubectl client dry-run)
make test
make lint

# Apply rendered manifests to the active cluster
make apply AIOPS_PROFILE=ha

# Remove rendered artifacts
make clean
```

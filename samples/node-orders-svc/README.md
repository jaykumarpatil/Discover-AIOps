# node-orders-svc

Independent Node `22` / TypeScript (`Fastify`) polyglot sample orders microservice for the **Next-Gen Distributed AIOps Platform**.

## Architecture

```text
go-gateway-svc (:8080)
  └── node-orders-svc (:3001 public, :3002 internal V8 sampling profiler)
        ├── POST /inventory/reserve  ──► java-inventory-svc (:8081)
        └── POST /risk/score         ──► python-ml-risk-svc (:8000)
```

- **Public HTTP (`:3001`)**: `GET /livez`, `GET /readyz`, `GET /metrics`, `GET /openapi.yaml`, `GET /orders`, `POST /orders`, `GET /orders/:id`.
- **Internal Admin (`:3002`)**: `GET /debug/heap` combining `node:v8` `getHeapStatistics()` and bounded sampling `HeapProfiler` via `node:inspector/promises` (never stop-the-world heap snapshots). Never routed via Traefik `HTTPRoute`.
- **Observability**: OpenTelemetry JS SDK propagating W3C `traceparent` + `baggage` and `prom-client` `/metrics`.
- **Runtime Contract Drift (`dev`/`stage` only)**: Non-blocking asynchronous `ajv` response schema validator incrementing `aiops_contract_violations_total`.
- **3-Layer `prod` Chaos Exclusion (Layer 2)**: `/chaos/{error,500,latency,leak,oom,crash,reset}` routes are **only registered when `APP_ENV !== "prod"`**. In `prod`, all `/chaos/*` endpoints return `404`.
- **Relative Links**: All hypermedia links and OpenAPI server URLs are relative for CNCF Gateway API `ReplacePrefixMatch: /`.

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `APP_ENV` | `dev` | Environment (`dev`, `stage`, `prod`). Controls chaos route mounting and runtime validator. |
| `PORT` | `3001` | Public Fastify HTTP port. |
| `ADMIN_PORT` | `3002` | Cluster-internal `/debug/heap` admin port. |
| `INVENTORY_SERVICE_URL` | `http://java-inventory-svc:8081` | Downstream `java-inventory-svc` base URL. |
| `RISK_SERVICE_URL` | `http://python-ml-risk-svc:8000` | Downstream `python-ml-risk-svc` base URL. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | *(empty)* | Optional OTLP HTTP collector endpoint. |

## Local Quickstart & Verification

```bash
make help
make build
make test
make lint
make contract-check
```

# go-gateway-svc

Independent Go `1.26` polyglot sample API gateway microservice for the **Next-Gen Distributed AIOps Platform**.

## Architecture

```text
Traefik Gateway (https://{dev,stage,prod}.<domain>/go-gateway-svc/)
  └── go-gateway-svc (:8080 public, :6060 internal pprof admin)
        ├── GET  /inventory/{sku}  ──► java-inventory-svc (:8081)
        └── GET/POST /orders       ──► node-orders-svc (:3001)
```

- **Public HTTP (`:8080`)**: `GET /livez`, `GET /readyz`, `GET /metrics`, `GET /openapi.yaml`, `GET /api/orders`, `POST /api/checkout`.
- **Internal Admin (`:6060`)**: Mutex-guarded `/debug/pprof/*` (CPU profile capped at `5s`). Never exposed via Traefik `HTTPRoute`.
- **Observability**: OpenTelemetry Go SDK (`otelhttp`) propagating W3C `traceparent` + `baggage` and Prometheus `/metrics`.
- **Runtime Contract Drift (`dev`/`stage` only)**: Non-blocking asynchronous `kin-openapi` (`openapi3filter`) response validator incrementing `aiops_contract_violations_total`.
- **3-Layer `prod` Chaos Exclusion (Layer 2)**: `/chaos/{error,500,latency,leak,oom,crash,reset}` routes are **only registered when `APP_ENV != "prod"`**. In `prod`, all `/chaos/*` endpoints return `404`.
- **Relative Links**: All hypermedia links and OpenAPI server URLs are relative for CNCF Gateway API `ReplacePrefixMatch: /`.

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `APP_ENV` | `dev` | Environment (`dev`, `stage`, `prod`). Controls chaos route mounting and runtime validator. |
| `HTTP_ADDR` | `:8080` | Public HTTP listener address. |
| `ADMIN_ADDR` | `:6060` | Cluster-internal `pprof` admin listener address. |
| `ORDERS_SERVICE_URL` | `http://node-orders-svc:3001` | Downstream `node-orders-svc` base URL. |
| `INVENTORY_SERVICE_URL` | `http://java-inventory-svc:8081` | Downstream `java-inventory-svc` base URL. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | *(empty)* | Optional OTLP gRPC collector endpoint (`otel-collector.observability.svc.cluster.local:4317`). |

## Local Quickstart & Verification

```bash
make help
make build
make test
make lint
make contract-check
```

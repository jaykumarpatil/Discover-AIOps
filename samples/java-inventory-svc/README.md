# java-inventory-svc

Independent polyglot leaf inventory microservice (`Java 21` / `Spring Boot 3.4+`) for the **Next-Gen Distributed AIOps Platform**.

## Architecture

- **Role**: Leaf provider invoked by both `go-gateway-svc` and `node-orders-svc`.
- **Java 21 Bytecode Parity (B-08)**: `pom.xml` enforces `<maven.compiler.release>21</maven.compiler.release>` so Maven compiles clean Java 21 bytecode even on Java 25/26 developer hosts.
- **Public Port (`:8081`)**:
  - `GET /livez` — liveness probe
  - `GET /readyz` — readiness probe
  - `GET /inventory/{sku}` — fetch stock and pricing with relative `_links` and W3C `traceparent` trace propagation
  - `POST /inventory/reserve` — reserve stock quantity for an order (`200`, `400`, `404`, `409`)
  - `GET|POST /chaos/{error,500,latency,memory,oom}` — **ONLY registered when `APP_ENV != "prod"`** via `@Conditional(NonProdCondition.class)` (returns `404` when `APP_ENV=prod`)
- **Cluster-Internal Management Port (`:8082`)** *(never exposed via Gateway API `HTTPRoute`)*:
  - `GET /actuator/prometheus` — Micrometer Prometheus metrics including `jvm_memory_used_bytes` (for FinOps JVM right-sizing), `jvm_gc_pause_seconds`, and `aiops_contract_violations_total`
  - `GET /actuator/threaddump` — Actuator JSON thread dump for unified polyglot profiling (`actuator_threaddump`)
  - `GET /actuator/health` — internal management health
- **Runtime Contract Validation**: In `dev` and `stage`, `OpenApiContractValidationFilter` validates JSON responses asynchronously against `openapi.yaml` using Atlassian `swagger-request-validator-core` and increments `aiops_contract_violations_total`.

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `APP_ENV` | `dev` | Environment (`dev`, `stage`, `prod`). `prod` excludes `/chaos/*` and runtime response validation beans. |
| `SERVICE_NAME` | `java-inventory-svc` | OpenTelemetry and Micrometer service tag. |
| `PORT` | `8081` | Public HTTP listener port. |
| `ADMIN_PORT` | `8082` | Internal Actuator management port (`management.server.port`). |
| `OPENAPI_SPEC_PATH` | `openapi.yaml` | Path to `openapi.yaml` used by the non-blocking response validator. |

## Local Quickstart & Verification

```bash
make help
make build
make test
make lint
make contract-check
```

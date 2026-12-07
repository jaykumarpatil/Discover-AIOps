# python-ml-risk-svc

Independent polyglot leaf ML risk-scoring microservice (`Python 3.12+` / `FastAPI` / `uvicorn`) for the **Next-Gen Distributed AIOps Platform**.

## Architecture

- **Role**: Leaf provider invoked by `node-orders-svc` (`go-gateway-svc -> node-orders-svc -> python-ml-risk-svc`).
- **Public Port (`:8000`)**:
  - `GET /livez` — liveness probe
  - `GET /readyz` — readiness probe
  - `GET /metrics` — Prometheus metrics (`http_requests_total`, `http_request_duration_seconds`, `risk_scores_evaluated_total`, `aiops_contract_violations_total`)
  - `POST /risk/score` — deterministic ML-style risk scoring with relative `_links` and W3C `traceparent` trace propagation
  - `GET|POST /chaos/{error,500,latency,memory,oom}` — **ONLY registered when `APP_ENV != "prod"`** (returns `404` when `APP_ENV=prod`)
- **Cluster-Internal Admin Port (`:8001`)** *(never exposed via Gateway API `HTTPRoute`)*:
  - `GET /debug/memory` — stdlib `tracemalloc.start(5)` top-20 `file:line` allocations + `gc.get_stats()` JSON snapshot
  - `GET /livez` — internal admin health
- **Runtime Contract Validation**: In `dev` and `stage`, a non-blocking bounded response validator validates responses against `openapi.yaml` and increments `aiops_contract_violations_total`.

## Environment Variables

| Variable | Default | Description |
| :--- | :--- | :--- |
| `APP_ENV` | `dev` | Environment (`dev`, `stage`, `prod`). `prod` disables `/chaos/*` registration and runtime schema validator. |
| `SERVICE_NAME` | `python-ml-risk-svc` | OpenTelemetry and Prometheus service identifier. |
| `PORT` | `8000` | Public HTTP listener port. |
| `ADMIN_PORT` | `8001` | Internal profiler admin port (`/debug/memory`). |
| `TRACEMALLOC_FRAMES` | `5` | Bounded stack-frame depth for `tracemalloc` (`< 3%` overhead). |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | `""` | Optional OTLP collector endpoint. |

## Local Quickstart & Verification

```bash
make help
make build
make test
make lint
make contract-check
```

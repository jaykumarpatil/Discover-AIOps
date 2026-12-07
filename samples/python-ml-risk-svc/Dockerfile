# syntax=docker/dockerfile:1.7
FROM python:3.12-slim AS builder

COPY --from=ghcr.io/astral-sh/uv:0.5.11 /uv /usr/local/bin/uv

WORKDIR /app
ENV UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PYTHON_DOWNLOADS=never

COPY pyproject.toml README.md .aiops.yaml openapi.yaml ./
COPY src ./src

RUN uv sync --no-dev --no-editable

FROM python:3.12-slim AS runtime

RUN groupadd --gid 1000 appuser \
    && useradd --uid 1000 --gid 1000 --create-home --shell /usr/sbin/nologin appuser

WORKDIR /app

COPY --from=builder --chown=1000:1000 /app/.venv /app/.venv
COPY --from=builder --chown=1000:1000 /app/openapi.yaml /app/openapi.yaml
COPY --from=builder --chown=1000:1000 /app/.aiops.yaml /app/.aiops.yaml

ENV PATH="/app/.venv/bin:$PATH" \
    PYTHONUNBUFFERED=1 \
    APP_ENV=prod \
    PORT=8000 \
    ADMIN_PORT=8001 \
    OPENAPI_SPEC_PATH=/app/openapi.yaml

USER 1000:1000

EXPOSE 8000 8001

ENTRYPOINT ["python", "-m", "python_ml_risk_svc.main"]

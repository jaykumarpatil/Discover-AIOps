"""Main FastAPI application for python-ml-risk-svc."""

from __future__ import annotations

import time
from collections.abc import Awaitable, Callable
from typing import Any

from fastapi import FastAPI, Request, Response
from fastapi.responses import PlainTextResponse
from opentelemetry import trace
from opentelemetry.trace import SpanKind
from prometheus_client import CONTENT_TYPE_LATEST, generate_latest
from pydantic import BaseModel, Field

from python_ml_risk_svc.chaos import create_chaos_router
from python_ml_risk_svc.config import Settings
from python_ml_risk_svc.contract_validator import OpenAPIResponseValidator
from python_ml_risk_svc.metrics import ServiceMetrics
from python_ml_risk_svc.risk_model import evaluate_order_risk
from python_ml_risk_svc.telemetry import (
    current_trace_id,
    emit_structured_log,
    extract_trace_context,
    init_telemetry,
)


class RiskScoreRequest(BaseModel):
    order_id: str = Field(..., min_length=1)
    customer_id: str = Field(..., min_length=1)
    amount: float = Field(..., ge=0.0)
    currency: str = Field(default="USD")
    sku: str | None = Field(default=None)
    quantity: int = Field(default=1, ge=1)
    country: str = Field(default="US")


def create_app(
    settings: Settings | None = None,
    metrics: ServiceMetrics | None = None,
) -> FastAPI:
    """Create the public FastAPI app. Chaos routes are excluded when APP_ENV=prod."""
    cfg = settings or Settings.from_env()
    svc_metrics = metrics or ServiceMetrics()
    init_telemetry(cfg.service_name, cfg.app_env)
    tracer = trace.get_tracer(cfg.service_name)

    app = FastAPI(
        title="Python ML Risk Service",
        version="1.0.0",
        openapi_url="/openapi.json",
    )

    validator: OpenAPIResponseValidator | None = None
    if not cfg.is_prod:
        validator = OpenAPIResponseValidator(
            cfg.openapi_spec_path,
            env=cfg.app_env,
            service_name=cfg.service_name,
            metrics=svc_metrics,
        )

    app.state.settings = cfg
    app.state.metrics = svc_metrics
    app.state.contract_validator = validator

    @app.middleware("http")
    async def observability_and_contract_middleware(
        request: Request,
        call_next: Callable[[Request], Awaitable[Response]],
    ) -> Response:
        start = time.perf_counter()
        parent_ctx = extract_trace_context(request.headers)
        route_path = request.url.path

        with tracer.start_as_current_span(
            f"{request.method} {route_path}",
            context=parent_ctx,
            kind=SpanKind.SERVER,
        ) as span:
            span.set_attribute("http.method", request.method)
            span.set_attribute("http.route", route_path)
            span.set_attribute("deployment.environment", cfg.app_env)

            response = await call_next(request)
            elapsed = time.perf_counter() - start
            span.set_attribute("http.status_code", response.status_code)

            svc_metrics.http_requests_total.labels(
                service=cfg.service_name,
                env=cfg.app_env,
                method=request.method,
                route=route_path,
                status=str(response.status_code),
            ).inc()
            svc_metrics.http_request_duration_seconds.labels(
                service=cfg.service_name,
                env=cfg.app_env,
                method=request.method,
                route=route_path,
            ).observe(elapsed)

            if (
                validator is not None
                and validator.has_schema(request.method, route_path, response.status_code)
            ):
                body_chunks = [chunk async for chunk in response.body_iterator]
                body_bytes = b"".join(body_chunks)
                # Non-blocking bounded enqueue + immediate async drain
                if validator.enqueue(request.method, route_path, response.status_code, body_bytes):
                    validator.drain_now()
                return Response(
                    content=body_bytes,
                    status_code=response.status_code,
                    headers=dict(response.headers),
                    media_type=response.media_type,
                )

            return response

    @app.get("/livez")
    async def livez() -> dict[str, str]:
        return {
            "status": "ok",
            "service": cfg.service_name,
            "env": cfg.app_env,
        }

    @app.get("/readyz")
    async def readyz() -> dict[str, Any]:
        return {
            "status": "ready",
            "service": cfg.service_name,
            "env": cfg.app_env,
            "model_loaded": True,
        }

    @app.get("/metrics")
    async def prometheus_metrics() -> PlainTextResponse:
        data = generate_latest(svc_metrics.registry)
        return PlainTextResponse(content=data.decode("utf-8"), media_type=CONTENT_TYPE_LATEST)

    @app.post("/risk/score")
    async def score_risk(payload: RiskScoreRequest) -> dict[str, Any]:
        evaluation = evaluate_order_risk(
            order_id=payload.order_id,
            customer_id=payload.customer_id,
            amount=payload.amount,
            currency=payload.currency,
            sku=payload.sku,
            quantity=payload.quantity,
            country=payload.country,
        )
        svc_metrics.risk_scores_total.labels(
            service=cfg.service_name,
            env=cfg.app_env,
            risk_level=evaluation.risk_level,
        ).inc()

        trace_id = current_trace_id()
        emit_structured_log(
            "info",
            "risk_score_computed",
            service=cfg.service_name,
            env=cfg.app_env,
            extra={
                "order_id": payload.order_id,
                "risk_score": evaluation.risk_score,
                "risk_level": evaluation.risk_level,
                "approved": evaluation.approved,
            },
        )

        return {
            "order_id": payload.order_id,
            "risk_score": evaluation.risk_score,
            "risk_level": evaluation.risk_level,
            "approved": evaluation.approved,
            "model_version": evaluation.model_version,
            "factors": evaluation.factors,
            "trace_id": trace_id,
            "_links": {
                "self": "./risk/score",
                "readyz": "./readyz",
            },
        }

    # Layer 2 Prod Chaos Exclusion: NEVER register /chaos/* routes when APP_ENV == "prod"
    if not cfg.is_prod:
        app.include_router(create_chaos_router())

    return app

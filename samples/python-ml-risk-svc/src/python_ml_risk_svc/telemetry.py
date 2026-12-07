"""OpenTelemetry setup and W3C traceparent helpers."""

from __future__ import annotations

import json
import logging
from collections.abc import Mapping
from datetime import UTC, datetime

from opentelemetry import propagate, trace
from opentelemetry.baggage.propagation import W3CBaggagePropagator
from opentelemetry.context import Context
from opentelemetry.propagators.composite import CompositePropagator
from opentelemetry.sdk.resources import Resource
from opentelemetry.sdk.trace import TracerProvider
from opentelemetry.trace.propagation.tracecontext import TraceContextTextMapPropagator

logger = logging.getLogger("python_ml_risk_svc")

_TRACER_INITIALIZED = False


def init_telemetry(service_name: str, app_env: str) -> TracerProvider:
    """Initialize OpenTelemetry TracerProvider with W3C TraceContext + Baggage propagation."""
    global _TRACER_INITIALIZED

    propagate.set_global_textmap(
        CompositePropagator(
            [
                TraceContextTextMapPropagator(),
                W3CBaggagePropagator(),
            ]
        )
    )

    if not _TRACER_INITIALIZED:
        resource = Resource.create(
            {
                "service.name": service_name,
                "deployment.environment": app_env,
                "service.language": "python",
            }
        )
        provider = TracerProvider(resource=resource)
        trace.set_tracer_provider(provider)
        _TRACER_INITIALIZED = True
        return provider

    existing = trace.get_tracer_provider()
    if isinstance(existing, TracerProvider):
        return existing
    provider = TracerProvider(resource=Resource.create({"service.name": service_name}))
    trace.set_tracer_provider(provider)
    return provider


def extract_trace_context(headers: Mapping[str, str]) -> Context:
    """Extract W3C traceparent/tracestate/baggage context from inbound HTTP headers."""
    carrier = {k.lower(): v for k, v in headers.items()}
    return propagate.extract(carrier=carrier)


def current_trace_id() -> str:
    """Return active 32-character lowercase hex OTel trace_id, or zeroes if invalid."""
    span = trace.get_current_span()
    ctx = span.get_span_context()
    if ctx and ctx.is_valid:
        return f"{ctx.trace_id:032x}"
    return "0" * 32


def emit_structured_log(
    level: str,
    message: str,
    *,
    service: str,
    env: str,
    extra: dict[str, object] | None = None,
) -> None:
    """Emit structured JSON log line carrying trace_id (never as a Loki stream label)."""
    payload: dict[str, object] = {
        "ts": datetime.now(UTC).isoformat(),
        "level": level.lower(),
        "service": service,
        "env": env,
        "trace_id": current_trace_id(),
        "msg": message,
    }
    if extra:
        payload.update(extra)
    logger.info(json.dumps(payload, separators=(",", ":")))

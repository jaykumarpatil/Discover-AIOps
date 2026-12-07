"""Non-prod chaos fault injection router (NEVER mounted when APP_ENV=prod)."""

from __future__ import annotations

import asyncio
from threading import Lock

from fastapi import APIRouter, Query
from fastapi.responses import JSONResponse
from opentelemetry import trace
from opentelemetry.trace import Status, StatusCode

MAX_LATENCY_MS = 10_000
MAX_ALLOC_MB = 64

_MEMORY_LOCK = Lock()
_ALLOCATED_CHUNKS: list[bytearray] = []


def clear_chaos_memory() -> int:
    """Release all chaos-allocated memory buffers and return count cleared."""
    with _MEMORY_LOCK:
        count = len(_ALLOCATED_CHUNKS)
        _ALLOCATED_CHUNKS.clear()
        return count


def create_chaos_router() -> APIRouter:
    """Build chaos injection endpoints for dev/stage environments only."""
    router = APIRouter(prefix="/chaos", tags=["chaos"])

    @router.api_route("/error", methods=["GET", "POST"])
    @router.api_route("/500", methods=["GET", "POST"])
    async def inject_error(
        message: str = Query(default="Injected chaos HTTP 500 failure"),
    ) -> JSONResponse:
        span = trace.get_current_span()
        span.set_status(Status(StatusCode.ERROR, message))
        return JSONResponse(
            status_code=500,
            content={
                "chaos": "error",
                "detail": message,
            },
        )

    @router.api_route("/latency", methods=["GET", "POST"])
    async def inject_latency(
        ms: int = Query(default=200, ge=0, le=MAX_LATENCY_MS),
    ) -> JSONResponse:
        await asyncio.sleep(ms / 1000.0)
        return JSONResponse(
            status_code=200,
            content={
                "chaos": "latency",
                "injected_ms": ms,
            },
        )

    @router.api_route("/memory", methods=["GET", "POST"])
    @router.api_route("/oom", methods=["GET", "POST"])
    async def inject_memory(
        mb: int = Query(default=4, ge=0, le=MAX_ALLOC_MB),
        clear: bool = Query(default=False),
    ) -> JSONResponse:
        if clear:
            cleared = clear_chaos_memory()
            return JSONResponse(
                status_code=200,
                content={
                    "chaos": "memory",
                    "action": "cleared",
                    "cleared_chunks": cleared,
                    "retained_mb": 0,
                },
            )

        with _MEMORY_LOCK:
            current_mb = sum(len(chunk) for chunk in _ALLOCATED_CHUNKS) // (1024 * 1024)
            alloc_mb = min(mb, max(0, MAX_ALLOC_MB - current_mb))
            if alloc_mb > 0:
                chunk = bytearray(alloc_mb * 1024 * 1024)
                # Touch every 4 KiB page so memory is visibly accounted in tracemalloc
                for offset in range(0, len(chunk), 4096):
                    chunk[offset] = 1
                _ALLOCATED_CHUNKS.append(chunk)
            retained_mb = sum(len(chunk) for chunk in _ALLOCATED_CHUNKS) // (1024 * 1024)

        return JSONResponse(
            status_code=200,
            content={
                "chaos": "memory",
                "action": "allocated",
                "allocated_mb": alloc_mb,
                "retained_mb": retained_mb,
            },
        )

    return router

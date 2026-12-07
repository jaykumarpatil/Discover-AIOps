"""Cluster-internal admin profiler server (:8001) exposing /debug/memory via tracemalloc + gc."""

from __future__ import annotations

import gc
import os
import tracemalloc
from datetime import UTC, datetime
from typing import Any

from fastapi import FastAPI

from python_ml_risk_svc.config import Settings


def ensure_tracemalloc_started(frames: int = 5) -> None:
    """Start stdlib tracemalloc with bounded frame depth (default 5, <3% overhead)."""
    if not tracemalloc.is_tracing():
        tracemalloc.start(max(1, frames))


def capture_memory_profile(settings: Settings) -> dict[str, Any]:
    """Capture bounded top-20 tracemalloc file:line hotspots and GC stats."""
    ensure_tracemalloc_started(settings.tracemalloc_frames)
    snapshot = tracemalloc.take_snapshot()
    stats = snapshot.statistics("lineno")[:20]
    current_bytes, peak_bytes = tracemalloc.get_traced_memory()
    total_size = max(current_bytes, sum(stat.size for stat in stats), 1)

    top_hotspots: list[dict[str, Any]] = []
    summary_lines: list[str] = []
    for stat in stats:
        frame = stat.traceback[0] if stat.traceback else None
        symbol = f"{frame.filename}:{frame.lineno}" if frame else "unknown:0"
        pct = round((stat.size / total_size) * 100.0, 2)
        top_hotspots.append(
            {
                "symbol": symbol,
                "metric": "alloc_bytes",
                "pct": pct,
                "size_bytes": stat.size,
                "count": stat.count,
            }
        )
        summary_lines.append(f"{symbol} size={stat.size}B count={stat.count} ({pct}%)")

    raw_summary = "\n".join(summary_lines)[:4000]
    gc_stats = gc.get_stats()

    return {
        "language": "python",
        "source": "tracemalloc",
        "pod": os.getenv("HOSTNAME", settings.service_name),
        "captured_at": datetime.now(UTC).isoformat(),
        "heap_used_bytes": current_bytes,
        "traced_current_bytes": current_bytes,
        "traced_peak_bytes": peak_bytes,
        "tracemalloc_frames": tracemalloc.get_traceback_limit(),
        "top_hotspots": top_hotspots,
        "gc_stats": gc_stats,
        "raw_summary": raw_summary,
    }


def create_admin_app(settings: Settings | None = None) -> FastAPI:
    """Create the cluster-internal admin FastAPI application (never publicly routed)."""
    cfg = settings or Settings.from_env()
    ensure_tracemalloc_started(cfg.tracemalloc_frames)

    admin_app = FastAPI(
        title="python-ml-risk-svc internal admin",
        version="1.0.0",
        docs_url=None,
        redoc_url=None,
        openapi_url=None,
    )

    @admin_app.get("/livez")
    async def admin_livez() -> dict[str, str]:
        return {"status": "ok", "service": cfg.service_name, "role": "admin"}

    @admin_app.get("/debug/memory")
    async def debug_memory() -> dict[str, Any]:
        return capture_memory_profile(cfg)

    return admin_app

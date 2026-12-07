"""Tests for internal admin profiler (:8001 /debug/memory via tracemalloc + gc)."""

from __future__ import annotations

from fastapi.testclient import TestClient

from python_ml_risk_svc.admin import create_admin_app
from python_ml_risk_svc.config import Settings


def test_admin_debug_memory_returns_tracemalloc_snapshot() -> None:
    admin_app = create_admin_app(Settings(app_env="dev", tracemalloc_frames=5))
    client = TestClient(admin_app)

    resp = client.get("/debug/memory")
    assert resp.status_code == 200
    body = resp.json()

    assert body["language"] == "python"
    assert body["source"] == "tracemalloc"
    assert body["tracemalloc_frames"] <= 5
    assert isinstance(body["heap_used_bytes"], int)
    assert isinstance(body["top_hotspots"], list)
    assert len(body["top_hotspots"]) <= 20
    assert isinstance(body["gc_stats"], list)
    assert len(body["gc_stats"]) >= 1
    assert len(body["raw_summary"]) <= 4000

"""Layer 2 3-Layer prod Chaos Exclusion tests: /chaos/* returns 404 in prod, works in dev/stage."""

from __future__ import annotations

import pytest
from fastapi.testclient import TestClient

from python_ml_risk_svc.app import create_app
from python_ml_risk_svc.chaos import clear_chaos_memory
from python_ml_risk_svc.config import Settings
from python_ml_risk_svc.metrics import ServiceMetrics


@pytest.mark.parametrize("env_value", ["prod", "PROD", "Prod"])
@pytest.mark.parametrize(
    "path",
    ["/chaos/error", "/chaos/500", "/chaos/latency", "/chaos/memory", "/chaos/oom"],
)
def test_chaos_routes_return_404_in_prod(env_value: str, path: str) -> None:
    app = create_app(Settings(app_env=env_value), ServiceMetrics())
    client = TestClient(app)

    assert client.get(path).status_code == 404
    assert client.post(path).status_code == 404


@pytest.mark.parametrize("env_value", ["dev", "stage"])
def test_chaos_routes_work_in_non_prod(env_value: str) -> None:
    app = create_app(Settings(app_env=env_value), ServiceMetrics())
    client = TestClient(app)

    err_resp = client.post("/chaos/error")
    assert err_resp.status_code == 500
    assert err_resp.json()["chaos"] == "error"

    lat_resp = client.post("/chaos/latency?ms=5")
    assert lat_resp.status_code == 200
    assert lat_resp.json()["injected_ms"] == 5

    mem_resp = client.post("/chaos/memory?mb=1")
    assert mem_resp.status_code == 200
    assert mem_resp.json()["retained_mb"] >= 1

    clear_resp = client.post("/chaos/memory?clear=true")
    assert clear_resp.status_code == 200
    assert clear_resp.json()["retained_mb"] == 0
    clear_chaos_memory()

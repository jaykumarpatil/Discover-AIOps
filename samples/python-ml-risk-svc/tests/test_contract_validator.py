"""Tests for runtime OpenAPI response validator incrementing aiops_contract_violations_total."""

from __future__ import annotations

import json

from fastapi.testclient import TestClient

from python_ml_risk_svc.app import create_app
from python_ml_risk_svc.config import Settings
from python_ml_risk_svc.contract_validator import OpenAPIResponseValidator
from python_ml_risk_svc.metrics import ServiceMetrics


def test_valid_response_records_zero_violations() -> None:
    metrics = ServiceMetrics()
    app = create_app(Settings(app_env="dev"), metrics)
    client = TestClient(app)

    resp = client.post(
        "/risk/score",
        json={
            "order_id": "ord-200",
            "customer_id": "cust-200",
            "amount": 120.0,
        },
    )
    assert resp.status_code == 200
    metrics_text = client.get("/metrics").text
    assert "aiops_contract_violations_total{" not in metrics_text


def test_invalid_response_increments_contract_violations_counter() -> None:
    settings = Settings(app_env="stage")
    metrics = ServiceMetrics()
    validator = OpenAPIResponseValidator(
        settings.openapi_spec_path,
        env="stage",
        service_name=settings.service_name,
        metrics=metrics,
    )

    # Deliberately omit required fields to simulate schema drift
    drifted_payload = json.dumps({"order_id": "ord-broken"}).encode("utf-8")
    ok = validator.validate_now("POST", "/risk/score", 200, drifted_payload)
    assert ok is False

    app = create_app(settings, metrics)
    client = TestClient(app)
    metrics_text = client.get("/metrics").text
    assert "aiops_contract_violations_total{" in metrics_text
    assert 'route="/risk/score"' in metrics_text
    assert 'env="stage"' in metrics_text


def test_validator_disabled_in_prod() -> None:
    app = create_app(Settings(app_env="prod"), ServiceMetrics())
    assert app.state.contract_validator is None

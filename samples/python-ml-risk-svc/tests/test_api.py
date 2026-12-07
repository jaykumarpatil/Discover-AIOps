"""Core API, W3C traceparent propagation, and Prometheus metrics tests."""

from __future__ import annotations

from fastapi.testclient import TestClient

from python_ml_risk_svc.app import create_app
from python_ml_risk_svc.config import Settings
from python_ml_risk_svc.metrics import ServiceMetrics


def test_health_and_readiness_endpoints() -> None:
    app = create_app(Settings(app_env="dev"), ServiceMetrics())
    client = TestClient(app)

    livez = client.get("/livez")
    assert livez.status_code == 200
    assert livez.json() == {
        "status": "ok",
        "service": "python-ml-risk-svc",
        "env": "dev",
    }

    readyz = client.get("/readyz")
    assert readyz.status_code == 200
    assert readyz.json()["status"] == "ready"
    assert readyz.json()["model_loaded"] is True


def test_risk_score_low_and_high_risk_with_w3c_traceparent() -> None:
    app = create_app(Settings(app_env="dev"), ServiceMetrics())
    client = TestClient(app)

    expected_trace_id = "4bf92f3577b34da6a3ce929d0e0e4736"
    headers = {
        "traceparent": f"00-{expected_trace_id}-00f067aa0ba902b7-01",
    }

    low_resp = client.post(
        "/risk/score",
        json={
            "order_id": "ord-100",
            "customer_id": "cust-1",
            "amount": 49.99,
            "currency": "USD",
            "sku": "SKU-BOOK-01",
            "quantity": 1,
            "country": "US",
        },
        headers=headers,
    )
    assert low_resp.status_code == 200
    low_body = low_resp.json()
    assert low_body["order_id"] == "ord-100"
    assert low_body["risk_level"] == "low"
    assert low_body["approved"] is True
    assert low_body["trace_id"] == expected_trace_id
    # All hypermedia links MUST be relative
    assert low_body["_links"]["self"].startswith("./")
    assert low_body["_links"]["readyz"].startswith("./")

    high_resp = client.post(
        "/risk/score",
        json={
            "order_id": "ord-999",
            "customer_id": "cust-2",
            "amount": 9500.0,
            "currency": "USD",
            "sku": "GIFT-CARD-1000",
            "quantity": 10,
            "country": "XX",
        },
        headers=headers,
    )
    assert high_resp.status_code == 200
    high_body = high_resp.json()
    assert high_body["risk_level"] == "high"
    assert high_body["approved"] is False
    assert high_body["risk_score"] >= 70.0


def test_prometheus_metrics_endpoint() -> None:
    app = create_app(Settings(app_env="dev"), ServiceMetrics())
    client = TestClient(app)

    client.get("/livez")
    resp = client.get("/metrics")
    assert resp.status_code == 200
    assert "http_requests_total" in resp.text
    assert "http_request_duration_seconds" in resp.text

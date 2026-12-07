"""Prometheus metrics definitions for python-ml-risk-svc."""

from __future__ import annotations

from prometheus_client import CollectorRegistry, Counter, Histogram


class ServiceMetrics:
    """Encapsulates Prometheus metrics so unit tests can use isolated registries."""

    def __init__(self, registry: CollectorRegistry | None = None) -> None:
        self.registry = registry or CollectorRegistry()
        self.http_requests_total = Counter(
            "http_requests_total",
            "Total HTTP requests handled by python-ml-risk-svc",
            ["service", "env", "method", "route", "status"],
            registry=self.registry,
        )
        self.http_request_duration_seconds = Histogram(
            "http_request_duration_seconds",
            "HTTP request latency in seconds",
            ["service", "env", "method", "route"],
            registry=self.registry,
        )
        self.risk_scores_total = Counter(
            "risk_scores_evaluated_total",
            "Total risk scores computed by risk_level",
            ["service", "env", "risk_level"],
            registry=self.registry,
        )
        self.contract_violations_total = Counter(
            "aiops_contract_violations_total",
            "Total runtime OpenAPI response contract violations detected in dev/stage",
            ["env", "service", "method", "route", "status", "reason"],
            registry=self.registry,
        )

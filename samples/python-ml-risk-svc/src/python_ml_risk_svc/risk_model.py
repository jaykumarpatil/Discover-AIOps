"""Deterministic ML-style risk scoring engine for orders."""

from __future__ import annotations

import hashlib
from dataclasses import dataclass

HIGH_RISK_COUNTRIES = {"XX", "KP", "IR", "SY"}
ELEVATED_RISK_COUNTRIES = {"NG", "RU", "VE"}


@dataclass(frozen=True)
class RiskEvaluation:
    risk_score: float
    risk_level: str
    approved: bool
    model_version: str
    factors: list[str]


def evaluate_order_risk(
    *,
    order_id: str,
    customer_id: str,
    amount: float,
    currency: str = "USD",
    sku: str | None = None,
    quantity: int = 1,
    country: str = "US",
) -> RiskEvaluation:
    """Compute a deterministic risk score (0..100) with explainable risk factors."""
    score = 5.0
    factors: list[str] = []

    if amount >= 5000.0:
        score += 45.0
        factors.append("high_order_value")
    elif amount >= 1000.0:
        score += 20.0
        factors.append("elevated_order_value")
    elif amount >= 250.0:
        score += 8.0
        factors.append("moderate_order_value")

    if quantity >= 20:
        score += 20.0
        factors.append("bulk_quantity")
    elif quantity >= 5:
        score += 8.0
        factors.append("multi_unit_order")

    country_code = country.strip().upper()
    if country_code in HIGH_RISK_COUNTRIES:
        score += 40.0
        factors.append("restricted_country")
    elif country_code in ELEVATED_RISK_COUNTRIES:
        score += 18.0
        factors.append("elevated_geo_risk")

    if currency.strip().upper() not in {"USD", "EUR", "GBP", "CAD"}:
        score += 6.0
        factors.append("non_primary_currency")

    if sku and sku.upper().startswith("GIFT-"):
        score += 15.0
        factors.append("digital_gift_sku")

    # Deterministic behavioral jitter derived from customer_id (0.0..5.0)
    digest = hashlib.sha256(f"{customer_id}:{order_id}".encode()).digest()
    score += round((digest[0] / 255.0) * 5.0, 2)

    bounded = round(min(100.0, max(0.0, score)), 2)

    if bounded >= 70.0:
        level = "high"
        approved = False
    elif bounded >= 35.0:
        level = "medium"
        approved = True
    else:
        level = "low"
        approved = True

    if not factors:
        factors.append("baseline_low_risk")

    return RiskEvaluation(
        risk_score=bounded,
        risk_level=level,
        approved=approved,
        model_version="risk-gbdt-v1.0",
        factors=factors,
    )

"""Runtime configuration for python-ml-risk-svc."""

from __future__ import annotations

import os
from dataclasses import dataclass
from pathlib import Path


def _default_openapi_path() -> Path:
    env_path = os.getenv("OPENAPI_SPEC_PATH")
    if env_path:
        return Path(env_path)
    # Repo root relative to src/python_ml_risk_svc/config.py
    candidate = Path(__file__).resolve().parents[2] / "openapi.yaml"
    if candidate.exists():
        return candidate
    return Path("openapi.yaml")


@dataclass(frozen=True)
class Settings:
    service_name: str = "python-ml-risk-svc"
    app_env: str = "dev"
    host: str = "0.0.0.0"
    port: int = 8000
    admin_port: int = 8001
    openapi_spec_path: Path = _default_openapi_path()
    otel_endpoint: str = ""
    tracemalloc_frames: int = 5

    @property
    def is_prod(self) -> bool:
        return self.app_env.strip().lower() == "prod"

    @classmethod
    def from_env(cls) -> Settings:
        return cls(
            service_name=os.getenv("SERVICE_NAME", "python-ml-risk-svc"),
            app_env=os.getenv("APP_ENV", "dev"),
            host=os.getenv("HOST", "0.0.0.0"),
            port=int(os.getenv("PORT", "8000")),
            admin_port=int(os.getenv("ADMIN_PORT", "8001")),
            openapi_spec_path=_default_openapi_path(),
            otel_endpoint=os.getenv("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
            tracemalloc_frames=int(os.getenv("TRACEMALLOC_FRAMES", "5")),
        )

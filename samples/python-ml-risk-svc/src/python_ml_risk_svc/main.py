"""Entrypoint launching both public (:8000) and internal admin (:8001) uvicorn servers."""

from __future__ import annotations

import asyncio
import logging

import uvicorn

from python_ml_risk_svc.admin import create_admin_app, ensure_tracemalloc_started
from python_ml_risk_svc.app import create_app
from python_ml_risk_svc.config import Settings


async def serve() -> None:
    logging.basicConfig(level=logging.INFO, format="%(message)s")
    settings = Settings.from_env()
    ensure_tracemalloc_started(settings.tracemalloc_frames)

    public_app = create_app(settings)
    admin_app = create_admin_app(settings)

    public_server = uvicorn.Server(
        uvicorn.Config(
            public_app,
            host=settings.host,
            port=settings.port,
            log_level="info",
            access_log=False,
        )
    )
    admin_server = uvicorn.Server(
        uvicorn.Config(
            admin_app,
            host=settings.host,
            port=settings.admin_port,
            log_level="warning",
            access_log=False,
        )
    )

    await asyncio.gather(public_server.serve(), admin_server.serve())


def main() -> None:
    asyncio.run(serve())


if __name__ == "__main__":
    main()

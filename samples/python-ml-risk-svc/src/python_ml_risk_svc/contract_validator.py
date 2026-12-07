"""Non-blocking runtime OpenAPI response schema validator for dev/stage."""

from __future__ import annotations

import asyncio
import copy
import json
from pathlib import Path
from typing import Any

import yaml
from jsonschema import Draft7Validator, ValidationError

from python_ml_risk_svc.metrics import ServiceMetrics


def _resolve_refs(schema: Any, root: dict[str, Any], seen: set[str] | None = None) -> Any:
    """Resolve local JSON Pointer $ref definitions within openapi.yaml."""
    if seen is None:
        seen = set()
    if isinstance(schema, list):
        return [_resolve_refs(item, root, seen) for item in schema]
    if not isinstance(schema, dict):
        return schema

    if "$ref" in schema:
        ref = str(schema["$ref"])
        if ref.startswith("#/") and ref not in seen:
            target: Any = root
            for part in ref[2:].split("/"):
                if isinstance(target, dict) and part in target:
                    target = target[part]
                else:
                    return {}
            return _resolve_refs(copy.deepcopy(target), root, seen | {ref})
        return {}

    return {k: _resolve_refs(v, root, seen) for k, v in schema.items()}


class OpenAPIResponseValidator:
    """Validates HTTP JSON responses against openapi.yaml without blocking requests."""

    def __init__(
        self,
        spec_path: Path,
        *,
        env: str,
        service_name: str,
        metrics: ServiceMetrics,
        max_queue_size: int = 256,
    ) -> None:
        self.env = env
        self.service_name = service_name
        self.metrics = metrics
        self._validators: dict[tuple[str, str, str], Draft7Validator] = {}
        self._queue: asyncio.Queue[tuple[str, str, int, bytes]] = asyncio.Queue(
            maxsize=max_queue_size
        )
        self._load_spec(spec_path)

    def _load_spec(self, spec_path: Path) -> None:
        if not spec_path.exists():
            return
        raw = yaml.safe_load(spec_path.read_text(encoding="utf-8"))
        if not isinstance(raw, dict):
            return
        paths = raw.get("paths", {})
        if not isinstance(paths, dict):
            return

        for route, path_item in paths.items():
            if not isinstance(path_item, dict):
                continue
            for method, operation in path_item.items():
                if method.lower() not in {"get", "post", "put", "patch", "delete"}:
                    continue
                if not isinstance(operation, dict):
                    continue
                responses = operation.get("responses", {})
                if not isinstance(responses, dict):
                    continue
                for status_code, resp_spec in responses.items():
                    if not isinstance(resp_spec, dict):
                        continue
                    content = resp_spec.get("content", {})
                    if not isinstance(content, dict):
                        continue
                    json_content = content.get("application/json", {})
                    if not isinstance(json_content, dict):
                        continue
                    schema = json_content.get("schema")
                    if isinstance(schema, dict):
                        resolved = _resolve_refs(schema, raw)
                        key = (method.upper(), str(route), str(status_code))
                        self._validators[key] = Draft7Validator(resolved)

    def has_schema(self, method: str, route: str, status_code: int) -> bool:
        return (method.upper(), route, str(status_code)) in self._validators

    def validate_now(self, method: str, route: str, status_code: int, body: bytes) -> bool:
        """Synchronously validate a response body and record violations."""
        validator = self._validators.get((method.upper(), route, str(status_code)))
        if validator is None:
            return True
        try:
            payload = json.loads(body.decode("utf-8"))
        except Exception:
            self.metrics.contract_violations_total.labels(
                env=self.env,
                service=self.service_name,
                method=method.upper(),
                route=route,
                status=str(status_code),
                reason="invalid_json",
            ).inc()
            return False

        try:
            validator.validate(payload)
        except ValidationError as exc:
            reason = exc.validator or "schema_mismatch"
            self.metrics.contract_violations_total.labels(
                env=self.env,
                service=self.service_name,
                method=method.upper(),
                route=route,
                status=str(status_code),
                reason=str(reason),
            ).inc()
            return False

        return True

    def enqueue(self, method: str, route: str, status_code: int, body: bytes) -> bool:
        """Non-blocking bounded enqueue; drops on full buffer to avoid latency impact."""
        if not self.has_schema(method, route, status_code):
            return False
        try:
            self._queue.put_nowait((method, route, status_code, body))
            return True
        except asyncio.QueueFull:
            return False

    def drain_now(self) -> int:
        """Drain queued items synchronously (useful for background tasks and tests)."""
        processed = 0
        while not self._queue.empty():
            try:
                method, route, status_code, body = self._queue.get_nowait()
            except asyncio.QueueEmpty:
                break
            self.validate_now(method, route, status_code, body)
            self._queue.task_done()
            processed += 1
        return processed

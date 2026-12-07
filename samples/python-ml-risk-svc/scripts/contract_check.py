"""Contract verification script for python-ml-risk-svc (.aiops.yaml, openapi.yaml, k8s/)."""

from __future__ import annotations

import sys
from pathlib import Path
from typing import Any

import yaml

REPO_ROOT = Path(__file__).resolve().parents[1]
FORBIDDEN_OPENAPI_KEYS = {"$dynamicRef", "$dynamicAnchor", "pathItems"}


def _walk_forbidden(node: Any, path: str = "$") -> list[str]:
    violations: list[str] = []
    if isinstance(node, dict):
        for key, value in node.items():
            if key in FORBIDDEN_OPENAPI_KEYS:
                violations.append(f"Forbidden OpenAPI 3.1 construct '{key}' at {path}")
            violations.extend(_walk_forbidden(value, f"{path}.{key}"))
    elif isinstance(node, list):
        for idx, item in enumerate(node):
            violations.extend(_walk_forbidden(item, f"{path}[{idx}]"))
    return violations


def validate_aiops_yaml() -> list[str]:
    errors: list[str] = []
    path = REPO_ROOT / ".aiops.yaml"
    if not path.exists():
        return ["Missing .aiops.yaml"]
    data = yaml.safe_load(path.read_text(encoding="utf-8"))
    if not isinstance(data, dict):
        return [".aiops.yaml must be a YAML mapping"]

    if data.get("apiVersion") != "aiops.io/v1alpha1":
        errors.append(".aiops.yaml apiVersion must be aiops.io/v1alpha1")

    svc = data.get("service", {})
    for field in ("name", "language", "port", "admin_port", "profiler_source", "timeout_ms"):
        if field not in svc or svc[field] in (None, ""):
            errors.append(f".aiops.yaml service.{field} is required")

    if svc.get("language") != "python":
        errors.append(".aiops.yaml service.language must be 'python'")
    if svc.get("profiler_source") != "tracemalloc":
        errors.append(".aiops.yaml service.profiler_source must be 'tracemalloc'")

    if data.get("dependencies") != []:
        errors.append(".aiops.yaml dependencies must be [] for leaf provider")

    slo = data.get("slo", {})
    if not isinstance(slo.get("availability_target"), (int, float)):
        errors.append(".aiops.yaml slo.availability_target must be numeric")
    if not isinstance(slo.get("p99_latency_ms"), (int, float)):
        errors.append(".aiops.yaml slo.p99_latency_ms must be numeric")

    migrations = data.get("migrations", {})
    if not isinstance(migrations.get("paths"), list) or not migrations.get("rollback_policy"):
        errors.append(".aiops.yaml migrations.paths and rollback_policy are required")

    return errors


def validate_openapi_yaml() -> list[str]:
    errors: list[str] = []
    path = REPO_ROOT / "openapi.yaml"
    if not path.exists():
        return ["Missing openapi.yaml"]
    spec = yaml.safe_load(path.read_text(encoding="utf-8"))
    if not isinstance(spec, dict):
        return ["openapi.yaml must be a YAML mapping"]

    version = str(spec.get("openapi", ""))
    if not (version.startswith("3.0.") or version.startswith("3.1.")):
        errors.append(f"Unsupported openapi version: {version}")

    errors.extend(_walk_forbidden(spec))

    for server in spec.get("servers", []):
        url = str(server.get("url", ""))
        if url.startswith("http://") or url.startswith("https://") or url.startswith("/"):
            errors.append(f"OpenAPI server url must be relative, got: {url!r}")

    paths = spec.get("paths", {})
    for required_path in ("/livez", "/readyz", "/risk/score"):
        if required_path not in paths:
            errors.append(f"openapi.yaml missing required path {required_path}")

    components = spec.get("components", {})
    schemas = components.get("schemas", {}) if isinstance(components, dict) else {}
    if not isinstance(schemas, dict) or "RiskScoreResponse" not in schemas:
        errors.append("openapi.yaml must define components.schemas.RiskScoreResponse")

    return errors


def validate_k8s_manifests() -> list[str]:
    errors: list[str] = []
    prod_deploy = REPO_ROOT / "k8s" / "prod" / "deployment.yaml"
    if not prod_deploy.exists():
        return ["Missing k8s/prod/deployment.yaml"]

    raw_text = prod_deploy.read_text(encoding="utf-8")
    if "demo.test" in raw_text:
        errors.append("k8s/prod/deployment.yaml must not hardcode demo.test")

    doc = yaml.safe_load(raw_text)
    annotations = (
        doc.get("spec", {})
        .get("template", {})
        .get("metadata", {})
        .get("annotations", {})
    )
    if annotations.get("telepresence.getambassador.io/inject-traffic-agent") != "disabled":
        errors.append(
            "k8s/prod/deployment.yaml must set "
            'telepresence.getambassador.io/inject-traffic-agent: "disabled"'
        )

    pod_sec = (
        doc.get("spec", {})
        .get("template", {})
        .get("spec", {})
        .get("securityContext", {})
    )
    if pod_sec.get("runAsNonRoot") is not True:
        errors.append("k8s/prod/deployment.yaml must set runAsNonRoot: true")

    return errors


def main() -> int:
    all_errors = [
        *validate_aiops_yaml(),
        *validate_openapi_yaml(),
        *validate_k8s_manifests(),
    ]
    if all_errors:
        for err in all_errors:
            print(f"CONTRACT ERROR: {err}", file=sys.stderr)
        return 1
    print("OK: .aiops.yaml, openapi.yaml (kin-openapi subset), and k8s/prod invariants valid.")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())

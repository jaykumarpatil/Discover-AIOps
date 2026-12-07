#!/usr/bin/env python3
"""Offline validator & linter for deploy/observability manifests, dashboards, and PromQL/LogQL."""

from __future__ import annotations

import argparse
import json
import os
import re
import sys
from pathlib import Path
from typing import Any

import yaml


ROOT = Path(__file__).resolve().parent.parent
MANIFESTS_DIR = ROOT / "manifests"
DASHBOARDS_DIR = ROOT / "dashboards"

EXPECTED_DASHBOARD_UIDS = {
    "aiops-rollout-progress",
    "aiops-loki-logs",
    "aiops-network-traffic",
    "aiops-contract-health",
}
VALID_DATASOURCE_UIDS = {"victoriametrics", "loki", "jaeger"}
FORBIDDEN_CLI = "he" + "lm"
DEFAULT_DOMAIN_LITERAL = "demo" + ".test"


def check_balanced_delimiters(expr: str) -> bool:
    stack: list[str] = []
    pairs = {")": "(", "]": "[", "}": "{"}
    in_quote: str | None = None
    escaped = False
    for ch in expr:
        if escaped:
            escaped = False
            continue
        if ch == "\\" and in_quote:
            escaped = True
            continue
        if in_quote:
            if ch == in_quote:
                in_quote = None
            continue
        if ch in ('"', "'", "`"):
            in_quote = ch
        elif ch in "([{":
            stack.append(ch)
        elif ch in ")]}":
            if not stack or stack[-1] != pairs[ch]:
                return False
            stack.pop()
    return in_quote is None and not stack


def check_source_invariants(errors: list[str]) -> None:
    # Zero forbidden chart tool references across deploy/observability
    for path in sorted(ROOT.rglob("*")):
        if not path.is_file() or "build" in path.parts or path.name == "validate.py":
            continue
        text = path.read_text(encoding="utf-8", errors="ignore")
        if re.search(rf"\b{FORBIDDEN_CLI}\b", text, flags=re.IGNORECASE):
            errors.append(f"{path.relative_to(ROOT)}: forbidden '{FORBIDDEN_CLI}' reference found")

    # Zero hardcoded default domain in manifests/ or dashboards/
    for folder in (MANIFESTS_DIR, DASHBOARDS_DIR):
        for path in sorted(folder.rglob("*")):
            if not path.is_file():
                continue
            text = path.read_text(encoding="utf-8")
            if DEFAULT_DOMAIN_LITERAL in text:
                errors.append(f"{path.relative_to(ROOT)}: hardcoded '{DEFAULT_DOMAIN_LITERAL}' literal found")
            if path.suffix in (".yaml", ".yml") and "\t" in text:
                errors.append(f"{path.relative_to(ROOT)}: YAML contains tab characters")


def validate_dashboards(errors: list[str]) -> None:
    found_uids: set[str] = set()
    for path in sorted(DASHBOARDS_DIR.glob("*.json")):
        try:
            dash = json.loads(path.read_text(encoding="utf-8"))
        except json.JSONDecodeError as exc:
            errors.append(f"{path.name}: invalid JSON: {exc}")
            continue

        uid = dash.get("uid")
        if not uid:
            errors.append(f"{path.name}: missing dashboard uid")
        else:
            found_uids.add(uid)
            if path.stem != uid:
                errors.append(f"{path.name}: filename stem '{path.stem}' does not match uid '{uid}'")

        if dash.get("style") != "dark":
            errors.append(f"{path.name}: dashboard style must be 'dark'")

        panels = dash.get("panels", [])
        if not panels:
            errors.append(f"{path.name}: dashboard must define at least one panel")

        for panel in panels:
            ds = panel.get("datasource", {})
            ds_uid = ds.get("uid") if isinstance(ds, dict) else None
            if ds_uid not in VALID_DATASOURCE_UIDS:
                errors.append(f"{path.name}: panel '{panel.get('title')}' references unknown datasource uid '{ds_uid}'")
            for target in panel.get("targets", []):
                expr = target.get("expr")
                if expr is not None:
                    if not isinstance(expr, str) or not expr.strip():
                        errors.append(f"{path.name}: empty query expression in panel '{panel.get('title')}'")
                    elif not check_balanced_delimiters(expr):
                        errors.append(f"{path.name}: unbalanced delimiters in expression: {expr}")
                    if ds_uid == "loki" and re.search(r"\{[^}]*\btrace_id\s*=~?", expr):
                        errors.append(f"{path.name}: Loki query uses trace_id as stream label (forbidden): {expr}")

    missing = EXPECTED_DASHBOARD_UIDS - found_uids
    if missing:
        errors.append(f"Missing required Grafana dashboard UIDs: {sorted(missing)}")


def validate_rendered_manifests(rendered_dir: Path, domain: str, profile: str, errors: list[str]) -> None:
    yaml_files = sorted(rendered_dir.glob("*.yaml"))
    if not yaml_files:
        errors.append(f"No rendered YAML files found in {rendered_dir}")
        return

    docs: list[dict[str, Any]] = []
    for path in yaml_files:
        raw = path.read_text(encoding="utf-8")
        if "${AIOPS_" in raw:
            errors.append(f"{path.name}: unexpanded AIOPS template placeholder found")
        for doc in yaml.safe_load_all(raw):
            if doc is None:
                continue
            if not isinstance(doc, dict):
                errors.append(f"{path.name}: YAML document is not a mapping")
                continue
            for req in ("apiVersion", "kind", "metadata"):
                if req not in doc:
                    errors.append(f"{path.name}: missing required top-level field '{req}'")
            if not doc.get("metadata", {}).get("name"):
                errors.append(f"{path.name}: missing metadata.name")
            docs.append(doc)

    # Check required resources
    kinds_names = {(d.get("kind"), d.get("metadata", {}).get("name")) for d in docs}
    required = {
        ("Namespace", "observability"),
        ("ResourceQuota", "observability-quota"),
        ("LimitRange", "observability-limits"),
        ("Deployment", "otel-collector"),
        ("Deployment", "jaeger"),
        ("Service", "jaeger-query"),
        ("StatefulSet", "victoriametrics"),
        ("Deployment", "kube-state-metrics"),
        ("StatefulSet", "loki"),
        ("Deployment", "grafana"),
        ("HTTPRoute", "route-grafana"),
        ("ConfigMap", "grafana-datasources"),
        ("ConfigMap", "grafana-dashboards"),
    }
    for item in sorted(required):
        if item not in kinds_names:
            errors.append(f"Missing required resource {item[0]}/{item[1]}")

    if profile == "ha" and ("PodDisruptionBudget", "otel-collector-pdb") not in kinds_names:
        errors.append("HA profile missing PodDisruptionBudget/otel-collector-pdb")

    # Deep checks on specific manifests
    for doc in docs:
        kind = doc.get("kind")
        name = doc.get("metadata", {}).get("name")

        if kind in ("Deployment", "StatefulSet"):
            pod_spec = doc["spec"]["template"]["spec"]
            sec = pod_spec.get("securityContext", {})
            if sec.get("runAsNonRoot") is not True:
                errors.append(f"{kind}/{name}: pod securityContext.runAsNonRoot must be true")
            for c in pod_spec.get("containers", []):
                if not c.get("resources", {}).get("requests") or not c.get("resources", {}).get("limits"):
                    errors.append(f"{kind}/{name} container {c.get('name')}: missing resource requests/limits")

        if kind == "StatefulSet" and name in ("victoriametrics", "loki"):
            vcts = doc["spec"].get("volumeClaimTemplates", [])
            if not vcts:
                errors.append(f"StatefulSet/{name}: missing volumeClaimTemplates")
            else:
                spec = vcts[0]["spec"]
                if spec.get("accessModes") != ["ReadWriteOnce"]:
                    errors.append(f"StatefulSet/{name}: PVC accessModes must be ['ReadWriteOnce']")
                if spec.get("resources", {}).get("requests", {}).get("storage") != "10Gi":
                    errors.append(f"StatefulSet/{name}: PVC storage must be sized 10Gi Day 1")

        if kind == "ConfigMap" and name == "otel-collector-config":
            cfg = yaml.safe_load(doc["data"]["config.yaml"])
            if "spanmetrics" not in cfg.get("connectors", {}):
                errors.append("otel-collector: missing spanmetrics connector")
            if "transform/dlp" not in cfg.get("processors", {}):
                errors.append("otel-collector: missing transform/dlp processor")
            exporters = cfg.get("exporters", {})
            for exp in ("otlp/jaeger", "otlphttp/loki", "prometheusremotewrite/victoriametrics"):
                if exp not in exporters:
                    errors.append(f"otel-collector: missing exporter '{exp}'")
            if profile == "ha" and "tail_sampling" not in cfg.get("processors", {}):
                errors.append("otel-collector HA profile: missing tail_sampling processor")

        if kind == "ConfigMap" and name == "loki-config":
            cfg = yaml.safe_load(doc["data"]["loki-config.yaml"])
            ret = cfg.get("limits_config", {}).get("retention_period", "")
            if ret != "336h":
                errors.append(f"loki-config: expected 336h (14d) retention_period, got '{ret}'")
            index_attrs = []
            for rule in cfg.get("limits_config", {}).get("otlp_config", {}).get("resource_attributes", {}).get("attributes_config", []):
                if rule.get("action") == "index_label":
                    index_attrs.extend(rule.get("attributes", []))
            if "trace_id" in index_attrs:
                errors.append("loki-config: trace_id MUST NEVER be an index_label")
            if set(index_attrs) != {"env", "owner", "repo", "pod", "container", "level"}:
                errors.append(f"loki-config: unexpected index labels: {index_attrs}")

        if kind == "ConfigMap" and name == "grafana-datasources":
            ds_cfg = yaml.safe_load(doc["data"]["datasources.yaml"])
            ds_by_uid = {d["uid"]: d for d in ds_cfg.get("datasources", [])}
            if set(ds_by_uid.keys()) != VALID_DATASOURCE_UIDS:
                errors.append(f"grafana-datasources: expected {VALID_DATASOURCE_UIDS}, got {set(ds_by_uid.keys())}")
            else:
                derived = ds_by_uid["loki"].get("jsonData", {}).get("derivedFields", [])
                if not any(df.get("datasourceUid") == "jaeger" and "trace_id" in df.get("matcherRegex", "") for df in derived):
                    errors.append("grafana-datasources: Loki datasource missing trace_id -> jaeger Derived Field")

        if kind == "Deployment" and name == "grafana":
            c = doc["spec"]["template"]["spec"]["containers"][0]
            env_map = {e["name"]: e for e in c.get("env", [])}
            expected_env = {
                "GF_USERS_DEFAULT_THEME": "dark",
                "GF_USERS_ALLOW_SIGN_UP": "false",
                "GF_SECURITY_ALLOW_EMBEDDING": "true",
                "GF_SECURITY_COOKIE_SAMESITE": "none",
                "GF_SECURITY_COOKIE_SECURE": "true",
                "GF_SECURITY_CONTENT_SECURITY_POLICY": "true",
            }
            for k, v in expected_env.items():
                if env_map.get(k, {}).get("value") != v:
                    errors.append(f"grafana: env {k} must equal '{v}'")
            csp = env_map.get("GF_SECURITY_CONTENT_SECURITY_POLICY_TEMPLATE", {}).get("value", "")
            expected_frame = f"frame-ancestors 'self' https://ui.{domain}"
            if expected_frame not in csp:
                errors.append(f"grafana: CSP template missing '{expected_frame}'")
            for cred in ("GF_SECURITY_ADMIN_USER", "GF_SECURITY_ADMIN_PASSWORD"):
                ref = env_map.get(cred, {}).get("valueFrom", {}).get("secretKeyRef", {})
                if ref.get("name") != "grafana-admin-secret":
                    errors.append(f"grafana: {cred} must come from secretKeyRef grafana-admin-secret")
                if "value" in env_map.get(cred, {}):
                    errors.append(f"grafana: {cred} must never be a hardcoded literal")

        if kind == "ConfigMap" and name == "victoriametrics-scrape-config":
            scrape_cfg = yaml.safe_load(doc["data"]["scrape.yml"])
            jobs = {j["job_name"] for j in scrape_cfg.get("scrape_configs", [])}
            for req_job in ("coredns", "traefik", "kube-state-metrics", "otel-collector-spanmetrics", "kubernetes-pods"):
                if req_job not in jobs:
                    errors.append(f"victoriametrics-scrape-config: missing scrape job '{req_job}'")

        if kind == "HTTPRoute" and name == "route-grafana":
            if doc.get("apiVersion") != "gateway.networking.k8s.io/v1":
                errors.append(f"HTTPRoute/route-grafana: expected apiVersion gateway.networking.k8s.io/v1")
            hostnames = doc["spec"].get("hostnames", [])
            if hostnames != [f"grafana.{domain}"]:
                errors.append(f"HTTPRoute/route-grafana: expected hostname grafana.{domain}, got {hostnames}")
            parents = doc["spec"].get("parentRefs", [])
            if not any(p.get("name") == "aiops-gateway" and p.get("namespace") == "traefik" for p in parents):
                errors.append("HTTPRoute/route-grafana: must reference parentRef aiops-gateway in namespace traefik")
            rules = doc["spec"].get("rules", [])
            if not rules or not any(b.get("name") == "grafana" and b.get("port") == 3000 for b in rules[0].get("backendRefs", [])):
                errors.append("HTTPRoute/route-grafana: must route to backendRef grafana:3000")


def main() -> None:
    parser = argparse.ArgumentParser(description="Validate deploy/observability offline")
    parser.add_argument("--mode", choices=["test", "lint"], default="test")
    parser.add_argument("--rendered", default=str(ROOT / "build" / "manifests"))
    parser.add_argument("--domain", default=os.environ.get("AIOPS_BASE_DOMAIN", "demo.test"))
    parser.add_argument("--profile", choices=["lite", "ha"], default=os.environ.get("AIOPS_PROFILE", "lite"))
    args = parser.parse_args()

    errors: list[str] = []
    check_source_invariants(errors)
    validate_dashboards(errors)
    if args.mode == "test" or Path(args.rendered).exists():
        validate_rendered_manifests(Path(args.rendered), args.domain, args.profile, errors)

    if errors:
        for err in errors:
            print(f"FAIL: {err}", file=sys.stderr)
        sys.exit(1)

    print(f"OK: deploy/observability {args.mode} checks passed (profile={args.profile}, domain={args.domain})")


if __name__ == "__main__":
    main()

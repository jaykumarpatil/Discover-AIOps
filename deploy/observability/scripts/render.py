#!/usr/bin/env python3
"""Render plain Kubernetes YAML manifests for deploy/observability."""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
from pathlib import Path

import yaml


ROOT = Path(__file__).resolve().parent.parent
MANIFESTS_DIR = ROOT / "manifests"
DASHBOARDS_DIR = ROOT / "dashboards"


def render_text(raw: str, domain: str, storage_class: str) -> str:
    rendered = raw.replace("${AIOPS_BASE_DOMAIN}", domain)
    if storage_class:
        rendered = rendered.replace("${AIOPS_STORAGE_CLASS}", storage_class)
    else:
        # Omit storageClassName when empty so Kubernetes uses the cluster default StorageClass
        rendered = re.sub(
            r'^[ \t]*storageClassName:[ \t]*"\$\{AIOPS_STORAGE_CLASS\}"[ \t]*\n',
            "",
            rendered,
            flags=re.MULTILINE,
        )
    return rendered


def build_dashboards_configmap() -> str:
    data: dict[str, str] = {}
    for path in sorted(DASHBOARDS_DIR.glob("*.json")):
        parsed = json.loads(path.read_text(encoding="utf-8"))
        # Canonicalize JSON indentation for clean ConfigMap diffs
        data[path.name] = json.dumps(parsed, indent=2) + "\n"

    cm = {
        "apiVersion": "v1",
        "kind": "ConfigMap",
        "metadata": {
            "name": "grafana-dashboards",
            "namespace": "observability",
            "labels": {
                "app.kubernetes.io/name": "grafana",
                "app.kubernetes.io/part-of": "aiops-platform",
            },
        },
        "data": data,
    }
    return yaml.safe_dump(cm, sort_keys=False)


def main() -> None:
    parser = argparse.ArgumentParser(description="Render observability K8s manifests")
    parser.add_argument("--domain", default=os.environ.get("AIOPS_BASE_DOMAIN", "demo.test"))
    parser.add_argument("--storage-class", default=os.environ.get("AIOPS_STORAGE_CLASS", ""))
    parser.add_argument("--profile", choices=["lite", "ha"], default=os.environ.get("AIOPS_PROFILE", "lite"))
    parser.add_argument("--out", default=str(ROOT / "build" / "manifests"))
    args = parser.parse_args()

    out_dir = Path(args.out)
    if out_dir.exists():
        shutil.rmtree(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    otel_file = "01-otel-collector-ha.yaml" if args.profile == "ha" else "01-otel-collector.yaml"
    ordered_files = [
        "00-namespace.yaml",
        otel_file,
        "02-jaeger.yaml",
        "03-victoriametrics.yaml",
        "04-loki.yaml",
        "05-grafana.yaml",
        "07-grafana-httproute.yaml",
    ]

    for idx, fname in enumerate(ordered_files):
        src = MANIFESTS_DIR / fname
        rendered = render_text(src.read_text(encoding="utf-8"), args.domain, args.storage_class)
        target_name = "01-otel-collector.yaml" if idx == 1 else fname
        (out_dir / target_name).write_text(rendered, encoding="utf-8")

    (out_dir / "06-grafana-dashboards.yaml").write_text(
        build_dashboards_configmap(), encoding="utf-8"
    )
    print(f"Rendered {len(ordered_files) + 1} observability manifests into {out_dir} (profile={args.profile}, domain={args.domain})")


if __name__ == "__main__":
    main()

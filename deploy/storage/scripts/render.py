#!/usr/bin/env python3
"""Render plain Kubernetes YAML manifests for deploy/storage (lite & ha profiles)."""

from __future__ import annotations

import argparse
import os
import re
import shutil
from pathlib import Path


ROOT = Path(__file__).resolve().parent.parent
MANIFESTS_DIR = ROOT / "manifests"


def render_text(raw: str, storage_class: str) -> str:
    if storage_class:
        return raw.replace("${AIOPS_STORAGE_CLASS}", storage_class)
    # Omit storageClassName when empty so Kubernetes uses the cluster default StorageClass
    return re.sub(
        r'^[ \t]*storageClassName:[ \t]*"\$\{AIOPS_STORAGE_CLASS\}"[ \t]*\n',
        "",
        raw,
        flags=re.MULTILINE,
    )


def main() -> None:
    parser = argparse.ArgumentParser(description="Render storage K8s manifests")
    parser.add_argument("--storage-class", default=os.environ.get("AIOPS_STORAGE_CLASS", ""))
    parser.add_argument("--profile", choices=["lite", "ha"], default=os.environ.get("AIOPS_PROFILE", "lite"))
    parser.add_argument("--out", default=str(ROOT / "build" / "manifests"))
    args = parser.parse_args()

    out_dir = Path(args.out)
    if out_dir.exists():
        shutil.rmtree(out_dir)
    out_dir.mkdir(parents=True, exist_ok=True)

    if args.profile == "ha":
        files = ["00-namespaces.yaml", "nats-ha.yaml", "postgres-pgvector.yaml"]
    else:
        files = ["00-namespaces.yaml", "nats-lite.yaml"]

    for fname in files:
        src = MANIFESTS_DIR / fname
        rendered = render_text(src.read_text(encoding="utf-8"), args.storage_class)
        (out_dir / fname).write_text(rendered, encoding="utf-8")

    print(f"Rendered {len(files)} storage manifests into {out_dir} (profile={args.profile})")


if __name__ == "__main__":
    main()

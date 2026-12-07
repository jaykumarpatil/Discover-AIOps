#!/usr/bin/env python3
"""Offline validator & linter for deploy/storage manifests (lite & ha profiles)."""

from __future__ import annotations

import argparse
import os
import re
import sys
from pathlib import Path
from typing import Any

import yaml


ROOT = Path(__file__).resolve().parent.parent
MANIFESTS_DIR = ROOT / "manifests"
FORBIDDEN_CLI = "he" + "lm"
DEFAULT_DOMAIN_LITERAL = "demo" + ".test"


def check_source_invariants(errors: list[str]) -> None:
    for path in sorted(ROOT.rglob("*")):
        if not path.is_file() or "build" in path.parts or path.name == "validate.py":
            continue
        text = path.read_text(encoding="utf-8", errors="ignore")
        if re.search(rf"\b{FORBIDDEN_CLI}\b", text, flags=re.IGNORECASE):
            errors.append(f"{path.relative_to(ROOT)}: forbidden '{FORBIDDEN_CLI}' reference found")

    for path in sorted(MANIFESTS_DIR.glob("*.yaml")):
        text = path.read_text(encoding="utf-8")
        if DEFAULT_DOMAIN_LITERAL in text:
            errors.append(f"{path.relative_to(ROOT)}: hardcoded '{DEFAULT_DOMAIN_LITERAL}' literal found")
        if "\t" in text:
            errors.append(f"{path.relative_to(ROOT)}: YAML contains tab characters")


def validate_rendered_manifests(rendered_dir: Path, profile: str, storage_class: str, errors: list[str]) -> None:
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
                    errors.append(f"{path.name}: missing required field '{req}'")
            if not doc.get("metadata", {}).get("name"):
                errors.append(f"{path.name}: missing metadata.name")
            docs.append(doc)

    index = {(d.get("kind"), d.get("metadata", {}).get("namespace", ""), d.get("metadata", {}).get("name")): d for d in docs}

    # Check unified NATS service DNS: nats.messaging.svc.cluster.local:4222
    nats_svc = index.get(("Service", "messaging", "nats"))
    if not nats_svc:
        errors.append("Missing Service/nats in namespace 'messaging'")
    else:
        ports = {p.get("port") for p in nats_svc.get("spec", {}).get("ports", [])}
        if 4222 not in ports:
            errors.append("Service/messaging/nats must expose port 4222")

    nats_sts = index.get(("StatefulSet", "messaging", "nats"))
    if not nats_sts:
        errors.append("Missing StatefulSet/nats in namespace 'messaging'")
    else:
        expected_replicas = 3 if profile == "ha" else 1
        if nats_sts["spec"].get("replicas") != expected_replicas:
            errors.append(f"StatefulSet/nats ({profile}): expected replicas={expected_replicas}, got {nats_sts['spec'].get('replicas')}")
        vct_spec = nats_sts["spec"]["volumeClaimTemplates"][0]["spec"]
        if vct_spec.get("accessModes") != ["ReadWriteOnce"]:
            errors.append("StatefulSet/nats: PVC accessModes must be ['ReadWriteOnce']")
        if vct_spec.get("resources", {}).get("requests", {}).get("storage") != "5Gi":
            errors.append("StatefulSet/nats: PVC storage must be 5Gi")
        if storage_class:
            if vct_spec.get("storageClassName") != storage_class:
                errors.append(f"StatefulSet/nats: expected storageClassName={storage_class}")
        elif "storageClassName" in vct_spec:
            errors.append("StatefulSet/nats: storageClassName should be omitted when AIOPS_STORAGE_CLASS is empty")

        if profile == "ha":
            if ("PodDisruptionBudget", "messaging", "nats-pdb") not in index:
                errors.append("HA profile missing PodDisruptionBudget/messaging/nats-pdb")
            anti = nats_sts["spec"]["template"]["spec"].get("affinity", {}).get("podAntiAffinity")
            if not anti:
                errors.append("HA StatefulSet/nats must declare podAntiAffinity")

    # Check Postgres + pgvector in HA profile
    if profile == "ha":
        pg_svc = index.get(("Service", "storage", "postgres"))
        if not pg_svc:
            errors.append("Missing Service/postgres in namespace 'storage'")
        else:
            ports = {p.get("port") for p in pg_svc.get("spec", {}).get("ports", [])}
            if 5432 not in ports:
                errors.append("Service/storage/postgres must expose port 5432")

        pg_sts = index.get(("StatefulSet", "storage", "postgres"))
        if not pg_sts:
            errors.append("Missing StatefulSet/postgres in namespace 'storage'")
        else:
            container = pg_sts["spec"]["template"]["spec"]["containers"][0]
            if "pgvector" not in container.get("image", "") or "17" not in container.get("image", ""):
                errors.append(f"StatefulSet/postgres: expected PostgreSQL 17 + pgvector image, got {container.get('image')}")
            vct_spec = pg_sts["spec"]["volumeClaimTemplates"][0]["spec"]
            if vct_spec.get("accessModes") != ["ReadWriteOnce"]:
                errors.append("StatefulSet/postgres: PVC accessModes must be ['ReadWriteOnce']")
            if vct_spec.get("resources", {}).get("requests", {}).get("storage") != "10Gi":
                errors.append("StatefulSet/postgres: PVC storage must be 10Gi")
            env_map = {e["name"]: e for e in container.get("env", [])}
            for secret_env in ("POSTGRES_USER", "POSTGRES_PASSWORD"):
                ref = env_map.get(secret_env, {}).get("valueFrom", {}).get("secretKeyRef", {})
                if ref.get("name") != "postgres-credentials":
                    errors.append(f"StatefulSet/postgres: {secret_env} must reference secret postgres-credentials")

        init_cm = index.get(("ConfigMap", "storage", "postgres-init-sql"))
        if not init_cm:
            errors.append("Missing ConfigMap/storage/postgres-init-sql")
        else:
            sql = "\n".join(init_cm.get("data", {}).values())
            if "CREATE EXTENSION IF NOT EXISTS vector;" not in sql:
                errors.append("ConfigMap/postgres-init-sql must contain 'CREATE EXTENSION IF NOT EXISTS vector;'")

    # Non-root securityContext & resources on all StatefulSets
    for doc in docs:
        if doc.get("kind") == "StatefulSet":
            name = doc["metadata"]["name"]
            pod_spec = doc["spec"]["template"]["spec"]
            if pod_spec.get("securityContext", {}).get("runAsNonRoot") is not True:
                errors.append(f"StatefulSet/{name}: securityContext.runAsNonRoot must be true")
            for c in pod_spec.get("containers", []):
                if not c.get("resources", {}).get("requests") or not c.get("resources", {}).get("limits"):
                    errors.append(f"StatefulSet/{name} container {c.get('name')}: missing resource requests/limits")


def main() -> None:
    parser = argparse.ArgumentParser(description="Validate deploy/storage offline")
    parser.add_argument("--mode", choices=["test", "lint"], default="test")
    parser.add_argument("--rendered", default=str(ROOT / "build" / "manifests"))
    parser.add_argument("--profile", choices=["lite", "ha"], default=os.environ.get("AIOPS_PROFILE", "lite"))
    parser.add_argument("--storage-class", default=os.environ.get("AIOPS_STORAGE_CLASS", ""))
    args = parser.parse_args()

    errors: list[str] = []
    check_source_invariants(errors)
    if args.mode == "test" or Path(args.rendered).exists():
        validate_rendered_manifests(Path(args.rendered), args.profile, args.storage_class, errors)

    if errors:
        for err in errors:
            print(f"FAIL: {err}", file=sys.stderr)
        sys.exit(1)

    print(f"OK: deploy/storage {args.mode} checks passed (profile={args.profile})")


if __name__ == "__main__":
    main()

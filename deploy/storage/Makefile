SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

AIOPS_STORAGE_CLASS ?=
AIOPS_PROFILE ?= lite
BUILD_DIR := build/manifests

.PHONY: help build test lint clean apply

help: ## Show available targets for deploy/storage
	@printf "deploy/storage (Plain K8s YAML — NATS JetStream & PostgreSQL 17 + pgvector)\n"
	@printf "  AIOPS_PROFILE       = %s (lite | ha)\n" "$(AIOPS_PROFILE)"
	@printf "  AIOPS_STORAGE_CLASS = %s\n\n" "$(AIOPS_STORAGE_CLASS)"
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Render parameterized storage manifests for AIOPS_PROFILE (lite or ha)
	@python3 scripts/render.py \
		--profile "$(AIOPS_PROFILE)" \
		--storage-class "$(AIOPS_STORAGE_CLASS)" \
		--out "$(BUILD_DIR)"

test: build ## Validate both lite and ha storage manifests offline (PyYAML + kubectl dry-run)
	@python3 scripts/render.py --profile lite --storage-class "" --out "build/manifests-lite-test"
	@python3 scripts/validate.py --mode test --rendered "build/manifests-lite-test" --profile lite --storage-class ""
	@python3 scripts/render.py --profile ha --storage-class "fast-ssd" --out "build/manifests-ha-test"
	@python3 scripts/validate.py --mode test --rendered "build/manifests-ha-test" --profile ha --storage-class "fast-ssd"
	@set -euo pipefail; \
	if command -v kubectl >/dev/null 2>&1; then \
		echo "==> Running kubectl client-side dry-run on lite profile"; \
		kubectl apply --dry-run=client --validate=false -f "build/manifests-lite-test" >/dev/null; \
		echo "==> Running kubectl client-side dry-run on ha profile"; \
		kubectl apply --dry-run=client --validate=false -f "build/manifests-ha-test" >/dev/null; \
	else \
		echo "==> kubectl not found; Python YAML/schema offline validation passed"; \
	fi
	@rm -rf build/manifests-lite-test build/manifests-ha-test

lint: build ## Lint source manifests, YAML formatting, and storage/security invariants
	@python3 scripts/validate.py --mode lint --rendered "$(BUILD_DIR)" --profile "$(AIOPS_PROFILE)" --storage-class "$(AIOPS_STORAGE_CLASS)"
	@echo "OK: deploy/storage lint passed"

apply: build ## Apply rendered storage manifests to the active Kubernetes cluster (pure kubectl apply)
	@kubectl apply -f "$(BUILD_DIR)"

clean: ## Remove rendered manifest build directory
	@rm -rf build

SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

AIOPS_BASE_DOMAIN ?= demo.test
AIOPS_STORAGE_CLASS ?=
AIOPS_PROFILE ?= lite
BUILD_DIR := build/manifests

.PHONY: help build test lint clean apply

help: ## Show available targets for deploy/observability
	@printf "deploy/observability (Plain K8s YAML — Zero Chart Tooling)\n"
	@printf "  AIOPS_BASE_DOMAIN   = %s\n" "$(AIOPS_BASE_DOMAIN)"
	@printf "  AIOPS_STORAGE_CLASS = %s\n" "$(AIOPS_STORAGE_CLASS)"
	@printf "  AIOPS_PROFILE       = %s\n\n" "$(AIOPS_PROFILE)"
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Render parameterized observability manifests & Grafana dashboard ConfigMap
	@python3 scripts/render.py \
		--domain "$(AIOPS_BASE_DOMAIN)" \
		--storage-class "$(AIOPS_STORAGE_CLASS)" \
		--profile "$(AIOPS_PROFILE)" \
		--out "$(BUILD_DIR)"

test: build ## Validate rendered manifests (lite & ha), Grafana JSON dashboards & PromQL/LogQL offline
	@python3 scripts/validate.py --mode test --rendered "$(BUILD_DIR)" --domain "$(AIOPS_BASE_DOMAIN)" --profile "$(AIOPS_PROFILE)"
	@python3 scripts/render.py --domain "example.internal" --storage-class "fast-ssd" --profile ha --out "build/manifests-ha-test"
	@python3 scripts/validate.py --mode test --rendered "build/manifests-ha-test" --domain "example.internal" --profile ha
	@set -euo pipefail; \
	if command -v kubectl >/dev/null 2>&1; then \
		echo "==> Running kubectl client-side dry-run on core K8s manifests ($(BUILD_DIR))"; \
		for f in $(BUILD_DIR)/0[0-6]-*.yaml; do \
			kubectl apply --dry-run=client --validate=false -f "$$f" >/dev/null; \
		done; \
		echo "==> Running kubectl client-side dry-run on HA profile core manifests"; \
		for f in build/manifests-ha-test/0[0-6]-*.yaml; do \
			kubectl apply --dry-run=client --validate=false -f "$$f" >/dev/null; \
		done; \
		if kubectl get crd httproutes.gateway.networking.k8s.io >/dev/null 2>&1; then \
			kubectl apply --dry-run=client --validate=false -f "$(BUILD_DIR)/07-grafana-httproute.yaml" >/dev/null; \
		else \
			echo "==> Gateway API CRD apiserver offline; HTTPRoute schema validated via validate.py"; \
		fi; \
	else \
		echo "==> kubectl not found; Python YAML/schema offline validation passed"; \
	fi
	@rm -rf build/manifests-ha-test

lint: build ## Lint source templates, JSON dashboards, YAML structure, and domain/security invariants
	@python3 scripts/validate.py --mode lint --rendered "$(BUILD_DIR)" --domain "$(AIOPS_BASE_DOMAIN)" --profile "$(AIOPS_PROFILE)"
	@set -euo pipefail; \
	for f in dashboards/*.json; do \
		python3 -m json.tool "$$f" >/dev/null; \
	done
	@echo "OK: deploy/observability lint passed"

apply: build ## Apply rendered manifests to the active Kubernetes cluster (pure kubectl apply)
	@kubectl apply -f "$(BUILD_DIR)"

clean: ## Remove rendered manifest build directory
	@rm -rf build

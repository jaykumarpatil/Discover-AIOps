SHELL := /usr/bin/env bash
.SHELLFLAGS := -euo pipefail -c

AIOPS_BASE_DOMAIN ?= demo.test
AIOPS_STORAGE_CLASS ?=
AIOPS_PROFILE ?= lite
IMAGE_REGISTRY ?= gitea.$(AIOPS_BASE_DOMAIN)/admin
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "dev")
KIND_NODES ?= desktop-control-plane desktop-worker desktop-worker2
CA_CERT_PATH ?= $(HOME)/.docker/certs.d/gitea.$(AIOPS_BASE_DOMAIN)/ca.crt

# 14 Autonomous Component Folders
DEPLOY_DIRS := \
	deploy/observability \
	deploy/storage

PKG_DIRS := \
	pkg/telemetry \
	pkg/events \
	pkg/gitea-adapter \
	pkg/k8s-deployer

SERVICE_DIRS := \
	services/adk-orchestrator \
	services/a2a-sync-agent \
	services/incident-engine \
	services/ui-dashboard

SAMPLE_DIRS := \
	samples/go-gateway-svc \
	samples/node-orders-svc \
	samples/java-inventory-svc \
	samples/python-ml-risk-svc

ALL_DIRS := $(DEPLOY_DIRS) $(PKG_DIRS) $(SERVICE_DIRS) $(SAMPLE_DIRS)
CONTRACT_DIRS := $(SERVICE_DIRS) $(SAMPLE_DIRS)
DOCKER_DIRS := $(SERVICE_DIRS) $(SAMPLE_DIRS)

COMMON_ENV := \
	AIOPS_BASE_DOMAIN="$(AIOPS_BASE_DOMAIN)" \
	AIOPS_STORAGE_CLASS="$(AIOPS_STORAGE_CLASS)" \
	AIOPS_PROFILE="$(AIOPS_PROFILE)" \
	IMAGE_REGISTRY="$(IMAGE_REGISTRY)" \
	GIT_SHA="$(GIT_SHA)"

.PHONY: help build test lint contract-check docker clean trust-registry

help: ## Show available workspace targets across all 14 autonomous components
	@printf "Next-Gen Distributed AIOps Platform — Workspace Delegator\n"
	@printf "  AIOPS_BASE_DOMAIN   = %s\n" "$(AIOPS_BASE_DOMAIN)"
	@printf "  AIOPS_STORAGE_CLASS = %s\n" "$(AIOPS_STORAGE_CLASS)"
	@printf "  AIOPS_PROFILE       = %s\n\n" "$(AIOPS_PROFILE)"
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

define delegate_target
	@set -euo pipefail; \
	for dir in $(1); do \
		if [ ! -f "$$dir/Makefile" ]; then \
			echo "ERROR: Missing $$dir/Makefile"; \
			exit 1; \
		fi; \
		echo "==> [$$dir] make $(2)"; \
		$(COMMON_ENV) $(MAKE) --no-print-directory -C "$$dir" $(2); \
	done
endef

build: ## Build all 14 component folders (infra manifests, Go libs, services, polyglot samples)
	$(call delegate_target,$(ALL_DIRS),build)

test: ## Run unit, race, and offline manifest/dashboard validation tests across all 14 folders
	$(call delegate_target,$(ALL_DIRS),test)

lint: ## Run linters and schema validators across all 14 folders
	$(call delegate_target,$(ALL_DIRS),lint)

contract-check: ## Validate .aiops.yaml, OpenAPI subset, and CDCT contracts across services & samples
	$(call delegate_target,$(CONTRACT_DIRS),contract-check)

docker: ## Build multi-arch (linux/arm64,linux/amd64) OCI images for all services & samples
	$(call delegate_target,$(DOCKER_DIRS),docker)

clean: ## Remove build artifacts and rendered temporary manifests across all 14 folders
	$(call delegate_target,$(ALL_DIRS),clean)

trust-registry: ## Configure Kind node containerd hosts.toml + Root CA trust for gitea.$(AIOPS_BASE_DOMAIN)
	@echo "==> Configuring containerd registry trust for gitea.$(AIOPS_BASE_DOMAIN)"
	@if [ ! -f "$(CA_CERT_PATH)" ]; then \
		echo "ERROR: Root CA certificate not found at $(CA_CERT_PATH)."; \
		echo "Run 'go run ./services/adk-orchestrator/cmd/bootstrap --domain=$(AIOPS_BASE_DOMAIN)' first,"; \
		echo "or export CA_CERT_PATH=/path/to/ca.crt."; \
		exit 1; \
	fi
	@set -euo pipefail; \
	TRAEFIK_IP="$$(kubectl -n traefik get svc traefik -o jsonpath='{.spec.clusterIP}' 2>/dev/null || true)"; \
	if [ -z "$$TRAEFIK_IP" ]; then \
		echo "ERROR: Unable to resolve Traefik ClusterIP in namespace 'traefik'. Ensure the cluster is running."; \
		exit 1; \
	fi; \
	HOSTS_TOML="$$(printf 'server = "https://gitea.%s"\n\n[host."https://%s:443"]\n  capabilities = ["pull", "resolve"]\n  ca = "/etc/containerd/certs.d/gitea.%s/ca.crt"\n  override_path = false\n  [host."https://%s:443".header]\n    Host = ["gitea.%s"]\n' \
		"$(AIOPS_BASE_DOMAIN)" "$$TRAEFIK_IP" "$(AIOPS_BASE_DOMAIN)" "$$TRAEFIK_IP" "$(AIOPS_BASE_DOMAIN)")"; \
	for node in $(KIND_NODES); do \
		if docker ps --format '{{.Names}}' | grep -qx "$$node"; then \
			echo "  -> Installing certs.d bundle into Kind node: $$node"; \
			docker exec "$$node" mkdir -p "/etc/containerd/certs.d/gitea.$(AIOPS_BASE_DOMAIN)"; \
			docker cp "$(CA_CERT_PATH)" "$$node:/etc/containerd/certs.d/gitea.$(AIOPS_BASE_DOMAIN)/ca.crt"; \
			printf "%s\n" "$$HOSTS_TOML" | docker exec -i "$$node" tee "/etc/containerd/certs.d/gitea.$(AIOPS_BASE_DOMAIN)/hosts.toml" >/dev/null; \
		else \
			echo "  -> Skipping node $$node (container not running locally)"; \
		fi; \
	done
	@echo "==> Registry trust installation complete for gitea.$(AIOPS_BASE_DOMAIN)."

.PHONY: help build test lint contract-check docker clean

AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/python-ml-risk-svc
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

help: ## Show documented targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: ## Build Python wheel and sdist via uv
	uv build

test: ## Run pytest unit and chaos exclusion tests via uv
	uv run pytest -v

lint: ## Run ruff static analysis via uv
	uv run ruff check .

contract-check: ## Validate .aiops.yaml, openapi.yaml subset, and k8s/prod invariants
	uv run python scripts/contract_check.py

docker: ## Build multi-arch non-root OCI image (linux/arm64,linux/amd64)
	docker buildx build --platform linux/arm64,linux/amd64 -t $(IMAGE_REPO):$(GIT_SHA) .

clean: ## Remove build, test, and lint caches
	rm -rf dist build .pytest_cache .ruff_cache src/*.egg-info

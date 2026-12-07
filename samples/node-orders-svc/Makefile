.PHONY: help build test lint contract-check docker clean

SERVICE_NAME ?= node-orders-svc
AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/$(SERVICE_NAME)
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

help: ## Show available targets for node-orders-svc
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

node_modules: package.json
	@if [ -f package-lock.json ]; then npm ci; else npm install; fi

build: node_modules ## Compile TypeScript sources into dist/
	npm run build

test: node_modules ## Run Vitest unit tests
	npm test

lint: node_modules ## Run ESLint static analysis
	npm run lint

contract-check: node_modules ## Validate .aiops.yaml timeout/retry budgets and OpenAPI 3.0.3 subset
	npm run contract-check

docker: ## Build multi-arch (linux/arm64,linux/amd64) non-root Node 22 container image
	docker buildx build --platform linux/arm64,linux/amd64 \
		-t $(IMAGE_REPO):$(GIT_SHA) .

clean: ## Remove build outputs and coverage reports
	npm run clean

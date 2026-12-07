.PHONY: help build test lint contract-check docker clean

GOWORK ?= off
export GOWORK

SERVICE_NAME ?= ui-dashboard
AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/$(SERVICE_NAME)
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BIN_DIR := bin

help: ## Show available targets for services/ui-dashboard
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build Dark Mode web/dist bundle and static Go BFF binary (CGO_ENABLED=0)
	npm --prefix web run build
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 go build -trimpath -o $(BIN_DIR)/$(SERVICE_NAME) ./cmd/ui
	CGO_ENABLED=0 go build ./cmd/...

test: ## Run Go unit/race/coverage + AST isolation tests and frontend Vitest/axe suite
	go test -race -cover -coverprofile=coverage.out ./...
	npm --prefix web test

lint: ## Run Go static analysis (golangci-lint or go vet) and frontend ESLint
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		go vet ./...; \
	fi
	npm --prefix web run lint

contract-check: ## Validate .aiops.yaml budgets and Zero-RBAC K8s manifests (HPA, PDB, TSC)
	go run ./cmd/contractcheck

docker: ## Build multi-arch (linux/arm64,linux/amd64) distroless container image
	docker buildx build --platform linux/arm64,linux/amd64 \
		-f Dockerfile -t $(IMAGE_REPO):$(GIT_SHA) ../..

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) coverage.out

.PHONY: help build test lint contract-check docker clean

SERVICE_NAME ?= adk-orchestrator
AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/$(SERVICE_NAME)
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
GOWORK ?= off
BIN_DIR := bin

help: ## Show available targets for adk-orchestrator
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Compile static Go binaries (orchestrator & bootstrap; CGO_ENABLED=0, GOWORK=off)
	@mkdir -p $(BIN_DIR)
	GOWORK=$(GOWORK) CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN_DIR)/$(SERVICE_NAME) ./cmd/orchestrator
	GOWORK=$(GOWORK) CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o $(BIN_DIR)/bootstrap ./cmd/bootstrap

test: ## Run unit, dual-store parity, failover, security, and AST isolation tests with -race -cover
	GOWORK=$(GOWORK) go test -race -cover ./...

lint: ## Run golangci-lint if installed, else fall back cleanly to go vet
	@if command -v golangci-lint >/dev/null 2>&1; then \
		GOWORK=$(GOWORK) golangci-lint run ./...; \
	else \
		GOWORK=$(GOWORK) go vet ./...; \
	fi

contract-check: ## Validate .aiops.yaml schema and K8s manifest security invariants
	GOWORK=$(GOWORK) go run ./cmd/contractcheck .aiops.yaml

docker: ## Build multi-arch (linux/arm64,linux/amd64) distroless container image
	docker buildx build --platform linux/arm64,linux/amd64 \
		-f Dockerfile \
		-t $(IMAGE_REPO):$(GIT_SHA) ../..

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) coverage.out

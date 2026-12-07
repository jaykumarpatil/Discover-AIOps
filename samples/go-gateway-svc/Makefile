.PHONY: help build test lint contract-check docker clean

SERVICE_NAME ?= go-gateway-svc
AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/$(SERVICE_NAME)
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)
BIN_DIR := bin

help: ## Show available targets for go-gateway-svc
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ { printf "  \033[36m%-16s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Compile static Go binary (CGO_ENABLED=0, GOWORK=off)
	@mkdir -p $(BIN_DIR)
	GOWORK=off CGO_ENABLED=0 go build -trimpath -o $(BIN_DIR)/$(SERVICE_NAME) ./cmd/gateway

test: ## Run unit tests with race detector and coverage
	GOWORK=off go test -race -cover ./...

lint: ## Run golangci-lint if installed, else fall back to go vet
	@if command -v golangci-lint >/dev/null 2>&1; then \
		GOWORK=off golangci-lint run ./...; \
	else \
		GOWORK=off go vet ./...; \
	fi

contract-check: ## Validate .aiops.yaml timeout/retry budgets and OpenAPI 3.0.3 kin-openapi subset
	GOWORK=off go run ./cmd/contractcheck

docker: ## Build multi-arch (linux/arm64,linux/amd64) distroless container image
	docker buildx build --platform linux/arm64,linux/amd64 \
		-t $(IMAGE_REPO):$(GIT_SHA) .

clean: ## Remove build artifacts and coverage files
	rm -rf $(BIN_DIR) coverage.out

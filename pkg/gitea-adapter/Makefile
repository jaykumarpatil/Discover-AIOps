.PHONY: help build test lint clean

GOWORK ?= off
export GOWORK

help: ## Show available targets for pkg/gitea-adapter
	@awk 'BEGIN {FS = ":.*##"; printf "Usage: make [target]\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  %-14s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Compile pkg/gitea-adapter packages
	go build ./...

test: ## Run unit tests with race detector and coverage
	go test -race -cover -coverprofile=coverage.out ./...

lint: ## Run golangci-lint if installed, else fallback to go vet
	@if command -v golangci-lint >/dev/null 2>&1; then \
		golangci-lint run ./...; \
	else \
		go vet ./...; \
	fi

clean: ## Remove test coverage and temporary build artifacts
	rm -f coverage.out

.PHONY: help build test lint contract-check docker clean

AIOPS_BASE_DOMAIN ?= demo.test
IMAGE_REPO ?= gitea.$(AIOPS_BASE_DOMAIN)/admin/java-inventory-svc
GIT_SHA ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

help: ## Show documented targets
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-16s %s\n", $$1, $$2}'

build: ## Package Spring Boot Java 21 JAR via Maven
	mvn -B package -DskipTests

test: ## Run JUnit 5, Spring Boot, and prod chaos exclusion tests
	mvn -B test

lint: ## Run Checkstyle static analysis
	mvn -B checkstyle:check

contract-check: ## Validate .aiops.yaml, openapi.yaml subset, and k8s/prod invariants
	mvn -B test -Dtest=ContractSpecVerificationTest

docker: ## Build multi-arch non-root OCI image (linux/arm64,linux/amd64)
	docker buildx build --platform linux/arm64,linux/amd64 -t $(IMAGE_REPO):$(GIT_SHA) .

clean: ## Remove Maven build artifacts
	mvn -B clean

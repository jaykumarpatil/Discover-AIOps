# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /workspace

# Copy local shared Go modules referenced by replace directives and service manifests.
COPY pkg/telemetry ./pkg/telemetry
COPY pkg/events ./pkg/events
COPY pkg/gitea-adapter ./pkg/gitea-adapter
COPY pkg/k8s-deployer ./pkg/k8s-deployer
COPY services/adk-orchestrator/go.mod services/adk-orchestrator/go.sum ./services/adk-orchestrator/

WORKDIR /workspace/services/adk-orchestrator
RUN GOWORK=off go mod download

COPY services/adk-orchestrator ./

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/adk-orchestrator ./cmd/orchestrator && \
    GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/bootstrap ./cmd/bootstrap

FROM gcr.io/distroless/static-debian12:nonroot

USER 65532:65532
WORKDIR /app

COPY --from=builder /out/adk-orchestrator /app/adk-orchestrator
COPY --from=builder /out/bootstrap /app/bootstrap

EXPOSE 8080 9090

ENTRYPOINT ["/app/adk-orchestrator"]

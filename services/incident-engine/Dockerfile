# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /workspace

# Copy local shared Go modules referenced by replace directives and service source.
COPY pkg/telemetry ./pkg/telemetry
COPY pkg/events ./pkg/events
COPY pkg/gitea-adapter ./pkg/gitea-adapter
COPY pkg/k8s-deployer ./pkg/k8s-deployer
COPY runbooks ./runbooks
COPY services/incident-engine/go.mod services/incident-engine/go.sum ./services/incident-engine/

WORKDIR /workspace/services/incident-engine
RUN GOWORK=off go mod download

COPY services/incident-engine ./

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/incident-engine ./cmd/incident-engine

FROM gcr.io/distroless/static-debian12:nonroot

USER 65532:65532
WORKDIR /app

COPY --from=builder /out/incident-engine /app/incident-engine
COPY --from=builder /workspace/runbooks /app/runbooks

EXPOSE 8083 9090

ENTRYPOINT ["/app/incident-engine"]

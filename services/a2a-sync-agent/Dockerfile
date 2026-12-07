# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /workspace

# Copy local shared Go modules referenced by replace directives and service source.
COPY pkg/telemetry ./pkg/telemetry
COPY pkg/events ./pkg/events
COPY pkg/gitea-adapter ./pkg/gitea-adapter
COPY services/a2a-sync-agent/go.mod services/a2a-sync-agent/go.sum ./services/a2a-sync-agent/

WORKDIR /workspace/services/a2a-sync-agent
RUN GOWORK=off go mod download

COPY services/a2a-sync-agent ./

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/a2a-sync-agent ./cmd/a2a-sync-agent

FROM gcr.io/distroless/static-debian12:nonroot

USER 65532:65532
WORKDIR /app

COPY --from=builder /out/a2a-sync-agent /app/a2a-sync-agent

EXPOSE 8082 9090

ENTRYPOINT ["/app/a2a-sync-agent"]

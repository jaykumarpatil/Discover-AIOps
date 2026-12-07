# syntax=docker/dockerfile:1.7
# Build from repository root so local Go replace paths (pkg/telemetry, pkg/events) resolve cleanly:
#   docker buildx build --platform linux/arm64,linux/amd64 -f services/ui-dashboard/Dockerfile -t <image>:<sha> .

FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder

WORKDIR /src/web

COPY services/ui-dashboard/web/package.json services/ui-dashboard/web/package-lock.json ./
RUN npm ci

COPY services/ui-dashboard/web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS go-builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /workspace

COPY pkg/telemetry ./pkg/telemetry
COPY pkg/events ./pkg/events
COPY services/ui-dashboard/go.mod services/ui-dashboard/go.sum ./services/ui-dashboard/

WORKDIR /workspace/services/ui-dashboard
RUN GOWORK=off go mod download

COPY services/ui-dashboard/ ./
COPY --from=web-builder /src/web/dist ./web/dist

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/ui-dashboard ./cmd/ui

FROM gcr.io/distroless/static-debian12:nonroot

USER 65532:65532
WORKDIR /app

COPY --from=go-builder /out/ui-dashboard /app/ui-dashboard

EXPOSE 8084

ENTRYPOINT ["/app/ui-dashboard"]

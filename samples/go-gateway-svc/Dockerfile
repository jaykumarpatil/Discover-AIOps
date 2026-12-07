# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.26-bookworm AS builder

ARG TARGETOS=linux
ARG TARGETARCH=arm64

WORKDIR /src

COPY go.mod go.sum ./
RUN GOWORK=off go mod download

COPY . .

RUN GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/go-gateway-svc ./cmd/gateway

FROM gcr.io/distroless/static-debian12:nonroot

USER 65532:65532
WORKDIR /app

COPY --from=builder /out/go-gateway-svc /app/go-gateway-svc

EXPOSE 8080 6060

ENTRYPOINT ["/app/go-gateway-svc"]

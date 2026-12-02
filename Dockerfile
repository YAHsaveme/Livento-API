# syntax=docker/dockerfile:1.7@sha256:a57df69d0ea827fb7266491f2813635de6f17269be881f696fbfdf2d83dda33e

# =============================================================================
# Livento AI Livestream Platform - Multi-stage Go Service Builder
# =============================================================================
# Build any service:
#   docker build --build-arg SERVICE_NAME=auth-service -t livento/auth-service .
#   docker build --build-arg SERVICE_NAME=tenant-service -t livento/tenant-service .
# =============================================================================

# ============================================
# Stage 1: Build
# ============================================
FROM --platform=$BUILDPLATFORM golang:1.26.11-alpine3.24@sha256:ecb67f987aa1a57794c91d19ade7ae0209f2f0f5496aaef9e6ae85ddf92d02ab AS builder

WORKDIR /src

# Install build dependencies
RUN apk add --no-cache git ca-certificates tzdata

# Service to build (override via --build-arg)
ARG SERVICE_NAME=auth-service
ARG TARGETOS=linux
ARG TARGETARCH=amd64

# Copy workspace definition
COPY go.work go.work.sum* ./

# Copy module files for caching
COPY pkg/go.mod pkg/go.sum* pkg/
# Nested module with the heavy export dependencies (OC3 ADR-007): only services that require it download them.
COPY pkg/financeexport/go.mod pkg/financeexport/go.sum* pkg/financeexport/
COPY cmd/${SERVICE_NAME}/go.mod cmd/${SERVICE_NAME}/go.sum* cmd/${SERVICE_NAME}/

# Download dependencies (cached unless go.mod/go.sum change)
RUN --mount=type=cache,target=/go/pkg/mod \
    cd cmd/${SERVICE_NAME} && GOWORK=off go mod download -x

# Copy the actual source code
COPY pkg/ pkg/
COPY cmd/${SERVICE_NAME}/ cmd/${SERVICE_NAME}/

# Build the binary
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    cd cmd/${SERVICE_NAME} && \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    GOWORK=off go build \
      -trimpath \
      -ldflags="-s -w -X main.version=${VERSION}" \
      -o /out/app .

# ============================================
# Stage 2: Runtime
# ============================================
FROM alpine:3.24.2@sha256:294b683cb724975bec92580e1e685676bd4b50bda910ddb8c51d4cabeaec77e6 AS runtime

# Install minimal runtime dependencies
ARG SERVICE_NAME=auth-service
ARG OPENSSL_MIN_VERSION=3.5.8-r0
RUN apk add --no-cache --upgrade \
    "libcrypto3>=${OPENSSL_MIN_VERSION}" \
    "libssl3>=${OPENSSL_MIN_VERSION}" \
    ca-certificates \
    tzdata \
    curl \
    && if [ "${SERVICE_NAME}" = "ai-publisher-agent" ]; then apk add --no-cache ffmpeg; fi \
    && addgroup -S -g 65532 app \
    && adduser -S -G app -u 65532 -h /app -s /sbin/nologin app

WORKDIR /app

# Copy the compiled binary
COPY --from=builder --chown=app:app /out/app /app/app

# Switch to non-root user
USER app

# Services expose their HTTP port through the PORT environment variable.
EXPOSE 8080

ENTRYPOINT ["/app/app"]

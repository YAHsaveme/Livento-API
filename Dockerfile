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
FROM --platform=$BUILDPLATFORM golang:1.27.0-alpine3.24@sha256:4c9fe60190a2a3350ddc51de80d0224b8a6698d12bdfc999fee45ea9d6c46dbc AS builder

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
FROM alpine:3.24.1@sha256:28bd5fe8b56d1bd048e5babf5b10710ebe0bae67db86916198a6eec434943f8b AS runtime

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

# Livento AI Livestream Platform - Makefile
# Usage: make <target> [SERVICE=<service-name>]

SERVICES := auth-service tenant-service ai-host-service ai-publisher-agent stream-service \
            platform-connector-service ai-connector-service realtime-gateway \
            usage-service analytics-service moderation-service audit-service customer-service platform-admin-service

BUILD_DIR := ./build
DOCKER_COMPOSE := docker compose
MIGRATE := migrate

# Database config (override via environment)
DB_HOST ?= localhost
DB_PORT ?= 5432
DB_USER ?= livento
DB_NAME ?= livento
DB_SSLMODE ?= disable
DB_URL ?= postgres://$(DB_USER)@$(DB_HOST):$(DB_PORT)/$(DB_NAME)?sslmode=$(DB_SSLMODE)

.PHONY: build build-all test lint migrate-up migrate-down \
		docker-build docker-up docker-down studio-production-e2e clean help

## build: Build a specific service (requires SERVICE=<name>)
build:
ifndef SERVICE
	$(error SERVICE is not set. Usage: make build SERVICE=auth-service)
endif
	@echo "==> Building $(SERVICE)..."
	@mkdir -p $(BUILD_DIR)
	cd cmd/$(SERVICE) && go build -o ../../$(BUILD_DIR)/$(SERVICE) .

## build-all: Build all services
build-all:
	@echo "==> Building all services..."
	@mkdir -p $(BUILD_DIR)
	@for svc in $(SERVICES); do \
		echo "  -> Building $$svc..."; \
		(cd cmd/$$svc && go build -o ../../$(BUILD_DIR)/$$svc .) || exit $$?; \
	done
	@echo "==> All services built successfully."

## test: Run all tests with race detector
test:
	@echo "==> Running tests..."
	cd pkg && go test -race -count=1 ./...
	@for svc in $(SERVICES); do \
		echo "  -> Testing $$svc..."; \
		(cd cmd/$$svc && go test -race -count=1 ./...) || exit $$?; \
	done

## lint: Run go vet and gofmt check
lint:
	@echo "==> Running go vet..."
	cd pkg && go vet ./...
	@for svc in $(SERVICES); do \
		echo "  -> Vetting $$svc..."; \
		(cd cmd/$$svc && go vet ./...) || exit $$?; \
	done
	@echo "==> Checking gofmt..."
	@test -z "$$(gofmt -l ./pkg ./cmd)" || (echo "Files need formatting:" && gofmt -l ./pkg ./cmd && exit 1)
	@echo "==> Lint passed."

## migrate-up: Run database migrations
migrate-up:
	@echo "==> Running migrations up..."
	$(MIGRATE) -path ./migrations -database "$(DB_URL)" up

## migrate-down: Rollback last migration
migrate-down:
	@echo "==> Rolling back last migration..."
	$(MIGRATE) -path ./migrations -database "$(DB_URL)" down 1

## docker-build: Build Docker image for a service (requires SERVICE=<name>)
docker-build:
ifndef SERVICE
	$(error SERVICE is not set. Usage: make docker-build SERVICE=auth-service)
endif
	@echo "==> Building Docker image for $(SERVICE)..."
	docker build -t livento/$(SERVICE):latest --build-arg SERVICE_NAME=$(SERVICE) .

## docker-up: Start all infrastructure via Docker Compose
docker-up:
	@echo "==> Starting infrastructure..."
	$(DOCKER_COMPOSE) up -d

## docker-down: Stop all infrastructure
docker-down:
	@echo "==> Stopping infrastructure..."
	$(DOCKER_COMPOSE) down

## studio-production-e2e: Validate or execute the 2-4 KOL production gate (use E2E_ARGS="-execute -sandbox=false")
studio-production-e2e:
	cd cmd/stream-service && go run ./tools/studio-production-e2e $(E2E_ARGS)

## clean: Clean build artifacts
clean:
	@echo "==> Cleaning build artifacts..."
	rm -rf ./build

## help: Show this help
help:
	@echo "Livento AI Livestream Platform"
	@echo ""
	@echo "Targets:"
	@sed -n 's/^## //p' $(MAKEFILE_LIST) | column -t -s ':' | sed 's/^/  /'

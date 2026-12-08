# Kaze — common tasks. Run `make help` for the list.

BINARY_NAME = kaze
GO          = go
# Build tools (oapi-codegen, govulncheck, gosec) are pinned in go.tool.mod,
# so they never mix with the application's own dependencies.
GOTOOL      = $(GO) tool -modfile=go.tool.mod

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT  ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE    ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS  = -ldflags "-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)"

COMPOSE_DEV = docker compose -f deploy/compose.dev.yaml

# The Go packages of this module. Not ./... : web/node_modules contains Go
# files from npm packages, and ./... would pick those up.
PKGS    = ./cmd/... ./internal/...
COVERED = ./cmd/...,./internal/...

.PHONY: all build build-api web web-check clean test test-integration lint lint-fix fmt generate generate-check
.PHONY: audit run dev-db dev-db-down install deps-update help

all: generate lint test-integration build

## build: Build the dashboard and the kaze binary that serves it, into bin/
build: web
	$(GO) build -tags embedui $(LDFLAGS) -o bin/$(BINARY_NAME) ./cmd/kaze

## build-api: Build the kaze binary without the dashboard (needs no Node)
build-api:
	$(GO) build $(LDFLAGS) -o bin/$(BINARY_NAME) ./cmd/kaze

## web: Build the dashboard into web/dist
web:
	cd web && npm ci --no-audit --no-fund && npm run build

## web-check: Lint, check the formatting of and test the dashboard, and check its generated API types are up to date
web-check:
	cd web && npm run lint && npm run format:check && npm test && npm run generate
	git diff --exit-code -- web/src/api/schema.d.ts

## clean: Remove build and coverage output
clean:
	rm -rf bin/
	rm -f coverage.out coverage.html

## test: Run the unit tests with the race detector (fast, no Docker)
test:
	$(GO) test -race $(PKGS)

## test-integration: Run every test, including those that need Docker for PostgreSQL
test-integration:
	$(GO) test -race -tags=integration -coverpkg=$(COVERED) -coverprofile=coverage.out $(PKGS)

## lint: Run the linters
lint:
	golangci-lint run $(PKGS)

## lint-fix: Run the linters and fix what can be fixed
lint-fix:
	golangci-lint run --fix $(PKGS)

## fmt: Format the code
fmt:
	golangci-lint fmt $(PKGS)

## generate: Regenerate the code made from api/openapi.yaml and the SQL queries
# The dashboard's API types come from the same file: `npm run generate` in
# web/, which `make web-check` runs and checks.
generate:
	$(GOTOOL) oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml
	sqlc generate

## generate-check: Fail when generated code is out of date
generate-check: generate
	git diff --exit-code -- internal/api/openapi internal/store

## audit: Look for known vulnerabilities and insecure code
audit:
	$(GOTOOL) govulncheck $(PKGS)
	$(GOTOOL) gosec -quiet -exclude-generated -tags integration $(PKGS)

## dev-db: Start the development database (PostgreSQL 19 on port 54320)
dev-db:
	$(COMPOSE_DEV) up -d --wait

## dev-db-down: Stop the development database and delete its data
dev-db-down:
	$(COMPOSE_DEV) down -v

## run: Build and run the server with the settings in .env
run: build
	set -a && . ./.env && set +a && ./bin/$(BINARY_NAME) server

## install: Download dependencies
install:
	$(GO) mod download
	$(GO) mod download -modfile=go.tool.mod

## deps-update: Update dependencies (patch versions only)
deps-update:
	$(GO) get -u=patch $(PKGS)
	$(GO) mod tidy

## help: Show this help
help:
	@echo "Usage: make [target]"
	@sed -n 's/^##//p' $(MAKEFILE_LIST) | column -t -s ':' | sed -e 's/^/ /'

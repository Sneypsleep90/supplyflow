SHELL := /bin/sh
.DEFAULT_GOAL := help

GOOSE_VERSION := v3.30.2
SQLC_VERSION := v1.31.1
TOOL_DIR := $(CURDIR)/.bin
GOOSE := $(TOOL_DIR)/goose
SQLC := $(TOOL_DIR)/sqlc

.PHONY: help tools run build fmt vet test test-race test-integration check sqlc \
 db-up up down logs migrate-up migrate-down migrate-status migrate-create

help:
	@printf '%s\n' \
	  'tools             Install pinned Goose and sqlc into .bin/' \
	  'run / build       Run locally / build bin/supplyflow' \
	  'fmt / vet         Format / run static checks' \
	  'test / test-race  Run unit tests / tests with race detection' \
	  'test-integration  Test PostgreSQL using TEST_DATABASE_URL' \
	  'check             Run vet and unit tests' \
	  'sqlc              Regenerate SQL query code' \
	  'db-up / up        Start PostgreSQL / the full Docker stack' \
	  'down / logs       Stop stack without deleting data / show logs' \
	  'migrate-up        Apply migrations using DATABASE_URL' \
	  'migrate-down      Roll back one migration using DATABASE_URL' \
	  'migrate-status    Show applied migrations' \
	  'migrate-create    Create SQL migration: make migrate-create name=description'

tools: $(GOOSE) $(SQLC)

$(GOOSE): Makefile
	mkdir -p "$(TOOL_DIR)"
	GOBIN="$(TOOL_DIR)" go install -tags='no_clickhouse no_libsql no_mssql no_mysql no_sqlite3 no_vertica no_ydb' github.com/pressly/goose/v3/cmd/goose@$(GOOSE_VERSION)

$(SQLC): Makefile
	mkdir -p "$(TOOL_DIR)"
	GOBIN="$(TOOL_DIR)" go install github.com/sqlc-dev/sqlc/cmd/sqlc@$(SQLC_VERSION)

run:
	go run ./cmd/supplyflow

build:
	mkdir -p bin
	go build -trimpath -o bin/supplyflow ./cmd/supplyflow

fmt:
	gofmt -w cmd internal

vet:
	go vet ./...

test:
	go test ./...

test-race:
	go test -race ./...

test-integration:
	@test -n "$$TEST_DATABASE_URL" || { printf '%s\n' 'Set TEST_DATABASE_URL to a separate test database' >&2; exit 1; }
	go test -tags=integration ./...

check: vet test

sqlc: $(SQLC)
	"$(SQLC)" generate

db-up:
	docker compose up -d --wait postgres

up:
	docker compose up -d --build

down:
	docker compose down

logs:
	docker compose logs -f

migrate-up: $(GOOSE)
	@test -n "$$DATABASE_URL" || { printf '%s\n' 'Set DATABASE_URL' >&2; exit 1; }
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir db/migrations -timeout 10s up

migrate-down: $(GOOSE)
	@test -n "$$DATABASE_URL" || { printf '%s\n' 'Set DATABASE_URL' >&2; exit 1; }
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir db/migrations -timeout 10s down

migrate-status: $(GOOSE)
	@test -n "$$DATABASE_URL" || { printf '%s\n' 'Set DATABASE_URL' >&2; exit 1; }
	@GOOSE_DRIVER=postgres GOOSE_DBSTRING="$$DATABASE_URL" "$(GOOSE)" -dir db/migrations -timeout 10s status

migrate-create: $(GOOSE)
	@test -n "$(name)" || { printf '%s\n' 'Usage: make migrate-create name=description' >&2; exit 1; }
	"$(GOOSE)" -dir db/migrations -s create "$(name)" sql

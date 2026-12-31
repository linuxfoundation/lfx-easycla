# Copyright The Linux Foundation and each contributor to LFX.
# SPDX-License-Identifier: MIT

MODULE := github.com/linuxfoundation/lfx-easycla/backend
ENV_FILE ?= import.env.secret

.PHONY: build test lint license-check migrate migrate-down import import-clean import-dry-run verify

## build: compile the commands into bin/
build:
	CGO_ENABLED=0 go build -trimpath -o bin/ ./cmd/...

## test: unit tests
test:
	go test -race -count=1 ./...

## lint: golangci-lint
lint:
	golangci-lint run ./...

## license-check: every .go file carries the license header
license-check:
	@missing=$$(grep -rL "SPDX-License-Identifier: MIT" --include="*.go" .); \
	if [ -n "$$missing" ]; then echo "Missing license header in:"; echo "$$missing"; exit 1; fi

## migrate: apply the migrations (DATABASE_DSN or DB_* from $(ENV_FILE), never committed)
migrate:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/migrate

## migrate-down: drop the easycla schema
migrate-down:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/migrate down

## import: incremental import of every known table (ARGS adds flags, e.g. ARGS="--tables users --limit 100")
import:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/import $(ARGS)

## import-clean: empty the easycla tables and import everything again
import-clean:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/import --clean $(ARGS)

## import-dry-run: read and convert, write nothing
import-dry-run:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/import --dry-run $(ARGS)

## verify: compare a complete import with the source and print JSON
verify:
	@set -a && . ./$(ENV_FILE) && set +a && go run ./cmd/verify $(ARGS)

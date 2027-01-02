SHELL := /bin/bash

GO ?= go
BIN_DIR ?= bin

API_PKG := ./cmd/api
MIGRATION_PKG := ./cmd/migration

# Optional build flags
LDFLAGS ?=
GCFLAGS ?=
BUILD_TAGS ?=
BUILD_FLAGS := $(if $(BUILD_TAGS),-tags '$(BUILD_TAGS)') $(if $(LDFLAGS),-ldflags '$(LDFLAGS)') $(if $(GCFLAGS),-gcflags '$(GCFLAGS)')

.PHONY: all help build api migration run-api run-migration agent mock tidy test test-postgres e2e clean

all: build ## Build both binaries

help: ## Show this help
	@echo "Usage: make [target] [VAR=VALUE]"
	@echo
	@echo "Targets:"
	@grep -E '^[a-zA-Z0-9_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-18s %s\n", $$1, $$2}'
	@echo
	@echo "Variables (override with VAR=VALUE):"
	@printf "  %-18s %s\n" "BIN_DIR"    "$(BIN_DIR) (output directory)"
	@printf "  %-18s %s\n" "BUILD_TAGS" "$(BUILD_TAGS) (space-separated build tags)"
	@printf "  %-18s %s\n" "LDFLAGS"    "$(LDFLAGS) (linker flags)"
	@printf "  %-18s %s\n" "GCFLAGS"    "$(GCFLAGS) (compiler flags)"
	@echo
	@echo "Examples:"
	@echo "  make build"
	@echo "  make api BUILD_TAGS='prod'"
	@echo "  make run-api"
	@echo "  make clean"

build: api migration ## Build both cmd/api and cmd/migration

api: ## Build cmd/api -> bin/api
	@mkdir -p $(BIN_DIR)
	$(GO) build $(BUILD_FLAGS) -o $(BIN_DIR)/api $(API_PKG)

migration: ## Build cmd/migration -> bin/migration
	@mkdir -p $(BIN_DIR)
	$(GO) build $(BUILD_FLAGS) -o $(BIN_DIR)/migration $(MIGRATION_PKG)

run-api: ## Run cmd/api without building
	$(GO) run $(API_PKG)

run-migration: ## Run cmd/migration without building, e.g. make run-migration ARGS="create user add_phone"
	$(GO) run $(MIGRATION_PKG) $(ARGS)

agent: ## Build the Jentera Agent files that the API hands to servers (AGENT_DIR)
	bash scripts/build-agent

mock: ## Run Jentera with a pretend login provider, server, and database (needs Docker)
	$(GO) run ./test/mock/start

tidy: ## Go mod tidy
	$(GO) mod tidy

test: ## Run all tests (repository tests skip without TEST_DATABASE_URL)
	$(GO) test ./...

test-postgres: ## Run all tests against a throwaway PostgreSQL, e.g. make test-postgres ARGS="-race -count=1 ./..."
	bash test/run-go-tests.sh $(ARGS)

e2e: ## Test everything against a pretend login provider and a real sshd (needs Docker)
	$(GO) test -tags e2e -count=1 -timeout 20m ./test/e2e

clean: ## Remove build artifacts
	rm -rf $(BIN_DIR) agent

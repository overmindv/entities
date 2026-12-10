LOCAL_BIN := $(CURDIR)/bin
GOLANGCI_LINT_VERSION := v2.15.0
GOLANGCI_LINT := $(LOCAL_BIN)/golangci-lint-$(GOLANGCI_LINT_VERSION)
DATABASE_URL ?= postgres://entities:entities@localhost:5432/entities?sslmode=disable
MIGRATION_PGOPTIONS ?= -c lock_timeout=5s -c statement_timeout=15min

.PHONY: run build test lint migrate-up migrate-down tidy

# Запуск сервиса на хосте
run:
	go run ./cmd/entities

# Сборка сервиса
build:
	go build ./...

# Запуск unit/API тестов
test:
	go test -race ./...

# Проверка линтером
lint: $(GOLANGCI_LINT)
	$(GOLANGCI_LINT) run

# Миграции через parker (goose внутри бинарника entities)
migrate-up:
	PGOPTIONS="$${PGOPTIONS:-$(MIGRATION_PGOPTIONS)}" go run ./cmd/entities migrate --dir migrations --dsn "$(DATABASE_URL)" up

# Откатить миграцию
migrate-down:
	PGOPTIONS="$${PGOPTIONS:-$(MIGRATION_PGOPTIONS)}" go run ./cmd/entities migrate --dir migrations --dsn "$(DATABASE_URL)" down

# Обновление go mod
tidy:
	go mod tidy

$(GOLANGCI_LINT):
	GOBIN="$(LOCAL_BIN)" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)
	mv "$(LOCAL_BIN)/golangci-lint" "$@"

.PHONY: jet-db jet-generate jet-check

# Запуск выделенной PostgreSQL и применение миграций схемы
jet-db:
	docker compose -f compose.jet.yaml up -d --wait
	@go run ./internal/cmd/jetdb

jet-generate:
	@sh scripts/jet.sh generate

jet-check:
	@sh scripts/jet.sh check

.PHONY: docker-context-check

docker-context-check:
	@sh tests/contract/docker_context_test.sh

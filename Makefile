.PHONY: run-api seed build test test-db

# Local PostgreSQL from `docker compose up -d postgres`. Database tests each
# work in their own throwaway schema, so the dev database is safe to use.
TEST_DATABASE_URL ?= postgres://statements:statements@localhost:$(or $(POSTGRES_PORT),5432)/statements?sslmode=disable

run-api: ; go run ./cmd/api
seed:    ; go run ./cmd/seed
build:   ; go build -o bin/ ./cmd/...
test:    ; go test ./...
test-db: ; TEST_DATABASE_URL='$(TEST_DATABASE_URL)' go test -race ./...

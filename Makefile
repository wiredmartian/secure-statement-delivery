.PHONY: run-api seed build test up down stack docker-build

IMAGE ?= secure-statement-delivery

run-api:    ; go run ./cmd/api
seed:       ; go run ./cmd/seed
build:      ; go build -o bin/ ./cmd/...
test:       ; go test ./...

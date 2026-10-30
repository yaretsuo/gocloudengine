APP      := app
BIN_DIR  := bin
GO       ?= go
VERSION  := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS  := -s -w -X main.Version=$(VERSION)

.PHONY: build run test test-integration migrate-up migrate-down migrate-reset migrate-version lint vet fmt cover docker-build

build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN_DIR)/$(APP) ./cmd/app

run:
	$(GO) run ./cmd/app serve

test:
	$(GO) test -race -count=1 ./...

test-integration:
	$(GO) test -race -count=1 -tags=integration ./test/integration/...

migrate-up:
	$(GO) run ./cmd/app migrate up

migrate-down:
	$(GO) run ./cmd/app migrate down

migrate-reset:
	$(GO) run ./cmd/app migrate reset

migrate-version:
	$(GO) run ./cmd/app migrate version

lint:
	golangci-lint run ./...

vet:
	$(GO) vet ./...

fmt:
	gofmt -w cmd internal

cover:
	$(GO) test -race -count=1 -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out

docker-build:
	docker build -t gocloudengine:$(VERSION) .

PREFIX  ?= $(HOME)/.local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test lint e2e sandbox install check

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/delegate ./cmd/delegate

test:
	go test -race ./...

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...
	golangci-lint run ./...

# Runs a real Claude Code worker in Herdr Core. Uses your Claude quota.
e2e: build
	go test -tags e2e -count=1 -timeout 15m -v ./e2e/...

# Installs with install.sh into a temporary HOME and runs the MCP flow with a
# fake claude and a private Herdr Core. No model, no API key, no real configs.
sandbox:
	./scripts/sandbox-test.sh

check: lint test

install: build
	install -d $(PREFIX)/bin
	install -m 0755 bin/delegate $(PREFIX)/bin/delegate

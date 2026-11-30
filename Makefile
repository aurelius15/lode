BINARY   := lode
PKG      := ./cmd/lode
VERSION  ?= $(shell git describe --tags --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null)
DATE     ?= $(shell date -u +%Y-%m-%d)
LDFLAGS  := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)
# `docker compose` plugin if available, else the standalone docker-compose.
COMPOSE  := $(shell docker compose version >/dev/null 2>&1 && echo "docker compose" || echo docker-compose) -f testdata/docker-compose.yml

export CGO_ENABLED := 0
export LODE_TEST_PASSWORD ?= lode-test

.PHONY: build test lint it it-up it-down clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

test:
	go test ./...

lint:
	golangci-lint run ./...

# Integration tests against the services in testdata/docker-compose.yml.
it: it-up
	go test -tags integration -count=1 ./...

it-up:
	$(COMPOSE) up -d --wait

it-down:
	$(COMPOSE) down -v

clean:
	rm -f $(BINARY)

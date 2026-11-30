BINARY   := lode
PKG      := ./cmd/lode
VERSION  ?= $(shell git describe --tags --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null)
DATE     ?= $(shell date -u +%Y-%m-%d)
LDFLAGS  := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)
# Release platforms (SPEC §3).
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64
# `docker compose` plugin if available, else the standalone docker-compose.
COMPOSE  := $(shell docker compose version >/dev/null 2>&1 && echo "docker compose" || echo docker-compose) -f testdata/docker-compose.yml

export CGO_ENABLED := 0
export LODE_TEST_PASSWORD ?= lode-test

.PHONY: build test lint it it-up it-down it-logs clean ci tidy vet race cross vuln

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

test:
	go test ./...

lint:
	golangci-lint run ./...

# Everything CI checks except the integration tests (`make it`).
ci: tidy vet lint test race build cross vuln

# Fails if go.mod / go.sum are not tidy.
tidy:
	go mod tidy -diff

vet:
	go vet ./...

# The race detector needs cgo; only the tests use it, never the binary.
race:
	CGO_ENABLED=1 go test -race -count=1 ./...

# Compile every release platform (binaries are discarded).
cross:
	@for p in $(PLATFORMS); do \
		echo "go build $$p"; \
		GOOS=$${p%/*} GOARCH=$${p#*/} go build -trimpath -o /dev/null $(PKG) || exit 1; \
	done

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@latest ./...

# Integration tests against the services in testdata/docker-compose.yml.
it: it-up
	go test -tags integration -count=1 ./...

it-up:
	$(COMPOSE) up -d --wait

it-down:
	$(COMPOSE) down -v

it-logs:
	$(COMPOSE) ps
	$(COMPOSE) logs --no-color --tail 200

clean:
	rm -f $(BINARY)

BINARY   := lode
PKG      := ./cmd/lode
# Tag without its "v" (v0.1.0 → 0.1.0), as goreleaser's {{ .Version }}.
VERSION  ?= $(or $(patsubst v%,%,$(shell git describe --tags --dirty 2>/dev/null)),dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null)
DATE     ?= $(shell date -u +%Y-%m-%d)
LDFLAGS  := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) -X main.date=$(DATE)
# Release platforms (SPEC §3).
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64
# `docker compose` plugin if available, else the standalone docker-compose.
COMPOSE  := $(shell docker compose version >/dev/null 2>&1 && echo "docker compose" || echo docker-compose) -f testdata/docker-compose.yml

export CGO_ENABLED := 0
export LODE_TEST_PASSWORD ?= lode-test

.PHONY: build install test lint it it-names it-up it-down it-logs seed clean ci tidy vet race cross vuln man formula-tag release-check release-snapshot release-dry brew-formula demo

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BINARY) $(PKG)

# The binary and lode(1) under PREFIX (e.g. `make install PREFIX=~/.local`).
PREFIX ?= /usr/local
install: build
	install -d $(DESTDIR)$(PREFIX)/bin $(DESTDIR)$(PREFIX)/share/man/man1
	install -m 0755 $(BINARY) $(DESTDIR)$(PREFIX)/bin/$(BINARY)
	go run ./tools/genman -o $(DESTDIR)$(PREFIX)/share/man/man1/lode.1 -version $(VERSION) -date $(DATE)

test:
	go test ./...

lint:
	golangci-lint run ./...

# Everything CI checks except the integration tests (`make it`); the
# goreleaser check and snapshot only when goreleaser is installed, and the
# tap's formula only from a snapshot in dist/.
ci: tidy vet lint test race build cross vuln formula-tag release-dry brew-formula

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

# lode(1), generated from the CLI's own definitions (tools/genman); not
# committed: the release build generates it too.
man:
	go run ./tools/genman -o manpages/lode.1.gz -version $(VERSION) -date $(DATE)

# The release tag Formula/lode.rb names, checked against the remote's
# tags (tools/formulatag): tag=… and new=true|false for CI's release job.
formula-tag:
	go run ./tools/formulatag

# goreleaser (https://goreleaser.com, v2): validate .goreleaser.yaml, or
# build every archive and the checksums into dist/
# without publishing anything.
release-check:
	goreleaser check

release-snapshot:
	goreleaser release --snapshot --clean

# Both, when goreleaser is installed (CI's cross job always runs them).
release-dry:
	@if command -v goreleaser >/dev/null 2>&1; then \
		$(MAKE) --no-print-directory release-check release-snapshot; \
	else \
		echo "goreleaser not installed (brew install goreleaser): skipping release-check release-snapshot"; \
	fi

# The Homebrew tap's formula (tools/brewformula) rendered from the
# snapshot's dist/checksums.txt into dist/lode.rb, as the tap workflow
# renders a release's: fails if an archive it installs is missing or
# renamed. Skipped when there is no dist/ (make release-snapshot).
brew-formula:
	@if [ -d dist ]; then \
		go run ./tools/brewformula -snapshot -checksums dist/checksums.txt -o dist/lode.rb; \
	else \
		echo "no dist/ (make release-snapshot): skipping brew-formula"; \
	fi

# The README's GIF (docs/demo.gif) from docs/demo.tape: needs vhs
# (brew install vhs) and the seeded services; ./lode runs on PATH.
demo: build seed
	PATH="$(CURDIR):$$PATH" vhs docs/demo.tape

# Integration tests against the seeded services in testdata/docker-compose.yml:
# only the TestIntegration* tests of the packages that have them (files
# tagged `integration`); the unit tests run in `make test`. The packages run
# at the same time against the same services: what a test creates there is
# named lode_it_* / lode-it-*, and the checks that count tables or consumer
# groups leave those out (docs/development.md, Conventions).
IT_FILES = $(shell grep -rl --include='*_test.go' '^//go:build integration' cmd internal tools)
IT_PKGS  = $(addprefix ./,$(sort $(dir $(IT_FILES))))

it: it-names seed
	go test -tags integration -count=1 -run '^TestIntegration' $(IT_PKGS)

# Fails if an integration-tagged file has a test `make it` would skip.
it-names:
	@bad=$$(grep -Hn '^func Test' $(IT_FILES) /dev/null | grep -v -e ':func TestIntegration' -e ':func TestMain('); \
	if [ -n "$$bad" ]; then echo "integration tests must be named TestIntegration*:"; echo "$$bad"; exit 1; fi

it-up:
	$(COMPOSE) up -d --wait

# Sample data (SPEC §9). Idempotent: the SQL scripts drop and recreate what
# they own (their clients run inside the containers and read the password
# from the container's own environment); tools/kafkaseed creates missing
# Kafka topics, fills empty ones and commits the lagging group;
# tools/redisseed rewrites its keys on Redis, Valkey (password from the
# environment, never argv) and the cluster.
seed: it-up
	$(COMPOSE) exec -T postgres psql -q -v ON_ERROR_STOP=1 -U lode -d lode < testdata/seed/postgres.sql
	$(COMPOSE) exec -T mysql sh -c 'MYSQL_PWD="$$MYSQL_ROOT_PASSWORD" exec mysql -uroot --batch --silent' < testdata/seed/mysql.sql > /dev/null
	$(COMPOSE) exec -T mariadb sh -c 'MYSQL_PWD="$$MARIADB_ROOT_PASSWORD" exec mariadb -uroot --batch --silent' < testdata/seed/mysql.sql > /dev/null
	go run ./tools/kafkaseed -brokers localhost:19092
	go run ./tools/redisseed -url redis://localhost:16379/0
	go run ./tools/redisseed -url redis://default@localhost:16380/0 -password-env LODE_TEST_PASSWORD
	go run ./tools/redisseed -url redis://localhost:17000 -cluster

it-down:
	$(COMPOSE) down -v

it-logs:
	$(COMPOSE) ps
	$(COMPOSE) logs --no-color --tail 200

clean:
	rm -rf $(BINARY) dist manpages

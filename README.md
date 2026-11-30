# lode

[![CI](https://github.com/aurelius15/lode/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/aurelius15/lode/actions/workflows/ci.yml)

Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Apache Kafka — one connection picker, a workspace built for each connection type.

See [SPEC.md](SPEC.md) for the product spec and [docs/decisions.md](docs/decisions.md) for choices made along the way.

## Status

In development. Milestones (SPEC §10):

| # | Scope | Status |
|---|---|---|
| M1 | Config, secrets, `lode ls` / `lode check`, connection picker | done |
| M2 | SQL Tables tab, Data view, record view | done |
| M3 | SQL Query tab: editor, grid, cancel, history, export | done |
| M4 | Kafka Topics, Messages, produce | planned |
| M5 | Kafka Groups with lag, offset reset wizard | planned |
| M6 | Redis Keys tab and Console | planned |
| M7 | Activity / Info / Brokers tabs, `ctrl+o` switcher, hand-off, read-only end to end | planned |
| M8 | Releases, Homebrew tap, docs | planned |

## Try it

```sh
make build
./lode config path                 # where the config lives
./lode config edit                 # create it from a template and open $EDITOR
./lode ls                          # list connections
./lode check                       # connect + ping all, exit 1 on any failure
./lode                             # connection picker
./lode <name> --tab query          # open a connection directly
```

With the local test services and their sample data (needs Docker):

```sh
make seed                          # start the services, load sample schemas
export LODE_TEST_PASSWORD=lode-test
./lode --config example.config.yaml check
./lode --config example.config.yaml pg-local     # Tables: s schema, enter preview, d DDL
./lode --config example.config.yaml pg-local --tab query   # ctrl+r run, ctrl+c cancel, e/E export
```

Query history is kept per connection in `~/.local/state/lode/history/<conn>.sql` (mode 0600). On `env: prod` connections that are not read-only, statements other than `SELECT` ask for confirmation first; read-only connections are enforced by the server.

Passwords are never stored in the config: use `keychain:<service>/<account>`, `env:<VAR>` or `cmd:<shell command>`.

## Development

```sh
make ci      # tidy, vet, lint, test, race, build, cross-compile, govulncheck
make it      # seed testdata/docker-compose.yml and run the integration tests
go test ./internal/tui/... -run Golden -update   # refresh golden files
```

CI runs the same targets on every pull request; the `ci-ok` check gates merges. Workflow, CI jobs and conventions: [docs/development.md](docs/development.md).

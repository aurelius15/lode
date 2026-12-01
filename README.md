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
| M4 | Kafka Topics, Messages, produce | done |
| M5 | Kafka Groups with lag, offset reset wizard | done |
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
./lode --config example.config.yaml kafka-local  # Topics: enter messages, p produce; Messages: o start, f follow
./lode --config example.config.yaml kafka-local --tab groups   # lag; enter details; o reset offsets (Empty groups)
```

Query history is kept per connection in `~/.local/state/lode/history/<conn>.sql` (mode 0600). On `env: prod` connections that are not read-only, statements other than `SELECT` ask for confirmation first; read-only connections are enforced by the server.

Kafka messages are read with direct partition assignment: browsing never joins a consumer group and never commits offsets. The Messages tab keeps the newest `defaults.kafka_buffer` messages (default 5,000, at most 100,000) in memory; `e` exports the filtered buffer as JSON lines. The Groups tab shows consumer-group lag (end − committed per partition; partitions without a commit show `–`), refreshed every `defaults.refresh` and backing off up to 30 s when the cluster is slow. `o` resets a group's offsets — earliest, latest, a timestamp, an exact offset or a shift — after a dry run and typing the group's name; Kafka only allows this while the group is Empty, so lode refuses groups with members. Producing and offset resets are refused on read-only connections — lode's read-only mode is a guardrail; the real protection is a Kafka ACL without write permissions.

Passwords are never stored in the config: use `keychain:<service>/<account>`, `env:<VAR>` or `cmd:<shell command>`.

## Development

```sh
make ci      # tidy, vet, lint, test, race, build, cross-compile, govulncheck
make it      # seed testdata/docker-compose.yml and run the integration tests
go test ./internal/tui/... -run Golden -update   # refresh golden files
```

CI runs the same targets on every pull request; the `ci-ok` check gates merges. Workflow, CI jobs and conventions: [docs/development.md](docs/development.md).

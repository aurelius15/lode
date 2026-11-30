# lode

Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Apache Kafka — one connection picker, a workspace built for each connection type.

Status: in development (M1: config, secrets, CLI and connection picker). See [SPEC.md](SPEC.md) and [docs/decisions.md](docs/decisions.md).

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

With the local test services (needs Docker):

```sh
make it-up
export LODE_TEST_PASSWORD=lode-test
./lode --config example.config.yaml check
./lode --config example.config.yaml
```

Passwords are never stored in the config: use `keychain:<service>/<account>`, `env:<VAR>` or `cmd:<shell command>`.

## Development

```sh
make test    # unit tests (miniredis, kfake, teatest goldens)
make lint    # golangci-lint
make it      # integration tests against testdata/docker-compose.yml
go test ./internal/tui -run Golden -update   # refresh golden files
```

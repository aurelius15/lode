# Contributing to lode

Bug reports, ideas and pull requests are welcome. For a security issue,
do not open an issue: see [SECURITY.md](SECURITY.md).

## Issues

- **Bugs**: include `lode --version`, the OS and terminal, the engine and
  its version, what you did and what happened. A `--debug` log
  (`~/.local/state/lode/debug.log`) helps; it never contains passwords,
  but check it for host names you would rather not share.
- **Features**: say what you are trying to do, not only the key or screen
  you have in mind. The scope is set by [SPEC.md](SPEC.md) §2; open an
  issue before a large change so we can agree on it first.

## Setup

- Go — the version in `go.mod`; the binary is built with `CGO_ENABLED=0`.
- `golangci-lint` v2.15+.
- Docker (Docker Desktop or Colima with ≥ 2 GiB) for the integration
  tests and the local services.

```sh
make build seed                    # ./lode, plus every engine on localhost with sample data
export LODE_TEST_PASSWORD=lode-test
./lode --config example.config.yaml
```

## Before you open a pull request

```sh
make ci     # tidy, vet, lint, test, race, build, cross-compile, govulncheck
make it     # integration tests against testdata/docker-compose.yml
```

- After an intended UI change, refresh the golden files and read the diff:
  `go test ./internal/tui -run Golden -update`, then
  `git diff -- '*.golden'` (with `-update` the tests always pass, so the
  diff is the check).
- Add tests with the code: unit tests, a golden for a new screen, an
  integration test for new SQL or commands.
- When behaviour changes (a key, a screen, a rule, a default), update
  [SPEC.md](SPEC.md) in the same pull request: it describes lode as it
  is. Record a choice the spec leaves open in a new section at the end of
  [docs/decisions.md](docs/decisions.md).
- Fill in the [pull request template](.github/pull_request_template.md).
  CI runs the same Makefile targets; the `ci-ok` check must be green.

## Rules that matter here

- All I/O runs in `tea.Cmd`s; `Update` and `View` never block.
- Engine-specific SQL lives only in the dialect files, one named constant
  per query, with the versions it was checked against.
- Read-only mode and secrets handling are safety features: a change that
  touches them needs tests that show writes are still refused and
  passwords still never reach logs, history, the screen or another
  program's arguments.
- Never put real hosts, credentials or secrets in code, tests, fixtures or
  commits. Test configs use `localhost` and `env:` / `cmd:` password
  sources.
- New dependencies need a clear reason (SPEC §3), noted in
  `docs/decisions.md`.

More detail — make targets, CI jobs, conventions — is in
[docs/development.md](docs/development.md).

By contributing you agree that your contribution is licensed under the
[MIT licence](LICENSE).

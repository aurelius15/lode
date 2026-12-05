# Development

How lode is built, tested and shipped. The product spec is
[SPEC.md](../SPEC.md); choices the spec leaves open are in
[decisions.md](decisions.md); per-milestone briefs are in [tasks/](tasks/).

## Prerequisites

- Go — the version in `go.mod` (`CGO_ENABLED=0` for the binary).
- `golangci-lint` v2.15+ (`brew install golangci-lint`).
- Docker for integration tests (Docker Desktop or Colima with ≥ 2 GiB).
- Optional, for the hand-off keys: `usql`, `redis-cli` / `valkey-cli`, `kcat`.
- Optional, for releases and the README GIF: `goreleaser` v2 and `vhs`
  (`brew install goreleaser vhs`).

## Make targets

| Target | What it does |
|---|---|
| `make build` | Build `./lode` with version ldflags |
| `make test` | Unit tests (miniredis, kfake, teatest goldens) |
| `make lint` | `golangci-lint` (config in `.golangci.yml`, gofmt + goimports included) |
| `make ci` | Everything CI checks except integration: `tidy vet lint test race build cross vuln formula-tag release-dry` (the goreleaser check and snapshot run only when goreleaser is installed) |
| `make tidy` | Fails if `go.mod` / `go.sum` are not tidy |
| `make race` | Tests with the race detector (cgo on for tests only) |
| `make cross` | Compile darwin/linux × amd64/arm64 |
| `make vuln` | `govulncheck` against the module |
| `make it` | Start `testdata/docker-compose.yml`, seed it and run the `TestIntegration*` tests (`-tags integration`) of the packages that have them; the unit tests are `make test`'s |
| `make it-names` | Fails if an `integration`-tagged test file has a test not named `TestIntegration*` (which `make it` would skip) |
| `make seed` | Start the services and (re)load the sample data: `testdata/seed` for SQL, `tools/kafkaseed` for Kafka, `tools/redisseed` for Redis, Valkey and the cluster (idempotent) |
| `make it-down` / `make it-logs` | Stop the services / show their logs |
| `make man` | Generate `manpages/lode.1.gz` from the CLI's own definitions (`tools/genman`; not committed) |
| `make install` | build, then install `lode` and `lode(1)` under `PREFIX` (default `/usr/local`) |
| `make formula-tag` | Print the release tag `Formula/lode.rb` names (`tag=…`, `new=true\|false`); fails unless it is one stable `vX.Y.Z` not below the latest tag on `origin` (`tools/formulatag`) |
| `make release-check` / `make release-snapshot` | `goreleaser check` / build every archive and the checksums into `dist/` without publishing |
| `make demo` | Re-record `docs/demo.gif` from `docs/demo.tape` with vhs against the seeded services |

Refresh golden files after an intended UI change, then read the diff:

```sh
go test ./internal/tui/... -run Golden -update
git diff -- '*.golden'
```

## CI

GitHub Actions, [.github/workflows/ci.yml](../.github/workflows/ci.yml). Every
check job runs a Makefile target, so a CI failure reproduces locally with the
same command.

| Job | Runs on | Steps |
|---|---|---|
| `lint` | every PR and `main` | `make tidy`, golangci-lint, `make vuln` |
| `test` | every PR and `main` | `make vet test build` |
| `cross` | every PR and `main` | `make formula-tag` (the formula's release tag, for `release`), `make cross`, then `make release-check release-snapshot` (goreleaser; own job so it runs in parallel) |
| `race` | every PR and `main` | `make race` (own job so it runs in parallel) |
| `integration` | every PR and `main` | `make it` against the compose stack (Postgres 17, MySQL 8.4, MariaDB 11.4, Redis 7.4, Valkey 8, Redis cluster, Kafka 3.9) |
| `macos` | `main`, manual runs, and every PR once the repository is public | `make vet test build` on macOS (10× runner cost while private, so not per PR then) |
| `ci-ok` | always | Gate: fails unless every job above passed or was skipped |
| `release` | pushes to `main`, after `ci-ok` passed | If the formula's tag does not exist yet: tag this commit and publish the release with goreleaser (`contents: write`); otherwise nothing. Not part of the gate. See [releasing.md](releasing.md) |

Each check job sets Go up with
[.github/actions/setup-go](../.github/actions/setup-go/action.yml): the
version in `go.mod` and a module + build cache of its own, restored from
the newest one that job saved on `main`. Only pushes to `main` save
caches (the job's last step), so a PR starts from `main`'s warm build.
Both release paths' goreleaser steps restore the `cross` job's cache.

Merging a PR that bumps the `tag:` in `Formula/lode.rb` releases it: the
`release` job tags the merge commit and publishes it once that run's
`ci-ok` passed. A `v*` tag pushed by hand (pre-releases, or the fallback)
runs [.github/workflows/release.yml](../.github/workflows/release.yml)
instead: the tag must be on `main`, the whole CI above runs on it, then
goreleaser publishes. See [releasing.md](releasing.md).

**`ci-ok` is the merge gate.** Never merge a PR whose `ci-ok` is not
green. A private repository on the free plan has no branch protection, so
until the repository is public and its `main` ruleset requires `ci-ok`
([releasing.md](releasing.md#repository-settings)), nothing enforces it.
New pushes to a PR cancel its older runs.

## Milestone workflow

Milestones (SPEC §10) are built one at a time, in order. The project runs in
**autonomous mode**: an agent takes a milestone from brief to merged PR
without waiting for human approval, as long as every gate passes.

1. **Branch** `m<n>` from the latest `origin/main`.
2. **Brief.** Write `docs/tasks/M<n>.md` (scope, out of scope, done-when) from
   SPEC §10 and the sections it references, if it does not exist yet.
3. **Loop until clean:**
   - *implement* the next slice;
   - *test*: `make ci`, and `make it` when Docker runs; add tests with the
     code (unit, golden for new screens, integration for new SQL / commands);
   - *review*: a review pass over the whole branch diff (`/code-review` or a
     reviewer subagent) for correctness, SPEC conformance, safety rules
     (read-only, secrets, no blocking I/O in `Update` / `View`) and
     simplification; fix every real finding, then test again.
4. **Docs** in the same branch: README status table, new decisions in
   `docs/decisions.md`, keys in help overlays, SPEC deviations called out.
5. **Commit** `M<n>: <summary>` (later commits on the branch `M<n>: <what>`),
   push, open a PR into `main` with the template.
6. **CI**: fix until `ci-ok` is green.
7. **Merge** by squash (`gh pr merge <n> --squash --delete-branch`) once
   `ci-ok` is green — no human approval needed. The PR title
   `M<n>: <summary>` becomes the commit on `main`. Then stop; the next
   milestone starts from the new `main`.

If a milestone needs something only a human can provide (a token, a new
repository, a paid service), finish everything else, document the missing
step in the PR and the brief, and say so instead of working around it.

## Conventions

- Layout follows the [Standard Go Project Layout](https://github.com/golang-standards/project-layout):
  binaries in `cmd/`, everything else in `internal/` as sketched in SPEC §8.
- All I/O runs in `tea.Cmd`s; `Update` and `View` never block. Every request
  has a context with `defaults.timeout`; leaving a view cancels its requests.
- Engine-specific SQL lives only in the dialect files, one named constant per
  query with a comment saying which versions it was checked against.
- Reuse components (`splitlist`, `grid`, `filterbar`, `confirm`, …) across
  tabs instead of per-tab widgets. Make text inputs and areas with
  `components.NewTextInput` / `NewTextArea` (lint enforces it): the TUI
  tests turn their cursor blink off, which keeps `internal/tui` fast.
- Integration tests go in files tagged `//go:build integration` and are
  named `TestIntegration*` (`make it-names` checks). `make it` runs the
  packages at the same time against the same compose services, so a test
  names what it creates there `lode_it_…` (SQL tables and views) or
  `lode-it…` (Kafka topics and groups, Redis keys and channels), and a
  check that counts or lists what is on a server leaves those out: the
  seed and lode never use these prefixes.
- Dependencies: only those in SPEC §3 unless there is a clear reason, which
  goes into `docs/decisions.md`. Use the latest release of anything new.
- Never put real hosts, credentials or secrets in code, tests, fixtures or
  commits. Test configs use `localhost` and `env:` / `cmd:` password sources.

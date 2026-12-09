# Development

How lode is built, tested and shipped. What lode does is
[SPEC.md](../SPEC.md); choices the spec leaves open are in
[decisions.md](decisions.md); releasing is [releasing.md](releasing.md).
How v1 was planned and built is in [history/](history/) (a record, not
maintained).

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
| `make ci` | Everything CI checks except integration: `tidy vet lint test race build cross vuln release-tag release-dry brew-formula` (the goreleaser check and snapshot run only when goreleaser is installed, the tap's formula only when there is a `dist/`) |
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
| `make release-tag` | Print the release tag `RELEASE` names (`tag=…`, `new=true\|false`); fails unless the file is one line, a stable `vX.Y.Z` not below the latest tag on `origin` (`tools/releasetag`) |
| `make release-check` / `make release-snapshot` | `goreleaser check` / build every archive and the checksums into `dist/` without publishing |
| `make brew-formula` | Render the Homebrew tap's formula from the snapshot's `dist/checksums.txt` into `dist/lode.rb`, as the tap workflow does for a release (`tools/brewformula`); fails if an archive it installs is missing or renamed. Skipped when there is no `dist/` |
| `make demo` | Re-record `docs/demo.gif` from `docs/demo.tape` with vhs against the seeded services |

Refresh golden files after an intended UI change, then read the diff:

```sh
go test ./internal/tui -run Golden -update
git diff -- '*.golden'
```

Name the package, not `./internal/tui/...`: the `-update` flag exists only
in `internal/tui`, the one package with golden files, so the other
packages fail with `flag provided but not defined`. A run with `-update`
always passes (it compares the output with what it just wrote), so the
diff is the check.

## CI

GitHub Actions, [.github/workflows/ci.yml](../.github/workflows/ci.yml). Every
check job runs a Makefile target, so a CI failure reproduces locally with the
same command.

| Job | Runs on | Steps |
|---|---|---|
| `lint` | every PR and `main` | `make tidy`, golangci-lint, `make vuln` |
| `test` | every PR and `main` | `make vet test build` |
| `cross` | every PR and `main` | `make release-tag` (the release tag in `RELEASE`, for `release`), `make cross`, then `make release-check release-snapshot` (goreleaser; own job so it runs in parallel) and `make brew-formula` on the snapshot |
| `race` | every PR and `main` | `make race` (own job so it runs in parallel) |
| `integration` | every PR and `main` | `make it` against the compose stack (Postgres 17, MySQL 8.4, MariaDB 11.4, Redis 7.4, Valkey 8, Redis cluster, Kafka 3.9) |
| `macos` | every PR, `main` and manual runs | `make vet test build` on macOS (the job's condition skips PRs only while the repository is private, where macOS minutes cost 10×) |
| `ci-ok` | always | Gate: fails unless every job above passed or was skipped |
| `release` | pushes to `main`, after `ci-ok` passed | If the tag `RELEASE` names does not exist yet: tag this commit and publish the release with goreleaser (`contents: write`); otherwise nothing. Not part of the gate. See [releasing.md](releasing.md) |
| `tap` | pushes to `main`, after `release` published a release | Calls [tap.yml](../.github/workflows/tap.yml): writes the release's formula to `aurelius15/homebrew-tap` (environment `homebrew-tap`). Skipped otherwise; not part of the gate. See [releasing.md](releasing.md#homebrew-tap) |

Each check job sets Go up with
[.github/actions/setup-go](../.github/actions/setup-go/action.yml): the
version in `go.mod` and a module + build cache of its own, restored from
the newest one that job saved on `main`. Only pushes to `main` save
caches (the job's last step), so a PR starts from `main`'s warm build.
Both release paths' goreleaser steps restore the `cross` job's cache.

Merging a PR that bumps the tag in `RELEASE` releases it: the
`release` job tags the merge commit and publishes it once that run's
`ci-ok` passed, then the `tap` job updates the Homebrew tap. A `v*` tag
pushed by hand (pre-releases, or the fallback) runs
[.github/workflows/release.yml](../.github/workflows/release.yml)
instead: the tag must be on `main` (and, if stable, be the one `RELEASE`
names), the whole CI above runs on it, then goreleaser publishes and,
for a stable tag, tap.yml updates the tap. See
[releasing.md](releasing.md).

**`ci-ok` is the merge gate.** Never merge a PR whose `ci-ok` is not
green. The `main` ruleset requires a pull request and the `ci-ok` check
([releasing.md](releasing.md#repository-settings)), so GitHub enforces it
too. New pushes to a PR cancel its older runs.

## Workflow

Every change — a feature, a fix, CI or docs — is one branch and one pull
request. The project runs in **autonomous mode**: an agent takes a change
from request to merged PR without waiting for human approval, as long as
every gate passes.

1. **Branch** from the latest `origin/main`.
2. **Read** the [SPEC.md](../SPEC.md) sections the change touches, and
   the [decisions.md](decisions.md) sections behind them.
3. **Loop until clean:**
   - *implement* the next slice;
   - *test*: `make ci`, and `make it` when Docker runs; add tests with the
     code (unit, golden for new or changed screens, integration for new
     SQL / commands);
   - *review*: a review pass over the whole branch diff (`/code-review` or
     a reviewer subagent) for correctness, SPEC conformance, safety rules
     (read-only, secrets, no blocking I/O in `Update` / `View`) and
     simplification; fix every real finding, then test again.
4. **Docs** in the same branch:
   - `SPEC.md` when behaviour changes — a key, a screen, a rule, a
     default (SPEC §12);
   - a new section at the end of `docs/decisions.md` for the choices the
     spec leaves open, headed `## After v<latest release> — <topic>`;
   - README (features, keys) and help overlays for user-visible changes
     (the man page is generated from the code);
   - goldens refreshed and their diff read.
5. **Commit and PR**: push and open a PR into `main` with the template.
   The title is a plain imperative summary (`Order the Data view by a
   column`); it becomes the squash commit on `main`.
6. **CI**: fix until `ci-ok` is green.
7. **Merge** by squash (`gh pr merge <n> --squash --delete-branch`) once
   `ci-ok` is green — no human approval needed. Then stop: releasing is a
   separate step, taken when asked ([releasing.md](releasing.md)).

If a change needs something only a human can provide (a token, a new
repository, a paid service, the manual check below), finish everything
else, say what is missing in the PR, and do not work around it.

## Manual check: terminals and themes

The one acceptance check (SPEC §11) no test covers. Goldens are dark
120×30 and `TestViewFitsTerminal` checks every screen's width from 80×24
to 200×50, but real terminals render colours, wide characters, the mouse
and the clipboard their own way. Run it before a release that changes how
screens render, and say in the PR which terminals were checked.

With `make build`, `make seed` and `export LODE_TEST_PASSWORD=lode-test`,
in each of **macOS Terminal, iTerm2, Ghostty and WezTerm**, once with a
**dark** and once with a **light** profile:

1. Resize the window to 80×24 (`printf '\e[8;24;80t'` in Terminal /
   iTerm2, or the terminal's own setting) and run
   `./lode --config example.config.yaml`. The picker shows every
   connection with a status dot; text is readable (no dark-on-dark or
   light-on-light); `pg-prod-sim` has a red `PROD` / `READ-ONLY` header
   when opened.
2. `enter` on `pg-local`: Tables lists `public` tables; `enter` on
   `orders` previews rows; `esc`, `2`, type `select pg_sleep(30);`,
   `ctrl+r`, then `ctrl+c` cancels it.
3. `ctrl+o`, type `redis`, `enter` on `redis-local`: `t` shows the key
   tree; `enter` on a hash shows its fields; the mouse wheel scrolls the
   list; clicking a row selects it.
4. `ctrl+o` → `kafka-local`, `enter` on `lode.orders`, `f` follows; new
   messages appear (run `go run ./tools/kafkaseed -brokers
   localhost:19092` in another window if the topic is idle).
5. `y` on a row, then paste in another app: the clipboard has the value
   (OSC 52; Terminal.app falls back to `pbcopy`).
6. `?` shows the help overlay; `q` quits and the terminal is restored
   (prompt, cursor, no stray characters, mouse reporting off).
7. Resize the window while lode runs (smaller and larger): nothing wraps
   or leaves artefacts.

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

# Decisions

Why lode is the way it is: the choices made where the spec was silent,
and where the build departed from the original plan. A log, newest last:
sections are added, not rewritten, so a later section can supersede an
earlier one (the public repository after v0.2.0 supersedes M8's private
one, for example). [SPEC.md](../SPEC.md) says what lode does now; when
the two disagree, SPEC.md and the code are right and this file explains
how they got there. "SPEC §n" refers to SPEC.md's sections.

A change that makes a choice adds a section at the end, headed
`## After v<latest release> — <topic>` ([development.md](development.md#workflow)).

## Contents

- [M1 — config, secrets, CLI and connection picker](#m1--config-secrets-cli-and-connection-picker)
- [Process and CI (between M1 and M2)](#process-and-ci-between-m1-and-m2)
- [M2 — SQL Tables tab, Data view and record view](#m2--sql-tables-tab-data-view-and-record-view)
- [M3 — SQL Query tab](#m3--sql-query-tab)
- [M4 — Kafka Topics, Messages and produce](#m4--kafka-topics-messages-and-produce)
- [M5 — Kafka Groups tab and offset reset](#m5--kafka-groups-tab-and-offset-reset)
- [M6 — Redis Keys tab and Console](#m6--redis-keys-tab-and-console)
- [M7 — Activity, Info and Brokers tabs, switcher, hand-off, read-only end to end](#m7--activity-info-and-brokers-tabs-switcher-hand-off-read-only-end-to-end)
- [M8 — goreleaser, Homebrew tap, README with GIF, man page](#m8--goreleaser-homebrew-tap-readme-with-gif-man-page)
- [After v1 — adding connections from the picker](#after-v1--adding-connections-from-the-picker)
- [After v0.2.0 — public repository](#after-v020--public-repository)
- [After v0.2.1 — user name sources](#after-v021--user-name-sources)
- [After v0.3.0 — export format choice](#after-v030--export-format-choice)
- [After v0.3.0 — faster CI and releases](#after-v030--faster-ci-and-releases)
- [After v0.3.1 — integration packages side by side](#after-v031--integration-packages-side-by-side)
- [After v0.3.1 — releases from the formula bump](#after-v031--releases-from-the-formula-bump)
- [After v0.3.1 — ordering the Data view by a column](#after-v031--ordering-the-data-view-by-a-column)
- [After v0.4.0 — completion in the Query editor and the Console](#after-v040--completion-in-the-query-editor-and-the-console)
- [After v0.5.0 — checks read secrets again](#after-v050--checks-read-secrets-again)
- [After v0.5.1 — README pitch, comparison and Windows](#after-v051--readme-pitch-comparison-and-windows)
- [After v0.5.1 — prebuilt Homebrew formula in aurelius15/homebrew-tap](#after-v051--prebuilt-homebrew-formula-in-aurelius15homebrew-tap)
- [After v0.5.1 — releases from RELEASE; the in-repo formula retired](#after-v051--releases-from-release-the-in-repo-formula-retired)

## M1 — config, secrets, CLI and connection picker

### Configuration

- **Loading never exits.** `config.Load` always returns a config; problems
  are collected with a severity (error / warning), the connection they belong
  to and the line in the file. The home screen shows them; `lode ls` and
  `lode check` print them to stderr.
- **Invalid connections stay listed** (marked `!` / `invalid`) so the user
  can see what is wrong, but cannot be opened or checked. A connection is
  invalid when it has at least one error.
- **Errors vs warnings.** Errors: missing / unknown `type`, missing `url` or
  `brokers`, URL scheme not matching the type, no host, bad port, bad Redis
  DB, unknown `mode` / SASL mechanism, malformed password source, password
  set both in the URL and in `password:`, duplicate or malformed name, and an
  `env` outside `local | dev | stage | prod`. The last one is an error on
  purpose: a typo such as `env: production` would otherwise silently turn off
  the prod read-only default. Warnings: unknown keys (catches `pasword:`),
  keys that have no effect for the type, plain-text passwords, non-zero DB in
  cluster mode, `aws-msk-iam` without TLS, SASL `plain` without TLS.
- **Names** must match `[A-Za-z0-9][A-Za-z0-9._-]*` because they will be
  used in file names (`~/.local/state/lode/history/<conn>.sql`). Duplicate
  names: the first stays valid, later ones are marked invalid and renamed
  `name#<index>` so the list stays unambiguous.
- **YAML anchors / merge keys work.** The file is decoded as a whole first
  (so anchors resolve) and each connection is then validated on its own, so
  one bad entry cannot hide the others. Unknown top-level keys (such as an
  `x-common:` anchor holder) are warnings.
- **URL schemes:** `postgres`, `postgresql`, `pg` for Postgres; `mysql`,
  `mariadb`, `maria` are accepted for both MySQL and MariaDB (the engine
  flavour comes from `type`, which decides e.g. the read-only variable);
  `redis` / `rediss` for Redis.
- **Password in the URL** is accepted with a plain-text warning and is never
  displayed (`RedactedURL`, side panel shows "plain text in url (hidden)").
  URL parse errors are reported without echoing the URL.
- Connections without `env` have no label, a neutral header and are not
  read-only.

### Secrets

- `keychain:<service>/<account>` splits on the **first** `/`. Only the single
  trailing newline printed by `security -w` is removed, so passwords with
  surrounding spaces survive. Exit code 44 is reported as "keychain item not
  found". On non-macOS systems keychain sources fail with a clear error.
- `cmd:` runs `/bin/sh -c <command>` with stdin closed; stdout is trimmed.
  On failure the error includes the exit code and the first line of stderr
  (≤ 200 chars) — never stdout, which may hold the secret.
- **Secret resolution has its own 30 s timeout**, separate from
  `defaults.timeout`, because keychain and password-manager CLIs may wait for
  the user to approve access.
- **The TUI caches resolved secrets in memory** for the life of the process so
  approval prompts appear once; `lode check` does not cache. Failures are not
  cached.
- Resolved secrets are wrapped in `secret.Value`, whose `String`, `GoString`,
  `Format` and `MarshalText` all redact, so a secret cannot leak through
  logging or `%v`. Secrets are handed to drivers through config structs, never
  through DSN strings, URLs or argv.
- Plain-text passwords are shown as "plain text (hidden)".

### Backends (M1 scope: open, ping, version)

- **Check sequence:** resolve the password → open → ping (connects, TLS,
  auth) → a second, timed ping (reported latency is the round trip on an
  established connection, not connect time) → version. The connect / ping /
  version phase is bounded by `defaults.timeout`.
- **A failing version query does not fail the check.** A read-only Redis ACL
  user (`-@dangerous`, as SPEC §7.1 recommends) cannot run `INFO`; the
  connection is still usable.
- Versions are shortened: `16.4`, `8.4.3`, `11.4.4`; Valkey reports
  `valkey 8.0.1`; Kafka shows franz-go's guess from ApiVersions (`3.9`,
  `4.0+`).
- **Read-only is applied at connect time already in M1**: Postgres
  `options=-c default_transaction_read_only=on` (appended to any existing
  `options`), MySQL `transaction_read_only=1`, MariaDB `tx_read_only=1`.
  Postgres sessions also get `application_name=lode`; Redis connections run
  `CLIENT SETNAME lode`.
- SQL uses `database/sql` for all three engines (pgx through `pgx/v5/stdlib`)
  so later milestones can share one result grid.
- **go-redis and go-sql-driver loggers are silenced.** Both print connection
  errors to stderr by default, which corrupts the TUI; the errors reach the
  caller anyway.
- Redis checks use `MaxRetries: 1` and `DialerRetries: 1` so an unreachable
  host fails fast instead of retrying five times.
- **Kafka TLS** uses the system roots, TLS 1.2+ and the broker host as server
  name. There are no CA-file / skip-verify options yet; add them when needed.
- **MSK IAM credentials come from the AWS CLI**
  (`aws configure export-credentials --format process [--profile …]`)
  instead of the AWS SDK. This supports every credential source the CLI does
  (SSO, assume-role, `credential_process`, env, instance roles) without adding
  the AWS SDK's dependency tree. Credentials travel over the child's stdout
  and are cached until two minutes before they expire. Requires AWS CLI v2; a
  missing CLI is reported with the `brew install awscli` hint. franz-go derives
  the signing region from the MSK broker host name (falling back to
  `AWS_REGION`); `sasl.region` is passed to the CLI as `AWS_REGION`. Brokers
  behind custom DNS names need `AWS_REGION` set in the environment.

### CLI

- Flags may appear anywhere (`lode orders-prod --tab groups`). Subcommand
  names win over connection names, so a connection called `ls` can only be
  opened from the picker.
- Exit codes: `0` ok, `1` failure, `2` usage error (unknown flag, unknown
  `--tab`).
- `lode ls` prints NAME, TYPE (`redis (cluster)` for cluster mode), ENV,
  READONLY. Config problems go to stderr; it exits 1 only when the file itself
  is unusable (missing, unreadable, not YAML).
- `lode check` runs all checks in parallel, prints rows in config order with
  errors collapsed to one line, prints warnings for the checked connections to
  stderr and exits 1 on any failure, unknown name or invalid connection. An
  unknown name aborts before anything is checked.
- `lode config edit` creates the file from a commented template (directory
  0700, file 0600) when it does not exist, opens `$VISUAL`, then `$EDITOR`,
  then `vi` (the editor string may contain arguments, e.g. `code -w`), and
  validates the result.
- `lode version` prints `lode <version> (<commit>, <date>) <go> <os>/<arch>`;
  without release ldflags it falls back to the Go build's VCS information.
- `--debug` writes an `slog` text log to `~/.local/state/lode/debug.log`
  (mode 0600): start, config problems, check results. Only password sources
  are ever logged.

### TUI

- `c` re-checks the **highlighted** connection; `r` (the global "refresh
  now") reloads the config file and re-checks everything; `e` edits the
  config (creating it if needed) and reloads after the editor exits.
- `ctrl+c` quits on every screen in M1: background checks are not a
  user-started operation, so there is nothing to cancel first.
- The filter matches name, type and env (case-insensitive substring). While it
  has focus, `↑` / `↓` still move the selection, `enter` keeps the filter and
  leaves the input, `esc` clears it. The filter survives opening a workspace
  and coming back.
- The home list is grouped (SQL, REDIS, KAFKA) in config order within each
  group; column sorting (`<` `>` `S`) starts with the tabular lists in M2.
  Entries with an unknown type are listed under SQL.
- While a check runs, the status dot is replaced by a spinner frame.
- The side panel takes 40 % of the width (`v` toggles it, it auto-hides
  below 100 columns). It shows connection details, the check result (errors
  wrapped in full), the password source, per-connection problems and, when
  present, problems of the config file itself.
- Header colours: prod red, stage amber (black text), dev blue, local and no
  env neutral. `READ-ONLY` is a reversed badge. The home header is always
  neutral.
- `y` copies with OSC 52 (written to stderr when it is a terminal, since
  Bubble Tea owns stdout) **and** `pbcopy` on macOS, because Terminal.app
  does not support OSC 52.
- **The terminal background is queried before Bubble Tea starts.** lipgloss
  asks the terminal (OSC 11) on first use; doing it inside the program races
  Bubble Tea for stdin and can swallow key presses.
- Below 60×10 the app shows a "terminal too small" message instead of a
  broken layout (the spec targets ≥ 80×24).
- Opened workspaces stay in memory and keep their tab; after a config reload
  a workspace whose connection was removed, became invalid or changed type is
  closed.

### Tests and tooling

- Golden files (`internal/tui/testdata/*.golden`) are rendered with the ASCII
  colour profile, a forced dark background and ANSI stripped, so they are
  readable in review. A separate test renders every screen with true colour at
  80×24, 99×30, 120×30 and 200×50 and asserts every line is exactly the
  terminal width.
- `teatest` and `kfake` have no tagged releases; they are pinned to
  pseudo-versions.
- Direct dependencies beyond SPEC §3, all already in the Charm dependency
  tree: `charmbracelet/x/ansi` (ANSI-aware truncate / cut for the frame and
  overlay), `charmbracelet/x/term` (terminal check for OSC 52),
  `charmbracelet/x/exp/golden` (golden files, part of teatest) and
  `muesli/termenv` (tests only, to pin the colour profile).
- `testdata/docker-compose.yml` publishes services on offset host ports
  (15432, 13306, 13307, 16379, 16380, 17000–17002, 19092) to avoid clashing
  with services already running locally. The throwaway container password is
  `LODE_TEST_PASSWORD` (default `lode-test`). The Redis cluster runs three
  masters in one container announcing `127.0.0.1` so cluster redirects work
  from the host. Kafka listens on 19092 inside and outside the container so
  the advertised address works in both places.
- Kafka's heap is capped at 512 MiB in compose (the image defaults to 1 GiB)
  so the whole stack fits a 2 GiB Colima VM. The Makefile uses the
  `docker compose` plugin when present and falls back to the standalone
  `docker-compose` binary.
- `make seed` (SPEC §9) is not part of M1; it arrives with the milestones
  that need sample data (M2 SQL, M4 Kafka, M6 Redis).
- SQL integration tests also verify that `env: prod` connections cannot write
  (server-side read-only), since M1 already applies the session settings.

## Process and CI (between M1 and M2)

- **CI is GitHub Actions** (`.github/workflows/ci.yml`) and every job calls a
  Makefile target, so `make ci` and `make it` reproduce CI locally.
- **`ci-ok` is the single merge gate.** It aggregates the other jobs. The
  repository's plan has no branch protection or native auto-merge, so the
  gate is a rule, not a setting: PRs are merged only when `ci-ok` is green.
- **Integration tests run on every PR** against the full compose stack; it
  fits a standard runner and catches dialect bugs the unit tests cannot.
- **The macOS job runs only on `main` and manual runs**: macOS minutes cost
  ten times Linux minutes on private repositories. Linux CI cross-compiles the
  darwin targets on every PR.
- **The race detector runs in CI** (`make race`, cgo enabled for the tests
  only); the shipped binary stays `CGO_ENABLED=0`.
- **`govulncheck` runs via `go run …@latest`**, so it is a tool, not a module
  dependency, and always uses the current vulnerability database.
- **Milestones merge autonomously** once `ci-ok` is green, by squash
  (`gh pr merge <n> --squash --delete-branch`): the PR title
  `M<n>: <summary>` becomes the one commit on `main`; the branch's
  individual commits stay visible in the PR.

## M2 — SQL Tables tab, Data view and record view

### Backend (`internal/backend/sqldb`)

- **Interface shape.** M2's methods form `sqldb.Browser`; `sqldb.SQL` is
  `Browser` + `Close`. M3 (`Query`) and M7 (`Info`, `Activity`, `Cancel`)
  add further interfaces embedded in `SQL`, so nothing M2 defines changes.
  The UI depends only on `sqldb.SQL`; UI tests use `sqldbtest.Fake`.
  `DDL` returns a struct (`SQL`, `Reconstructed`) instead of the sketch's
  string so the view can label it.
- **Result values** are normalised once in the backend, shared with M3:
  `nil`, `int64`, `uint64`, `float64`, `bool`, `string`, `time.Time`, or
  `[]byte` for binary column types only (bytea, BLOB, BINARY, VARBINARY,
  BIT, GEOMETRY); text the drivers hand over as bytes (MySQL strings, Postgres
  json/jsonb/xml) becomes `string`. MySQL keeps `parseTime` off, so DATETIME
  values are the server's own text.
- **No identifier ever reaches SQL text unquoted.** Catalog queries take
  names as parameters (Postgres resolves relations with
  `to_regclass(format('%I.%I', $1, $2))`); `SELECT * FROM …` and
  `SHOW CREATE TABLE` quote with `"…"` / `` `…` `` and double embedded quote
  characters. The MySQL `IN (…)` list for `*` is built from placeholders only.
- **Namespaces.** Postgres lists schemas the user has `USAGE` on;
  temporary schemas (`pg_temp_N`, `pg_toast_temp_N`) are never listed.
  System namespaces: `pg_catalog`, `information_schema`, `pg_toast`; MySQL /
  MariaDB `information_schema`, `mysql`, `performance_schema`, `sys`.
- **`*` always means every non-system namespace**, as the spec says, even
  when `a` shows system namespaces; those are reached by cycling `s`.
- **Default namespace:** `public` (Postgres) or the URL's database (MySQL /
  MariaDB); `*` when that does not exist or the URL names no database. `s`
  cycles the namespaces in name order, then `*`.
- **Kinds:** table, partitioned, view, matview, foreign (Postgres), sequence
  (MariaDB). Partitions are listed like tables.
- **Row estimates** are `pg_class.reltuples` and
  `information_schema.TABLES.TABLE_ROWS`, shown as `–` when unknown (views,
  partitioned parents, never analysed tables; Postgres 13 reports those
  with 0 rows and 0 pages, shown as `–` too — see M3). MySQL 8 caches
  `TABLE_ROWS` (`information_schema_stats_expiry`),
  so it can lag until `ANALYZE TABLE`.
- **Sizes:** `pg_total_relation_size` (tables, matviews; data + indexes +
  TOAST) and `DATA_LENGTH + INDEX_LENGTH`, shown with 1024-based units like
  `pg_size_pretty`.
- **Key roles** (`PK`, `uq`, `fk`, `ix`) are derived from the indexes and the
  outgoing foreign keys, the same way for every engine. Foreign keys out and
  in come from one query; constraints cloned onto partitions are skipped.
- **Defaults look the same on both MySQL flavours:** MySQL literals are
  quoted, expression defaults (`DEFAULT_GENERATED`) are not; MariaDB already
  quotes literals and its `NULL` (meaning "no default") is dropped.
- **Postgres DDL is reconstructed** from the catalog: columns (identity,
  generated and default expressions, NOT NULL), table constraints from
  `pg_get_constraintdef`, the indexes that do not back a constraint from
  `pg_get_indexdef`, `PARTITION BY`, `SERVER … OPTIONS (…)` for foreign
  tables, and `pg_get_viewdef` for (materialised) views. Primary keys with
  `INCLUDE` columns page by their key columns only. It starts with a comment
  saying so and the title says
  "(reconstructed)". Not included: comments, grants, owners, triggers,
  sequence ownership — use `pg_dump` for those. (`PARTITION OF` with bounds,
  `INHERITS`, `UNLOGGED` and `COLLATE` were added in M3.)
- **Paging.** With a primary key (composite too) pages are keyset-ordered by
  it: Postgres compares row values `(a, b) > ($1, $2)`, which it turns into an
  index range scan; MySQL / MariaDB get the expanded
  `(a > ?) OR (a = ? AND b > ?)`, which their range optimiser handles better.
  The key is looked up on the first page and carried in the cursor. Each
  page reads `size + 1` rows to know whether a next page exists. `N` re-reads
  the remembered start of the previous page rather than running a reverse
  query. Tables and views without a primary key page with `LIMIT … OFFSET`
  in the server's natural order (no `ORDER BY`), which the title says; such
  pages can shift under concurrent writes.

### Seed data

- `make seed` runs `testdata/seed/postgres.sql` and `testdata/seed/mysql.sql`
  (one script for MySQL and MariaDB) with the clients inside the containers;
  the clients read the password from the container's environment, so it is
  never in the host's argv. `make it` depends on it, so CI and a clean stack
  are seeded before the integration tests.
- Scripts are idempotent (they drop and recreate what they own) and
  deterministic (no `random()` / `now()` values), so tests can assert values.
  Rows are generated with `generate_series` / `WITH RECURSIVE`, which work on
  every supported version. Besides the required shapes the seed has a table
  whose identifiers need quoting (`Order Archive` with columns `Order ID` and
  `select`), log messages with newlines, tabs and ANSI escapes, and on
  Postgres a primary key with `INCLUDE` columns, a materialised view and a
  `postgres_fdw` foreign table.

### TUI

- **Workspace shell.** Tabs implement `workspace.Tab`; the shell wraps every
  tab command so its messages come back to the same workspace and tab, and
  the app drops results of workspaces closed meanwhile. Tabs therefore must
  not use `tea.Sequence`. Unbuilt tabs are placeholders naming their
  milestone ("coming in M3" / "M4" / "M6" / "M7").
- **Lazy backend.** A SQL workspace's `Session` opens the backend on the
  first request (the Tables tab loads as soon as the workspace opens),
  resolving the password through the same caching resolver as the home
  checks. Concurrent requests share one open; a failed open is retried by the
  next request. Waiting for the open (which may wait for a keychain prompt)
  is not bounded by `defaults.timeout`; connecting and every query are
  ("timed out after 5s").
- **Cancellation.** Each view (list, side panel, Data view, DDL view) has one
  request slot: a new request cancels the previous one and stale results are
  dropped. Switching tabs or going home cancels in-flight requests and
  showing the view again resumes them; `esc` out of a view cancels its
  request for good. `ctrl+c` cancels the visible view's running loads (the
  list and its side panel, or the Data / DDL view) and quits only when
  nothing is running; a cancelled view says "cancelled — r retries". MySQL's
  driver cancels by closing the connection; the Query tab adds a server-side
  `KILL QUERY` (M3).
- **Closing backends:** on quit (in parallel, waiting at most 2 s), and on a
  config reload: a removed, invalid or re-typed connection closes its
  workspace; any other change (URL, password source, env, read-only, …)
  closes the backend and gives the workspace fresh tabs that reconnect lazily
  (view state is lost). A changed `defaults.timeout` resets open workspaces
  the same way. Results that arrive for replaced tabs are dropped.
- **Side panel** requests are debounced (120 ms) while the selection moves
  and cached per table until `r`; errors show in the panel and the status
  bar and are retried when the row is selected again. Layout: a summary
  line, then columns (long Postgres type names abbreviated as psql users
  write them: `timestamptz`, `varchar`, …; flags in the order PK, not null,
  roles, extra, default so a narrow panel only cuts the default), indexes,
  foreign keys out and in. The panel does not scroll in M2; overflow ends
  with "… N more lines · d shows the DDL".
- **List:** sorted by name initially; `<` `>` cycle the sort column
  (wrapping), `S` flips the direction, clicking a header sorts by it (again
  reverses); unknown values (`–`) sort last in both directions; names sort
  case-insensitively. The filter matches any column's text. In `*` mode names
  are shown schema-qualified.
- **`y` copies** the qualified name (`public.orders`, unquoted) in the list,
  the value's full text in the Data and record views (binary as `0x…`; NULL
  is refused with a note), and the whole DDL in the DDL view. The
  confirmation summarises long text ("copied 812 characters").
- **Data view:** the grid has a row and a column cursor; `←` `→` move between
  columns (`h` stays "home", SPEC §6.2) and scroll horizontally so the cursor
  column is visible; the column is kept when paging. Columns auto-fit up to
  40 cells; numbers (and their headers) align right. The title shows the row
  range, the `≈` total, the page, the visible columns of wide tables and the
  OFFSET note. Wheel scrolls 3 rows; shift-wheel / horizontal wheel moves
  columns.
- **Record view:** `↑` `↓` select fields, `←` `→` move to the previous / next
  row of the loaded page (the grid follows). JSON is detected by column type
  (json, jsonb) or content (MariaDB's JSON is LONGTEXT) and pretty-printed;
  non-text bytes show as a hex dump; tabs are expanded.
- **Values:** NULL is a dim `NULL`; `timestamptz` shows its offset,
  `timestamp` / `DATETIME` none, `date` only the date, all in the zone the
  driver returns (pgx: the local zone); floats avoid exponents between 1e-4
  and 1e15, and single-precision columns (`real`, `FLOAT`) print at their
  own precision (1.1, not 1.100000023841858).
- **Terminal safety:** every server-provided string (names, values, errors)
  passes through `decode.SingleLine` / `decode.Lines` before rendering:
  control characters become `�`, newlines `↵` in single-line cells, invalid
  UTF-8 `�`. A stored `ESC[2J` cannot clear the screen.
- **Help overlay** shows the keys of the current view (list, Data, record or
  DDL view) plus tabs and general keys, so it fits 80×24.
- `internal/decode` (SPEC §8) is created now for the byte decoding; Kafka and
  Redis will reuse it. The home list keeps its own renderer (its group
  headers do not fit `splitlist`), but its filter moved onto `filterbar`;
  the home goldens are unchanged.
- No new dependencies.

## M3 — SQL Query tab

### M2 follow-ups

- **Keyset paging only for keys that compare like they sort.** MySQL /
  MariaDB compare a DECIMAL key with the string parameter as doubles (lossy
  beyond 15 digits), and sort ENUM / SET by index while comparing them as
  strings, so keyset pages skipped or repeated rows. Keyset paging is now
  used only when every key column is an integer, string, binary or
  temporal type (an allowlist); other keys (DECIMAL, FLOAT, ENUM, SET, BIT,
  JSON, spatial, MariaDB UUID / INET) page with `ORDER BY key LIMIT …
  OFFSET`, stable but slower for deep pages; the title says "OFFSET paging
  in key order". Postgres infers each parameter's type from its key column,
  so it keeps keyset paging for every key. Casting parameters to the
  column's exact type was the alternative; OFFSET is simpler and cannot be
  wrong.
- **`n` / `N` move from the page the user is heading to**, not the one on
  screen: `n` then `N` before the page loads ends where it started (the
  pending load is dropped); `N N` goes back two pages. A second `n` while
  the next page loads waits (its cursor arrives with that page).
- `ctrl+c` on the side panel marks the table whose describe was running.
- **Postgres 13** reports never analysed tables with `reltuples` 0 and
  `relpages` 0; they show as `–`. An analysed empty table looks the same
  there and shows `–` too.
- The `*` namespace reads `all schemas · N tables` / `all databases · …`.
- **Reconstructed Postgres DDL** adds `CREATE UNLOGGED TABLE`, column
  `COLLATE` (when it differs from the type's default), partitions as
  `CREATE TABLE … PARTITION OF parent [(own constraints)] FOR VALUES … |
  DEFAULT` without the inherited columns, and `INHERITS (…)` with only the
  child's local columns and constraints, as pg_dump writes them. Indexes
  that are partitions of a parent's index are left out (the parent's
  `CREATE INDEX` creates them).
- Reloading the config and creating it before `e` edits it run in
  `tea.Cmd`s; `Update` no longer touches the file system.
- Tests use `localhost` only: a closed port (`localhost:1`) for unreachable
  hosts, and a local listener that accepts and never answers where a
  connection has to hang until the timeout.

### Backend (`internal/backend/sqldb`)

- **`Querier`** (`Query(ctx, sql, limit)`) is embedded in `sqldb.SQL` next
  to `Browser`. The result carries the rows (as in M2), whether the limit
  cut them, rows affected for statements without a result set, the Postgres
  command tag (`UPDATE 3`, `CREATE TABLE`) and the statement's run time.
- **One statement per run.** Postgres runs it with pgx's
  `QueryExecModeDescribeExec` (extended protocol, unnamed statement): no
  statement cache fills up with one-off text, and several statements are
  rejected by the server. MySQL / MariaDB keep `multiStatements` off.
  Trailing semicolons are trimmed; a buffer of only comments is "nothing to
  run".
- **Server-side cancel.** Postgres connections use pgx's
  `CancelRequestContextWatcherHandler`: cancelling a context sends a cancel
  request (pgx's default only closes the socket and leaves the statement
  running); the connection is closed if the server has not stopped within
  3 s. This applies to every request, M2's loads included. MySQL's driver
  only closes the connection, so `Query` reads `CONNECTION_ID()` first and
  sends `KILL QUERY <id>` from another pooled connection when its context
  ends early. Integration tests check `pg_stat_activity` / `PROCESSLIST`
  within 2 s of the cancel (without `KILL QUERY` MySQL notices the closed
  connection only after ~5 s).
- **The row limit stops a reading statement**: `Query` reads `limit + 1`
  rows; when there are more it cancels the statement (as above) instead of
  streaming the rest to the client. A statement that may write (`UPDATE …
  RETURNING`, `DELETE … RETURNING`, a data-modifying CTE) is never stopped
  that way — cancelling would roll its change back behind a complete-looking
  result — so its remaining rows are read and dropped.
- **Rows affected:** Postgres from the command tag, which `database/sql`
  hides, captured with a pgx query tracer; MySQL / MariaDB from
  `ROW_COUNT()` on the same connection — changed rows, so an `UPDATE` that
  writes equal values reports 0, as the `mysql` client does.
- **No session state between runs.** Each statement runs on a pooled
  connection (M3 keeps no dedicated session). Statements that change the
  session (`BEGIN`, `START`, `SET`, `RESET`, `USE`, `LOCK`, `XA`,
  `SAVEPOINT`, `LISTEN`, `PREPARE`, `DECLARE`, `DISCARD`, `LOAD`,
  `HANDLER`), and statements that create temporary tables or call
  `pg_advisory_lock` / `pg_try_advisory_lock` (and `_shared`), `GET_LOCK`
  or `set_config`, close their connection afterwards so nothing leaks into
  later requests (a lock is released with it), and the result says so.
  Multi-run transactions and locks are not supported.
- **Read-only is re-applied before every statement** (`SET
  default_transaction_read_only = on`, `SET SESSION transaction_read_only =
  1`, `tx_read_only` on MariaDB) on read-only connections, so an earlier
  `SELECT set_config('default_transaction_read_only', 'off', false)` or
  `SET SESSION …` cannot open the door to writes. Integration tests try
  both and a `CREATE TABLE` afterwards.
- **No request timeout for the Query tab's statements**; `defaults.timeout`
  bounds connecting only. Long queries are the point of the tab; `ctrl+c`
  stops them.
- **Closing cancels.** Closing a workspace (quit, config reload) cancels
  every running request of its session; `DB.Close` waits up to 2 s for
  cancelled statements to finish their cancellation (`KILL QUERY` needs the
  pool) before closing the pool.
- **Statement classification** (`MayWrite`, for SPEC §7.2) looks at bare
  words only: comments, string literals, quoted identifiers and dollar
  quotes are skipped; MySQL's `/*! … */` and MariaDB's `/*M! … */` bodies
  count as code, and on MySQL / MariaDB `--` starts a comment only when
  white space follows (`1--1` is arithmetic). Reads: `SELECT`, `WITH`,
  `VALUES`, `TABLE`, `EXPLAIN`, `DESCRIBE` / `DESC` (EXPLAIN synonyms on
  MySQL) without data-modifying words (`INSERT`, `UPDATE`, `DELETE`,
  `MERGE`, `INTO`, `TRUNCATE`, DDL, `GRANT`, `COPY`, `CALL`, `LOCK`), and
  `SHOW` / `HELP`.
  `SELECT … FOR UPDATE`, `SELECT … INTO` and `EXPLAIN ANALYZE DELETE …`
  count as writes; everything else (`SET`, `BEGIN`, `VACUUM`, …) too.
  Functions with side effects called from a `SELECT` are not detected — the
  spec asks about non-`SELECT` statements, and the read-only session is the
  real protection.

### Query tab

- **Layout:** one frame, the editor on top (a third of the height, 3–10
  lines), the result below, titled `result · 4 rows · 38 ms`,
  `result · first 1000 rows · …` when capped, `result · 3 rows affected ·
  …`, `· error`, `· cancelled`, `· running…`. Postgres shows the command tag
  for statements without rows.
- **Focus:** entering the tab focuses the editor; every plain key is text
  there (`q`, `?`, `h`, digits, `tab` inserts two spaces); `esc` moves to
  the result, `i` back; `ctrl+r` runs from both; `ctrl+p` / `ctrl+n` from
  the result jump into the editor. `esc` in the result goes home, like the
  Tables list. The status bar hides the `? help` hint while a text input
  has focus (workspace-wide).
- **A running statement survives leaving the tab** (switching tabs, going
  home): re-running it on return, as M2's views resume loads, could repeat
  a write. `ctrl+c` in the tab cancels it; a second `ctrl+c` quits.
- **Prod confirmation (§7.2)** is a yes / no dialog in the error colour with
  the statement's first lines. Only `y` confirms — `enter` and other keys do
  nothing — `n` / `esc` / `ctrl+c` cancel. Read-only prod connections run
  without asking; a refused write (SQLSTATE 25006) says "refused: the
  connection is read-only" in the status bar and explains it in the result.
- **History:** `~/.local/state/lode/history/<conn>.sql` (the state
  directory is an app option, so tests use a temporary one); each entry
  starts with a `-- lode:entry` line so multi-line statements survive (a
  statement containing that exact line would split). The newest 500 are
  kept; a statement is added when it starts running (after confirmation),
  repeats of the newest entry are skipped. The file is read on the first
  visit of the tab and rewritten through a temporary file + rename (0600,
  directory chmod 0700); saves carry a version so a slow older save cannot
  overwrite a newer one. If the file cannot be read, nothing is saved for
  the session (writing would replace it) and the next visit retries.
  Statements containing `password` anywhere (also `MASTER_PASSWORD`,
  `SOURCE_PASSWORD`) or `IDENTIFIED BY|WITH` stay in memory for the session
  but are never written.
- Starting a statement drops the previous result, so `y`, `enter` and
  `e` / `E` never act on old rows while it runs or after it is cancelled.
- **Export:** `e` CSV, `E` JSON lines (after v0.3.0 one dialog with a
  format choice, see the end of this file), through a path prompt (the `confirm`
  component's input kind) defaulting to
  `~/Downloads/<conn>-<YYYYMMDD-HHMMSS>.csv|.jsonl`; `~` is expanded,
  missing directories are created (0700), files are created 0600 and
  **never overwritten** (an existing file is an error). The exported rows
  are the ones shown, so at most `query_row_limit`; the prompt says when
  the result was capped. CSV: RFC 4180 quoting, `\n` line ends, NULL is an
  empty field and an empty string is `""`; values as `y` copies them
  (binary as `0x…`, times with their offset). JSON lines: columns in result
  order, repeated names get `_2`, `_3`; NULL is `null`; numbers and
  booleans are JSON numbers and booleans, NUMERIC / DECIMAL text is written
  as a JSON number unchanged; json / jsonb values are embedded; NaN / Inf
  become strings.
- **`confirm` component** (`internal/tui/components/confirm`): yes / no,
  typed-name (M5's offset reset, M7's terminate) and input kinds, drawn
  over the view; it takes every key while open.
- The record view is shared with the Data view (`result · row 2 of 120 ·
  email`).
- A changed `query_row_limit` resets open workspaces on config reload, like
  a changed `defaults.timeout`.
- No new dependencies (`bubbles/textarea` is part of bubbles).

## M4 — Kafka Topics, Messages and produce

### Help overlay (M2 carry-over)

- **The help box fits the terminal.** When one column is taller than the
  screen, sections are laid out side by side (2–3 columns, the lowest split
  that fits the width; sections are never split); when even that does not
  fit, the box scrolls with `↑↓` / `jk`, `pgup` / `pgdn`, `g` / `G` and its
  footer says `↑↓ scroll (1–18 of 25)`. `?` reopens it at the top. The tab
  list in the help is one line (`1–4  Tables · Query · Activity · Info`).
  `TestViewFitsTerminal` asserts that the whole box (both corners and the
  footer) is visible on every help screen at every size.
- **A status message wins over trailing hints**: when both do not fit, the
  status bar drops hints from the end (they are all in the help) instead
  of cutting the message.

### Backend (`internal/backend/kafka`)

- **Interface shape.** M4's methods form `kafka.Browser` (`Topics`,
  `TopicDetail`, `Resolve`, `Consume`, `Produce`); `kafka.Kafka` is
  `Browser` + `Close`. M5 (`Groups`, `GroupDetail`, `PlanReset`,
  `ApplyReset`) and M7 (`Cluster`) add interfaces embedded in `Kafka`. The
  UI depends only on `kafka.Kafka`; UI tests use `kafkatest.Fake`.
  `Resolve` is added to the SPEC sketch so the UI can resume a stopped read
  at exact offsets (below).
- **No consumer group, no commits.** Every `Consume` call builds its own
  franz-go client with `kgo.ConsumePartitions` (direct assignment) and no
  group ID, so nothing is ever committed; the shared client never consumes.
  kfake and integration tests assert that the cluster's group list is
  unchanged after browsing.
- **Start positions are resolved to exact offsets first** (ListOffsets:
  log start, high watermark, and by timestamp), clamped to each partition's
  `[low, high]`, then consumed with `At(offset)`. `newest − N` is per
  partition; an exact `offset` needs one partition; a `timestamp` past the
  last record lands on the end. An offset deleted by retention meanwhile
  restarts at the log start.
- **Timestamps** accept relative times (`-15m`, `-2h`, `-1d12h`, `-90s`;
  the minus is optional, days are 24 h), local times (`2026-11-30 18:24`,
  `…:51`, `2026-11-30`), RFC 3339 with a zone, and Unix seconds (10
  digits) or milliseconds (13 digits). Relative times are resolved once,
  when the position is chosen.
- **Follow off is a bounded read** up to the high watermarks of when it
  started (`ConsumeSpec.Follow` false without `Until`). A partition whose
  last offsets are transaction markers never delivers its last offset, so
  a bounded read also ends after 2 s without records — counted from its
  first record; before that it waits at least 10 s (3 × `defaults.timeout`
  when longer), since each read dials, authenticates and loads metadata on
  a new client.
- `Consume` returns a record channel (buffer 512) and an error channel;
  both close when the context ends, the bounded read is done or an error
  occurs (fetch errors stop the read and are reported). A kfake test checks
  that cancelled consumers leave no goroutines behind.
- **Topics:** metadata, start / end offsets and configs are requested in
  parallel; offsets or configs that cannot be read (ACLs, a broker down)
  show as `–` instead of failing the list. **Internal topics** are those
  the broker flags plus every name starting with `_` (`__consumer_offsets`,
  `_schemas`, `_confluent-*`, `__amazon_msk_canary`). The replication
  factor is that of the first partition. Retention column: `7d`, `36h`,
  `∞` (`-1`), `compact`, or `7d+compact` for `compact,delete`.
- **Topic detail:** partitions with leader, replicas, ISR, offline
  replicas, low / high; under-replicated = fewer ISR than replicas. Configs
  shown are the non-default ones (any source but `DEFAULT_CONFIG`), with
  their source (`topic`, `broker`, `cluster`, `static`); sensitive values
  are never shown.
- **Produce** checks the topic and an explicit partition against metadata
  first (producing to a missing topic could auto-create it), then waits for
  the acknowledgement (franz-go defaults: all in-sync replicas,
  idempotent). Without a partition the Java client's default applies
  (murmur2 of the key, sticky for keyless records) via a partitioner that
  honours an explicit partition carried in the record's context. **The
  backend refuses to produce on read-only connections** too, not only the
  UI. An empty value is sent as an empty value, never as a tombstone;
  producing tombstones is out of scope.
- `github.com/twmb/franz-go/pkg/kmsg` moved from indirect to direct (config
  source constants); it is part of franz-go. No new dependencies.

### Kafka workspace (`internal/tui/kafkaws`)

- **Shared pieces.** The lazily opened backend and the per-view request
  slots moved from `sqlws` to `internal/tui/session` (generic over the
  backend), the export file handling (0600, never overwrite, `~`) to
  `internal/export`; `internal/decode` gained `Detect` / `Preview` /
  `Pretty` / `Copyable` for raw values, for Redis (M6) too.
- **Topics tab:** `splitlist` with name / parts / RF / messages≈ /
  retention, sorted by name; the side panel loads (debounced, cached until
  `r`) partitions and configs, under-replicated or leaderless partitions in
  the error colour with `!`. `enter` opens the topic in the Messages tab
  (a `workspace.SwitchTabMsg`), `p` the produce form, `y` copies the name.
- **Messages tab, reading:** opening a topic starts at `newest`,
  following, all partitions. Leaving the tab (or the workspace) stops the
  consumer; showing it again resumes at the next offsets per partition, so
  nothing produced meanwhile is skipped and no consumer runs in the
  background. A different topic starts over. `ctrl+c` stops reading (a
  second one quits); `r` restarts from the start position, dropping the
  buffer. `f` off stops a live tail (or a start still in flight) and keeps
  the buffer; `f` on restarts whatever runs as a tail from the next
  offsets. `ctrl+c` turns follow off, so one `f` resumes. A new start
  position or partition filter drops the buffer and resolves again.
- **Batches:** a command waits for the first record, then collects what
  arrives within 100 ms (at most 1,000 records) and hands that over as one
  message; the next read is issued only after the UI took the batch. A
  busy topic therefore costs about ten UI updates per second, and the
  consumer is back-pressured by its channel instead of flooding the
  program. Each message's list row (previews, widths) is built once when
  it arrives, and a batch refreshes the list at most every 3 × the cost of
  the previous refresh (a deferred refresh follows on a tick): about
  0.7 ms per refresh at 5,000 messages, 11 ms at 100,000.
- **Buffer:** a ring of `defaults.kafka_buffer` messages (default 5,000,
  at most 100,000; a changed value resets open workspaces on reload).
  Dropping the oldest shows `buffer full: dropped the oldest N messages
  (kafka_buffer 5,000)` in the status bar. The list is sorted by time,
  newest first (`<` `>` `S` sort as everywhere); while the selection is on
  the first row it stays there as messages arrive (tail), otherwise it
  stays on its message.
- **Pause** (`space`) freezes the list and side panel; messages keep
  arriving into the buffer (`paused ‖ +37` in the title).
- **Filter** (`/`): a case-insensitive substring of the key or the value
  (raw bytes, so binary values match their ASCII parts), or with `re:` a
  Go regular expression (case-sensitive; `(?i)` for insensitive). New
  messages are matched once as they arrive; editing the filter re-matches
  the buffer. An invalid regex keeps the previous filter and says why.
  `splitlist` gained an external-filter mode for this, a `Flex` column
  (the value column shrinks instead of the first), cached column widths
  and trusted cells (`Cell.Width` set: already safe, no per-cell work).
- **Decoding:** list previews are one line (JSON compacted, text with `↵`,
  binary as `0x…` of the first 24 bytes, `null` dimmed); the side panel
  shows time (local, milliseconds), key, headers and the value pretty
  (JSON indented, text lines, `hexdump -C` for binary) with its kind and
  size, cut with `… N more lines · enter shows all`. `enter` opens the
  whole message scrollable; `y` copies the value (binary as `0x…` hex; a
  null value is refused with a note).
- **Start-position picker** (`o`, a `form`): kind (`←→`), value (N,
  offset or time, disabled for newest / oldest) and partition (`all` or a
  number); `enter` starts. `P` changes only the partition filter.
- **Export** (`e`): the filtered buffer, oldest first, as JSON lines
  through M3's path prompt (default
  `~/Downloads/<conn>-<topic>-<YYYYMMDD-HHMMSS>.jsonl`): `topic`,
  `partition`, `offset`, `timestamp` (RFC 3339 UTC with milliseconds),
  `key`, `value`, `headers` (`[{key, value}]`). Keys, values and header
  values are JSON strings when they are valid UTF-8 (JSON values stay text,
  so exact bytes survive), otherwise base64 with `key_encoding` /
  `value_encoding: "base64"` (header keys too, with `key_encoding`); null
  stays null.
- **Produce form** (`p` on Topics and Messages; `components/form`, reusable
  for M5's wizard): key (empty = no key), value and headers (multi-line,
  `key=value` per line, the value after the first `=`), partition (empty =
  default partitioner). `tab` / `shift+tab` move, `enter` is a line break in
  the text areas and moves on in single-line fields, `ctrl+s` sends. The
  form stays open after sending and shows `sent to orders.events p3 @
  4123987`, so several records can be sent; `esc` closes it. On read-only
  connections `p` is missing from hints and help and refused with
  `read-only connection: producing is disabled (set readonly: false to
  allow it)`.
- Groups and Brokers stay placeholders (M5, M7); there is no `k` (kcat,
  M7) hint.

### Seed and tests

- **`tools/kafkaseed`** (a Go program, run by `make seed` on the host, so it
  works wherever Go and the compose Kafka run, CI included) creates
  `lode.orders` (6 partitions, 600 JSON messages with keys and headers),
  `lode.logs` (3 partitions, text, some multi-line, some without keys),
  `lode.binary` (binary keys and values), `lode.users.cdc` (compacted,
  repeated keys, tombstones), `lode.paging` (6,000 messages, more than the
  default buffer) and the consumer group `lode-seed-lagging` with offsets
  half-way through `lode.orders` and no members (state Empty, for M5).
  Message times span the two hours before the first seeding. It is
  idempotent: topics are created when missing and filled only while empty;
  the group's offsets are committed again with the same values.
- Integration tests create their own uniquely named topic (deleted
  afterwards) for exact offsets and relative timestamps, and read the
  seeded topics through `example.config.yaml`.
- Message times render in the local zone; the TUI tests pin `time.Local`
  to UTC for the goldens.

## M5 — Kafka Groups tab and offset reset

### M4 follow-ups

- **Topics list after a produce:** a send from the Topics tab reloads the
  list at once (`messages≈`, then the topic's side panel); a send from the
  Messages tab marks the list stale and it reloads when Topics is shown
  again.
- **Bounded reads end exactly.** Consumers keep control records
  (`kgo.KeepControlRecords`, never passed on), so transaction markers
  advance a partition to its end offset like any record and a read with
  follow off ends as soon as every partition reached the end captured at
  its start. The 2 s idle heuristic is gone; only a safety net remains: a
  read that receives nothing for max(10 s, 3 × `defaults.timeout`) ends
  (an end that can no longer be reached, such as a log truncated below
  it).

### Backend (`internal/backend/kafka`)

- **Interface.** `kafka.GroupAdmin` (`Groups`, `GroupDetail`,
  `PlanReset`, `ApplyReset`) is embedded in `kafka.Kafka`; `kafkatest.Fake`
  implements it with four sample groups and synthetic offsets.
- **Group kinds.** `ListGroups` gives each group's type: classic groups
  are described with DescribeGroups, KIP-848 consumer-protocol groups
  with ConsumerGroupDescribe (DescribeGroups reports them as missing).
  Share and streams groups are not listed. Brokers older than 3.8 report
  no type: classic.
- **Lag is computed by lode**, not with `kadm.Lag`, which counts a
  partition without a commit from the log start. The partitions of a
  group are every partition of each topic it committed to, is assigned or
  subscribes to; per partition lag = end − committed, at least 0; without
  a commit it is unknown (`–`) and left out of the total. A group whose
  lag is unknown everywhere has an unknown total (`–`, sorted last).
- **Partial failures:** brokers that fail ListGroups / ListOffsets leave
  their groups or partitions out (or marked with an error) instead of
  failing the list; a group that cannot be described or whose offsets
  cannot be fetched carries the error (the row's state says `error`).
- **Reset scope** follows `kafka-consumer-groups`: all topics = the
  partitions the group has committed offsets for; one topic = every
  partition of it, committed or not; one partition needs a topic.
- **Targets:** earliest = log start, latest = high watermark, timestamp =
  ListOffsets by time (after the last record: the end), exact offset,
  shift ±N from the committed offset; every result is clamped to the
  partition's `[low, high]` at planning time. A shift skips partitions
  without a commit (listed as skipped in the dry run, never committed);
  a plan with nothing but skips is an error. A partition in scope whose
  commit or offsets cannot be read makes the plan fail (`cannot read
  lode.orders p3: …`) instead of being left out.
- **Refusals.** `PlanReset` and `ApplyReset` refuse a group that is not
  Empty with a `*NotEmptyError` (`errors.Is(err, ErrGroupNotEmpty)`),
  explaining that Kafka resets only Empty groups; a group that does not
  exist (Dead) is refused too, since committing would create it.
  `ApplyReset` describes the group again right before committing — a
  consumer that joined after the dry run makes it refuse — and refuses on
  read-only connections (`ErrReadOnly`). Kafka itself also rejects commits
  from outside a classic group that has members. Commits are simple
  OffsetCommits (no generation, leader epoch −1, no metadata);
  per-partition failures are joined into the error.
- No new dependencies.

### Groups tab (`internal/tui/kafkaws`)

- **List:** group / state / members / topics / lag (exact, with
  separators) and a trend `↑` `↓` `=` against the previous refresh (blank
  on the first one and when unknown), sorted by lag descending.
- **`a` and idle groups.** SPEC §6.6 shows an Empty, lagging group in the
  default list but hints `a show empty/dead`. Reconciled: Dead groups and
  Empty groups without lag ("idle") are hidden until `a`; Empty groups
  with lag stay visible — they are stopped consumers falling behind, and
  the ones an offset reset is for. The title says `2 idle hidden` /
  `idle shown`; shown idle rows are dimmed.
- **Auto-refresh** (`session.Refresh`, reusable for M7's Activity tabs):
  the next `tea.Tick` is scheduled only when a refresh finished, so two
  never run at once (`r` during one is ignored). A refresh slower than the
  interval doubles it, up to 30 s (or the configured interval when
  longer); one no slower than `defaults.refresh` returns to it. Backing
  off shows `every 6s (slow)` in the title and a one-time note. The time
  measured is the whole refresh (the list and the shown group's detail).
  A hidden tab gets no ticks; showing it refreshes at once. `ctrl+c`
  cancels the first load and detail loads, not a background refresh (it
  quits instead, and the schedule goes on).
- **Config reloads** reset only the workspaces a changed default affects:
  `defaults.refresh` and `kafka_buffer` the Kafka ones,
  `query_row_limit` the SQL ones, `timeout` all (before, any of them reset
  every open workspace).
- One refresh loads the list and the shown group's detail (side panel or
  details view); details of other groups are dropped and reloaded
  (debounced) when selected. A failed refresh keeps the last list and
  says `refresh failed: …` until one succeeds.
- **Side panel:** `state Stable · 3 members · range`, `lag 367,500 · 1
  topic · 6 partitions`, the per-partition table (committed / end / lag
  in three significant digits — `1.02M`, `60.5K` — and the client when it
  fits; trailing columns are dropped before the topic is cut below 16
  cells), and MEMBERS (client, host, assigned partitions).
- **Details** (`enter`): the partitions with exact committed / end / lag
  and the client, sortable and filterable; the side panel shows the
  partition's member: client id, host, member id and instance id. It loads
  the group itself when the side panel had not (or failed to) and shows a
  failure in place of the table. `o` works there too; `esc` returns.

### Reset wizard

- `o` is refused before step 1 on read-only connections (hidden from
  hints and help, a status-bar note) and for groups that are not Empty
  (by the last refresh: `billing-consumer is Stable with 3 members: Kafka
  resets only Empty groups — stop its consumers first`). The backend
  checks again at the dry run and right before committing.
- **Steps:** 1 scope (`components/form`: the group's topics or `all
  topics`, partition `all` or a number), 2 target (earliest, latest,
  timestamp — M4's time parsing, relative or absolute —, offset, shift
  `+N` / `-N`; `0` is refused), 3 the dry run as a full-screen table
  (topic, partition, current → new, delta, skipped rows, total delta;
  scrolls; `b` returns to the target with the choices kept), 4 typing the
  group name (`components/confirm` Typed, danger colours), then the
  commit and a result screen (`✓ committed 6 offsets`, or the error and
  `nothing was committed` for a refusal). `esc` cancels before the
  commit (in step 4 it returns to the dry run).
- The typed confirmation is required on every connection, not only
  `env: prod`: SPEC §7.2 names offset resets among the actions that need
  the target's name typed, and a reset is not undoable.
- `ctrl+c` stops a running dry run or commit (the latter says the offsets
  may have been committed). Switching tabs interrupts a dry run (it runs
  again when the tab is shown) but never a commit. The tab refreshes after
  a commit.

### Seed and tests

- `tools/kafkaseed` adds `lode-seed-reset` (Empty; a quarter through
  `lode.orders`, caught up on `lode.logs`). Both seeded groups' offsets
  are computed from the seeded record counts, not the current ends, so
  re-seeding commits the same values and undoes resets tried on them.
- Integration tests reset and refuse on their own uniquely named groups
  (deleted afterwards), never the seeded ones; the non-Empty refusal uses
  a short-lived franz-go group member.
- Goldens set `defaults.refresh` to an hour so no refresh (and no trend
  arrow) can land in them.

## M6 — Redis Keys tab and Console

### Backend (`internal/backend/redis`)

- **Interface.** `redis.Redis` embeds `Browser` (`Scan`, `Meta`, `Value`,
  `SetTTL`, `Delete`, `SelectDB`) and `Console` (`Check`, `Exec`,
  `Flags`, `Commands`, `Subscribe`) plus `IsCluster`, `ReadOnly`, `DB`.
  M7 adds `Info`, `Clients`, `SlowLog`, `Latency`, `KillClient` and big
  keys as a further embedded interface. `Check` and `Commands` are
  additions to the SPEC sketch: `Check` turns a command into a plan (run,
  blocked, read-only refusal, confirm, subscribe, select) so the UI and
  `Exec` share one policy. The UI depends only on the interface; its tests
  run the real backend on miniredis.
- **No `KEYS`, ever.** `Scan` runs one `SCAN … MATCH … COUNT 500` step per
  call; in cluster mode one step on every master in parallel
  (`ForEachMaster`), with a cursor per master address, merged in address
  order. A master that disappears mid-scan is finished; a new one starts at
  0. The UI drops repeated keys (SCAN may return a key twice). Unit tests
  record every command sent (a go-redis hook) and the integration tests
  compare `INFO commandstats` before and after browsing.
- **Meta** pipelines `TYPE`, `PTTL` and `MEMORY USAGE key SAMPLES 0` (key
  position set explicitly so cluster pipelines route it). A failing
  `MEMORY USAGE` (ACL, managed services, miniredis) leaves the size
  unknown (`–`); `TYPE none` / `PTTL -2` mark a key that is gone.
- **Values** read one page at a time: strings with `STRLEN` + `GETRANGE`
  (the first 256 KiB; the view says when it is cut), hashes and sets with
  `HSCAN` / `SSCAN` (steps until 100 items or the end; small listpack
  values come back whole), lists with `LRANGE` windows, sorted sets with
  `ZRANGE … WITHSCORES` windows (in score order, instead of the `ZSCAN`
  cursor the spec names: same cost, ordered pages), streams newest first
  with `XREVRANGE` and an exclusive `(id` bound for the next page (Redis
  6.2+), plus `XINFO GROUPS` on the first page, read raw so a missing lag
  (before Redis 7) shows `–` rather than go-redis's 0,
  RedisJSON documents with `JSON.GET` (type `ReJSON-RL`, shown as `json`).
  Stream entries are read with `Do` so field order survives. Other types
  (time series, vector sets, module types) say "use the Console".
- **`SelectDB`** builds a new client for the database (a pool cannot
  `SELECT` each connection) and swaps it in after a `PING`; a failed switch
  (`DB index is out of range`) keeps the current DB. Cluster mode refuses.
- **Writes on read-only connections are refused by the backend too**:
  `SetTTL`, `Delete` and `Exec` return `ErrReadOnly` (`Exec` re-runs the
  checks), so a UI bug cannot write.
- **Command flags** come from one `COMMAND` (not `COMMAND INFO` per
  command): cached per connection, also the completion list, and it works
  on every server (miniredis answers every `COMMAND` form with the full
  list). Subcommands (Redis 7: `config|set`) are looked up first, so
  `CONFIG GET` and `CONFIG SET` are judged on their own flags. A failed
  read is not cached.
- **Read-only refusal** (SPEC §6.5): flags `write`, `admin` or ACL
  categories `@write`, `@admin`, `@dangerous` (not `may_replicate`, which
  some read commands such as `PFCOUNT` carry on some versions);
  `EVAL`, `EVALSHA`, `FCALL` always (use the `_RO` variants); every
  command of the confirmation list (`SCRIPT FLUSH` carries no write flag);
  unknown commands and commands whose flags cannot be read (an ACL user
  without `COMMAND`) — the README's read-only ACL example includes
  `+@connection` for that. `CLIENT LIST`, `CONFIG GET` and `INFO` are
  `admin` / `dangerous`, so they are refused too; `PUBLISH` and `PFCOUNT`
  are allowed (no write flag).
- **Blocked always**: `MONITOR`, `SHUTDOWN`, `DEBUG`, `KEYS` (pointing to
  the Keys tab), `SYNC`, `PSYNC`. The console runs each command on a
  pooled connection, so commands that change one connection's state are
  refused with that reason: `MULTI` / `EXEC` / `DISCARD` / `WATCH` /
  `UNWATCH`, `AUTH`, `HELLO`, `RESET`, `QUIT`, `READONLY` / `READWRITE`,
  `ASKING`, `UNSUBSCRIBE` (esc leaves a subscription) and
  `CLIENT REPLY | TRACKING | CACHING | NO-EVICT | NO-TOUCH`. `SELECT n`
  switches the workspace's DB (Keys follows); cluster mode refuses it.
- **Replies** keep RESP3 types (go-redis negotiates RESP3): maps, doubles,
  booleans, big numbers, nulls. go-redis decodes sets like arrays and
  status replies like bulk strings, so `SMEMBERS` / `SINTER` / `SUNION` /
  `SDIFF` / `SPOP n` are shown as sets, and `OK` (except from commands
  that return stored values: `GET`, `LPOP`, `SET … GET`, …), `TYPE` and a
  bare `PING` as statuses; go-redis maps have no order, so map keys are
  sorted.
- **Cluster mode:** go-redis sends keyless commands to one random master,
  so commands whose `COMMAND` tips say `request_policy:all_shards` /
  `all_nodes` (Redis 7: `DBSIZE`, `INFO`, `CONFIG SET`, `SCRIPT FLUSH`, …)
  and `FLUSHDB`, `FLUSHALL`, `DBSIZE`, `SCRIPT FLUSH`, `FUNCTION FLUSH`
  (any version) run on every master: integers are summed, all-`OK` is one
  `OK`, the first error wins, anything else is a map of node address to
  reply. The confirmation says it runs on every master. Other keyless
  commands (`RANDOMKEY`, `SCAN`) still answer from one node.
  Blocking commands are limited by `defaults.timeout` (go-redis read
  timeout); a timed-out `BLPOP 0` reports a timeout.
- **`Subscribe`** waits for the server's confirmation (so a refusal is an
  error), then forwards messages from go-redis's channel until the context
  ends, closing the `PubSub` (unsubscribe) and its channel; unit and
  integration tests check that no goroutine is left and that `SUBSCRIBE`,
  `PSUBSCRIBE` and `SSUBSCRIBE` (cluster: routed by slot) deliver.
- `ParseTTL` accepts `90s`, `15m`, `2h`, `1d`, `1d12h` or whole seconds;
  `0` removes the TTL (`PERSIST`); values below a millisecond (PEXPIRE's
  unit) or above 100 years are refused, so nothing rounds to "expire now"
  or overflows.
- No new dependencies.

### Keys tab (`internal/tui/redisws`)

- **Pattern:** `/` edits the `MATCH` glob in the list's filter row
  (`splitlist` external filter + a hint, "match pattern (glob)"); `enter`
  scans with it, `esc` goes back to `*`. The title shows
  `keys · match user:* · 2,140 scanned` (`· more` while the scan is not
  complete, `· limit` at the cap, `· tree`); the status bar repeats the
  pattern and count with `complete` / `m scans more`.
- **Paging:** the list starts in SCAN order (sorting stays available with
  `<` `>` `S`); the next page (≥ 500 keys) is scanned when the selection
  is within two screens of the end. One request runs SCAN steps until it
  has 500 keys, the scan ends or 1 s passed, so a sparse `MATCH` keeps
  the UI responsive and is continued automatically while rows are needed.
  At `defaults.redis_scan_limit` (10,000, configurable up to 1,000,000)
  scanning stops with a note; `m` scans another limit's worth. A batch is
  kept whole even past the limit (its cursor is beyond it). `ctrl+c` stops
  scanning (`m` continues, `r` starts over).
- **Meta for visible rows only** (SPEC §6.5): after a move, the keys on
  screen without type / TTL / size are read in one pipeline (debounced);
  rows scrolled away keep what they had. TTLs show the largest whole unit
  at the time they were read (`45s`, `23m`, `5h`, `3d`); `T` and `r`
  re-read them.
- **Tree** (`t`): keys grouped by `defaults.redis_separator` (`:`; up to
  8 characters), branches first then keys, each sorted by name, with key
  counts per branch (of the loaded keys); `+` / `−` mark closed / open
  branches. `enter` or `→` opens a branch, `←` closes it or the branch
  holding the selection. Switching to the tree opens the branches down to
  the selected key. Sorting is off in the tree (`splitlist.SetSortable`).
  The tree keeps loading pages while its rows near the end, like the list.
- **Side panel** by type: a summary line (`hash · 150 fields · TTL 23m ·
  mem 384 B`), then hash field / value, list index / value, set members,
  zset score / member, stream groups (consumers, pending, lag) then the 50
  newest entries, strings and JSON through `internal/decode` (JSON pretty,
  text, `hexdump -C`). Values are previews on one line; cut panels end with
  `… N more lines · enter shows all`. Loaded debounced, cached per key
  until `r`.
- **Value view** (`enter`): the whole loaded value in a scrollable view
  (long values wrap); the next page loads when the view is within two
  screens of the end, up to 20,000 items (each page re-renders the
  loaded text; the Console reads beyond that). `y` copies a string (binary as
  `0x…`), a JSON document or the loaded items as shown.
- **Terminal safety:** key names, patterns and command words reach the
  screen only through `decode.SingleLine` (titles, rows, notes, refusals);
  `y` copies plain text (styles stripped).
- **`T`** sets a TTL (`components/confirm` input, prefilled with the
  current one; `0` removes it), **`x`** deletes with `UNLINK` after a
  yes / no dialog — typing the key name on `env: prod` connections that
  are not read-only. Both are hidden from hints and help on read-only
  connections and refused with a status-bar note. **`D`** switches the DB
  (0–15) in standalone mode; the header shows `db3` (`cluster` in cluster
  mode, through a new `workspace.Labeled` tab interface) and both tabs
  follow. `y` copies the key (or a branch's prefix).
- Activity and Info stay placeholders (M7); there is no `u` hint.

### Console

- One-line input (`textinput`) above a scrollback of the last 200
  commands; each reply shows at most 20 lines with
  `… N more lines · esc, then enter shows all`. `esc` leaves the input:
  `↑` `↓` select a reply, `enter` opens it whole, `y` copies it, `i`
  returns; `esc` again goes home. `ctrl+l` clears.
- **Parsing** follows redis-cli's `sdssplitargs`: double quotes with
  `\n \r \t \b \a \\ \" \xHH`, single quotes with `\'`, a closing quote
  must be followed by a space (so `{"a":1}` needs single quotes, as in
  redis-cli).
- **Rendering** follows redis-cli on a terminal: quoted strings, `(integer)`,
  `(double)`, `(nil)`, `(true)`, `(big number)`, `(error)`, numbered
  arrays `1)`, maps `1# "key" => "value"`, sets `1~`, `(empty array)` …;
  printable Unicode is shown as is (redis-cli escapes it byte by byte),
  other control bytes as `\xHH`. Timings are not shown.
- **Confirmations:** yes / no for `FLUSHDB`, `FLUSHALL`, `CONFIG SET`,
  `CLIENT KILL`, `SCRIPT FLUSH`, `FUNCTION FLUSH`; on `env: prod` (only
  reachable with `readonly: false`) the connection name must be typed.
  Refusals show `(refused) …` in the scrollback and the reason in the
  status bar.
- **History:** M3's helper, `<state>/history/<conn>.redis` (0600, newest
  500), walked with `↑` `↓`. `history.Ring.AddEntry` lets the console mark
  entries secret: `AUTH`, `HELLO … AUTH`, `CONFIG SET` of any parameter
  containing `pass` or `auth`, `MIGRATE … AUTH / AUTH2`, `ACL SETUSER` (and
  the generic `password` rule) stay in memory only and are shown redacted
  (`AUTH …(redacted)`) in the scrollback and the confirmation.
- **Debug log:** each console command logs its first word and argument
  count only (`cmd=CONFIG args=3`), never its arguments (not even a
  subcommand, which a typo could turn into a secret).
- **Completion:** `tab` completes the first word from `COMMAND` (read on
  first use): one match completes with a space, several extend to the
  common prefix and list the candidates in the status bar.
- **Subscriptions:** `SUBSCRIBE`, `PSUBSCRIBE`, `SSUBSCRIBE` switch to a
  view of time, channel and a one-line decoded payload (newest at the
  bottom, last 1,000 kept); messages are batched like Kafka's (100 ms, at
  most 500). `esc` or `ctrl+c` unsubscribes, leaving the tab too (nothing
  runs in the background); the scrollback notes `(unsubscribed after N
  messages)`.
- A running command survives leaving the tab (as in M3); `ctrl+c` cancels
  it.

### Seed and tests

- **`tools/redisseed`** (Go, `make seed` runs it three times: Redis,
  Valkey with the password from `LODE_TEST_PASSWORD` via
  `-password-env`, never argv, and the cluster) writes 600 users × session
  hash / cart JSON / feed zset (two thirds of the sessions expire), 300
  orders (some with a 7-day TTL), 200 expiring tokens, `big:hash` and
  `big:zset` (12,000), `big:list` (50,000), `big:set` (5,000), the stream
  `events:orders` (1,000 entries; group `lode-seed-workers` read 100,
  acked 40), an empty stream with a group, a binary string, multi-line
  text, geo and HyperLogLog keys, a key whose name holds an ANSI escape and
  one in Cyrillic with an emoji, and `json:doc` when a JSON module answers
  `JSON.SET` (the compose images have none: skipped with a note). It
  removes every key it owns first, so it is idempotent and undoes changes.
- TUI tests run the real backend on miniredis (a wrapper fills the
  `MEMORY USAGE` miniredis does not answer with `SAMPLES`); paging and the
  cap use a wrapper that pages SCAN (miniredis answers in one step).
  `ScanCursor.Position` / `Advance` exist for such fakes.
- New config defaults: `redis_scan_limit` (10,000) and `redis_separator`
  (`:`); changing either resets open Redis workspaces on reload.

## M7 — Activity, Info and Brokers tabs, switcher, hand-off, read-only end to end

### Carried-over follow-ups

- **Every SQL read cancels on the server.** The Data view's pages and the
  Tables / Describe / DDL loads run on one pinned connection
  (`sqldb/cancel.go`); when their context ends early, MySQL / MariaDB
  throw that connection away and send `KILL QUERY <id>` from another, like
  the Query tab (which now shares the path). Throwing it away first frees
  its pool slot and means no other request can be on that id. Reads cost
  one extra `SELECT CONNECTION_ID()` on MySQL / MariaDB; Postgres already
  sent a cancel request for every request. Only a read that failed because
  its context ended is killed; one that finished keeps its connection even
  if the context ends just after. `Close` waits for these reads too.
- **Partitions keep their own column options.** Reconstructed Postgres DDL
  writes `col WITH OPTIONS DEFAULT … NOT NULL` for a default or NOT NULL
  that differs from the parent's (`DEFAULT NULL` for a dropped one), before
  the partition's constraints, as pg_dump does. Generated columns follow
  their parent.
- **Built-ins with side effects count as writes** for the prod
  confirmation (and are never stopped at the row limit). Postgres:
  `nextval`, `setval`, `set_config`, every `pg_advisory_*` /
  `pg_try_advisory_*`, `pg_cancel_backend`, `pg_terminate_backend`,
  `pg_reload_conf`, `pg_rotate_logfile`, `pg_switch_wal`, restore points,
  promote, WAL replay pause / resume, backup start / stop, replication
  slots and origins, `pg_notify`, `pg_stat_reset*`,
  `pg_stat_statements_reset`, the `lo_*` writers and `lowrite`,
  `pg_file_*` writers, `dblink_exec`, `txid_current`,
  `pg_current_xact_id`. MySQL / MariaDB: `GET_LOCK`, `RELEASE_LOCK`,
  `RELEASE_ALL_LOCKS`, `NEXTVAL`, `SETVAL`, `NEXT VALUE FOR`,
  `LAST_INSERT_ID(expr)` (not without an argument). `SLEEP` / `pg_sleep`
  are not writes. User-defined functions are still not detected; the
  read-only session is the real protection.
- **A produce that finishes on Topics reloads it at once.** Messages tells
  Topics through `workspace.TabMsg`, a generic "hand this message to tab
  N" routed back to that tab.
- **Topic picker** (`t` in Messages): full screen, filterable, with a side
  panel; it uses the Topics tab's list (internal topics only if `a` shows
  them there), otherwise one `Topics` request. `enter` reads from newest,
  following; picking the topic already being read keeps reading it.
- **Groups back-off times the list only** (not the shown group's detail
  or the lazy connect).
- **Groups lag limit: 500 per refresh.** Groups with members, rebalancing
  or of unknown state are described first, then Empty, then Dead, by id
  within each; the rest are listed from ListGroups with their state and
  `–` for members, topics and lag (`NotDescribed`), and the title says
  `lag of 500 of 3,214`. Listed-only Empty groups are **not** idle (their
  lag was never read; they may be stopped consumers far behind), so they
  stay visible with `–`. Their detail still loads in full when selected,
  and `o` on one waits for that detail (its topics) before opening the
  wizard. Rotating windows were
  dropped: rows would show stale lag.
- **KIP-848 path tested with kfake** (a consumer-protocol member via
  `kgo.ServerSideBalancer` next to a classic group).
- **Value view appends pages.** The first page fixes the column widths;
  later pages append and wrap only their own lines (`textview.Append`), so
  a page costs O(page) (about 220 µs with 100,000 items loaded). The cap
  of M6 (20,000 items) is now a memory bound: 200,000 items or 32 MiB of
  item data, whichever comes first (`· limit` and a note; the Console
  reads the rest). A wider zset score on a later page is shown whole, out
  of alignment.
- **Console mouse wheel:** 3 lines per step while typing (`· N lines
  below`; a new command returns to the end); by reply when one is
  selected; in a subscription, back through the kept messages, and new
  messages don't move a view that is scrolled back.

### Shared

- **`defaults.refresh` resets every open workspace** on reload (each kind
  has an auto-refreshing tab now); `sqlws`, `redisws` and `kafkaws` get
  the interval and the debug logger from the app.
- **Auto-refresh tabs share M5's rules** (`session.Refresh`): the next
  tick only after a refresh finished, back-off with `every 6s (slow)` and
  a one-time note, no ticks while hidden, a refresh as soon as the tab is
  shown, a failed refresh keeps the rows and says `refresh failed: …`;
  only the list call is timed. New: **a failed first load does not
  auto-refresh** (`could not load … — r retries`), so a failing password
  source is not prompted every 3 s.
- **Info pages do not auto-refresh** (SQL and Redis): they load when shown
  and on `r`; the size queries scan catalogs and INFO is cheap to ask for.
- `splitlist.Column.Shrink`: marked columns give up width (widest first,
  never below their title) once the flex column is at its minimum, so a
  number column is never cut at 120 columns with the side panel open.

### SQL Activity and Info (`sqldb.Admin`)

- **`sqldb.Admin`** (`Activity`, `Cancel`, `Info`) is embedded in
  `sqldb.SQL`; the SQL is in `postgres_admin.go` / `mysql_admin.go`.
- **Own session excluded** with `pid <> pg_backend_pid()` /
  `ID <> CONNECTION_ID()`. lode's other pooled connections are listed like
  any session; they are idle, so hidden by default.
- **Idle** is Postgres state `idle`, or MySQL / MariaDB `Sleep` *without
  an open InnoDB transaction*: a sleeping connection inside a transaction
  stays visible as `Sleep · in transaction`, like Postgres' `idle in
  transaction`, because it may hold locks. **Background processes** are
  treated like idle sessions (hidden until `a`, dimmed, state = backend
  type): Postgres backend types other than `client backend`; MySQL /
  MariaDB `Daemon`, `system user`, `Binlog Dump*`.
- **Every session is fetched**, idle ones included, so `a` is instant and
  the title can say `· 3 idle hidden` / `· idle shown`.
- **Durations come from the server's clock**: Postgres
  `clock_timestamp() − query_start` while active, otherwise
  `− state_change`; MySQL `TIME` (seconds), MariaDB `TIME_MS`. MySQL /
  MariaDB transaction starts come from `information_schema.INNODB_TRX`
  (needs `PROCESS`; unknown without it). The wait event exists on
  Postgres only.
- **Cancel / terminate:** `pg_cancel_backend($1)` /
  `pg_terminate_backend($1)` with the pid as an int4 parameter (false →
  "session N not found (it may have ended) or not permitted"); MySQL /
  MariaDB `KILL QUERY n` / `KILL CONNECTION n` with the id parsed as
  digits-only first (1094 → "session N not found"). **The backend refuses
  both on read-only connections** (`sqldb.ErrReadOnly`) before contacting
  the server: neither Postgres' read-only session nor MySQL's
  `transaction_read_only` would stop them.
- **`x` / `X` always ask first:** a yes / no dialog with id, user, db,
  client, the query's first lines and what will happen (terminate in the
  danger style); on `env: prod` with `readonly: false` the session id must
  be typed. On read-only connections both keys are missing from hints and
  help and refused with a status note. The outcome goes to the status bar
  and the tab refreshes. Switching tabs does not interrupt a request
  already sent.
- **List:** pid / id, user, db, client (host; the panel adds the port),
  state (abbreviated: `idle in tx`), duration (`3.2s`, `4m12s`, `2h05m`,
  `3d4h`, sorted by value, descending by default), query (one line, the
  flex column). Side panel: state, wait event, duration, transaction start
  and age, application, client, database, connection age, then the whole
  query. `y` copies the query.
- **Info** has five sections, each with its own error (`Info` fails only
  when all do): version; uptime and role (Postgres `pg_is_in_recovery()`
  and the `pg_stat_replication` count; MySQL `read_only` /
  `super_read_only`; MariaDB `read_only` and `Slaves_connected` — replica
  status needs privileges, so it is skipped); connections (current / max
  with a usage bar, warning from 75 %, error from 90 %); the 10 largest
  databases (Postgres `pg_database_size` for databases the user may
  `CONNECT` to, without templates; MySQL / MariaDB
  `SUM(DATA_LENGTH+INDEX_LENGTH)` without the system schemas, marked ≈);
  settings (Postgres as `SHOW` prints them, MySQL / MariaDB `@@global`
  values made readable: `128MB`, `10s`). The page scrolls.
- Debug log: `sql session action` (conn, action, id) and failures; load
  and refresh failures once per failing streak. Query text is never
  logged.

### Redis Activity and Info (`redis.Admin`)

- **`redis.Admin`** (`Nodes`, `Clients`, `SlowLog`, `Latency`,
  `KillClient`, `Info`, `BigKeys`) is embedded in `redis.Redis`. **These
  are lode's own read paths and work on read-only connections**, although
  M6's read-only console refuses the same commands (`CLIENT LIST`,
  `INFO`, `CONFIG GET` are flagged admin / dangerous): the console guards
  arbitrary user input, these send fixed read commands. Only `KillClient`
  writes; it returns `ErrReadOnly` on read-only connections.
- **Refusals are clear:** NOPERM becomes "the ACL user may not run CLIENT
  LIST" (`ErrNoPerm`), an unknown command "… is not supported by this
  server" (`ErrUnsupported`, a note, not an error). The README's
  read-only ACL user lacks `+@admin` / `+@dangerous`, so it sees these
  messages instead of clients, slowlog and INFO.
- **Nodes** are the cluster client's own node addresses, masters first.
  "All nodes" runs a command on every node in parallel and merges the
  results (each row carries its node); if some fail, the others' rows are
  shown and the status says `1 of 3 nodes failed: …`.
- **Activity views:** clients (default; `CLIENT LIST` with every field in
  the server's order for the side panel; sorted by idle ascending; `a`
  hides clients idle more than 60 s), `s` slowlog (`SLOWLOG GET 128` per
  node, merged newest first; the panel shows the whole command), `L`
  `LATENCY LATEST` (usually empty: the latency monitor is off by default,
  and the list says so). `n` cycles the node selector in cluster mode
  (all → each node). Each switch loads at once; auto-refresh refreshes only
  the shown view. The node column appears only for "all nodes"; the `db`
  column is dropped in cluster mode.
- **`x` kills a client** with `CLIENT KILL ID` on the client's own node
  (0 → "client N not found"): yes / no with id, addr, name, user, node,
  last command and idle time; typed id on `env: prod` read-write; hidden
  and refused on read-only connections.
- **Info** sends a bare `INFO` (Redis 6.2 cannot take several sections);
  maxmemory and its policy come from INFO memory, so no `CONFIG GET`.
  Sections: server (version, mode, role and replicas, uptime), memory
  (used, max + policy, a usage bar when maxmemory is set, fragmentation),
  throughput (ops/s, connected / blocked clients, hit ratio, evicted,
  expired), keyspace per DB (the current DB marked), persistence (RDB,
  AOF). **Cluster Info** adds a CLUSTER section (every node with role,
  slot ranges or `→ master`, health; topology from `CLUSTER SHARDS`,
  falling back to `CLUSTER NODES`) and shows one node's stats: `n` cycles
  the nodes, the default is the first master.
- **Big keys** (`b` on Info): M6's `Scan` (COUNT 500, every master in
  cluster mode, the current DB in standalone mode) up to 50,000 keys,
  never `KEYS`; one pipelined `MEMORY USAGE key` per batch with the
  server's default SAMPLES 5 (SAMPLES 0 would read every element of huge
  collections); `TYPE` only for keys entering the top 20. **Rate-limited
  to 5,000 keys a second** (batches paced against elapsed time: 50,000
  keys take at least 10 s). Progress after every batch; the top 20 fill
  in as they arrive. `ctrl+c` stops and keeps what was found ("stopped
  early after N keys"); hiding the tab stops it too; `esc` closes; `r` /
  `b` run again. Keys that vanished are skipped; a refused `MEMORY USAGE`
  fails the run.
- Debug log: activity failures, kills, big keys start / stop / finish
  (counts, elapsed) — never key names, client names or arguments.

### Kafka Brokers (`kafka.ClusterAdmin`)

- **`Cluster`** sends one all-topics Metadata request (internal topics
  included) and ApiVersions per broker, in parallel. A metadata failure
  fails the refresh; a broker that does not answer ApiVersions only gets
  an unknown version and its error. The cluster version is the distinct
  per-broker guesses, comma-joined while brokers differ (`3.8, 3.9`).
- **Under-replicated** = ISR < replicas, **offline** = no leader, counted
  across every topic. Each broker shows leaders, replicas and out-of-sync
  partitions; brokers that partitions name but metadata does not list are
  `unavailable` rows.
- **Controller:** Metadata's controller id, shown as `*` after the id and
  `broker N · controller` in the side panel. On KRaft clusters Kafka
  reports a live broker there (clients cannot reach the quorum
  controllers).
- Title `brokers · N · cluster <id> · N under-replicated` (error colour
  when > 0), `· N offline` when > 0. Auto-refresh like Groups. `y` copies
  host:port.

### Hand-off (`internal/handoff`, SPEC §6.7)

- **`u` works in every tab of SQL and Redis workspaces** when the tab does
  not use the key itself (not while a text input has focus): the
  workspace asks the first tab implementing `workspace.Handoffer` (Tables,
  Keys) and the app runs the tool. **`k` opens kcat on the Kafka Topics
  and Messages tabs**, as SPEC §6.6 and §6.7 say; there it no longer moves
  up (`↑` does), noted in the help.
- **Flow:** the tool is looked up first (`handoff.Installed`), so a
  missing tool says `install with: brew install …` before any keychain
  prompt; then the password is resolved through the workspaces' caching
  resolver, the launch is prepared in a `tea.Cmd`, and `tea.Exec` hands
  over the terminal. The callback calls `Cleanup` too (Bubble Tea skips
  `Run` when it cannot release the terminal). Back in lode the status bar
  says `back from usql` or the exit error. Launches are logged with
  `LogValue` (tool, arguments, names of the variables set) — never values.
- **usql:** Postgres passwords go through a temporary pgpass file named by
  `PGPASSFILE` (usql's `postgres://` driver is pgx, which reads it when
  the DSN has no password; `PGPASSWORD` is removed because it would win).
  **MySQL / MariaDB passwords (and Postgres passwords a pgpass line cannot
  hold) go in the URL inside the `USQL_DSN` environment variable**, never
  argv: usql no longer reads `~/.usqlpass`, offers `USQL_DSN` to keep
  passwords out of argv and removes it from its own environment, and
  go-sql-driver reads neither `MYSQL_PWD` nor option files. A password in
  the config URL moves out of the URL. The scheme is normalised to
  `postgres` / `mysql` / `mariadb`; on read-only connections Postgres gets
  `options=-c default_transaction_read_only=on` (appended to existing
  options), MySQL `transaction_read_only=1`, MariaDB `tx_read_only=1`
  (SPEC §7.1). Without a password the environment is untouched, so the
  user's own `~/.pgpass` still works.
- **usql's install hint is `brew install xo/xo/usql`**: usql is not in
  homebrew-core (SPEC §6.7 says `brew install usql`).
- **redis-cli / valkey-cli:** redis-cli preferred, valkey-cli as the
  fallback (hint `brew install redis` when neither exists); `-h -p`,
  `--user` whenever the URL names one, `--tls` and `--sni <host>` (not for
  IPs) for `rediss://`, `--insecure` for `skip_verify=true`, `-c` in
  cluster mode, `-n <db>` (the workspace's current DB) otherwise. The
  password goes only in `REDISCLI_AUTH` (valkey-cli: also
  `VALKEYCLI_AUTH`, which 9.0 reads first); without a password stale
  copies are removed. On read-only connections `redis-cli is not
  read-only — use a read-only ACL user` is printed on the terminal before
  the tool starts.
- **kcat:** `kcat -F <tmp>/kcat.conf -C -t <topic> [-p N] -o …` with the
  tab's start position (newest → `end`, newest−N → `-N`, oldest →
  `beginning`, offset → `N` with a partition, timestamp → `s@<ms>`); the
  Topics tab starts at newest, all partitions. The file holds
  `bootstrap.servers`, `client.id=lode-kcat`, `security.protocol`, and
  the SASL mechanism, user and password — never `-b` or `-X` in argv.
  aws-msk-iam is refused (kcat cannot do it); values kcat would mangle are
  refused without echoing them.
- **Temporary files:** one `MkdirTemp` directory (0700) per launch, files
  created `O_EXCL` 0600, removed when the tool exits (any status, also
  when it cannot start), by an idempotent `Cleanup`, and on every
  constructor error path. A launch prepared but not started yet is
  removed when lode quits first (and one prepared while quitting at once);
  one for a workspace the user left meanwhile is dropped with a note.
- The hand-off unit tests use fake passwords inside config URLs and an IP
  host on purpose (moving a URL password out of argv; no `--sni` for IPs);
  everything else follows the localhost / `env:` rule. The environment is the user's own plus the
  documented variable, earlier copies replaced.

### Quick switcher (`ctrl+o`)

- An overlay over every valid connection: the workspaces shown most
  recently first (so `ctrl+o enter` goes back to the previous one), then
  the others in config order, the one on screen last (`current`); open
  ones say `open`. Typing filters fuzzily (a subsequence; consecutive and
  word-start matches score higher) on the name, then on type and env
  (`redis`, `prod`, `cluster`), name matches first.
- It opens from anywhere, also while a text input has focus (a `ctrl+`
  key, SPEC §6.2), and takes every key while open: `↑↓` / `tab` /
  `ctrl+p` / `ctrl+n` move, `enter` switches, `backspace` / `ctrl+u` edit,
  `esc`, `ctrl+o` and `ctrl+c` close it (`ctrl+c` does not quit here).
- **Switching hides the workspace on screen** (its loads, refreshes and
  consumers stop as when going home) and shows the other one with its
  state; `h` and the picker keep working as before.

### Read-only end to end

- Integration tests per engine (`internal/tui/readonly_integration_test.go`)
  drive the real app against read-only connections: Postgres (env: prod),
  MySQL and MariaDB (readonly: true) refuse a `CREATE TABLE` server-side,
  and the Activity tab neither offers nor sends cancel / terminate while
  another client's session keeps running; Redis, Valkey and the cluster
  refuse `x` / `T` in Keys, `SET` / `DEL` / `FLUSHDB` in the Console and
  `x` in Activity while Activity and Info still read; Kafka refuses
  produce and offset reset. Each also checks that the backend refuses on
  its own (`ErrReadOnly`).

## M8 — goreleaser, Homebrew tap, README with GIF, man page

### Carried-over follow-ups

- **Narrow lists keep their important column.** `splitlist.Column` has
  `Min` (the Flex column keeps that width while others give way) and
  `Drop` (hidden — no header, gap or click zone — when the columns do not
  fit, lowest first). Order: Flex down to `Min`, then Drop columns, then
  Shrink columns, then Flex down to 4; a drop that frees more than needed
  gives the rest back to the Flex column. Hiding a column beats cutting
  every row's value; the sort column is never hidden. SQL Activity: the query keeps 16 cells and `client`
  (in the side panel anyway) goes first; Redis Activity: the client name
  is the Flex column (10 cells) and `lib` goes first.
- **The hand-off names the tool it starts.** The tool is looked up in its
  own command first (`handoffFoundMsg`), then the status bar says
  `starting valkey-cli…` when only valkey-cli is installed, and only then
  is the password resolved and the launch prepared;
  `handoff.Installed` returns the tool it found.
- **Brokers refresh: not changed.** The tab shows per-broker leader /
  replica / out-of-sync counts and the cluster's under-replicated
  partitions, which need every partition's leader and ISR on every
  refresh. A cached topic list would still have to ask Metadata for each
  of those topics — the same response — so it saves nothing. The cheap
  alternative (full metadata every Nth refresh, brokers only in between)
  makes the counts stale and is left for later; the tab only refreshes
  while shown and backs off on slow clusters.

### Release

- **goreleaser v2** (latest, 2.20 at the time), config `.goreleaser.yaml`:
  `goos` darwin / linux × `goarch` arm64 / amd64 (SPEC §3),
  `CGO_ENABLED=0`, `-trimpath`, the Makefile's `-s -w -X main.version
  -X main.commit -X main.date` with the short commit and the **commit's
  date** (`mod_timestamp` too), so rebuilding a tag gives the same
  binary. Archives are `tar.gz` with `README.md`, `LICENSE*` and
  `manpages/lode.1.gz`; SHA-256 `checksums.txt`; changelog from `git`
  (merge commits excluded); `prerelease: auto`. Snapshot versions are
  `<next patch>-snapshot-<commit>` (no `+`, which some URL handling turns
  into a space).
- **Private repository; source formula in this repository** (owner's
  decision after the PR opened; supersedes the first M8 design, a
  goreleaser cask in a public `aurelius15/homebrew-tap` with a token).
  Homebrew downloads bottles, casks and archive URLs anonymously, so from
  a private repository they 404 for everyone, the owner included; a public
  tap does not change that. A formula whose `url` / `head` is
  `ssh://git@github.com/aurelius15/lode.git` (`using: :git`) is fetched
  with the user's own SSH key, so lode ships `Formula/lode.rb` here and
  the repository is its own tap (`brew tap aurelius15/lode
  git@github.com:aurelius15/lode.git`). The formula builds with Go
  (`depends_on "go" => :build`, `CGO_ENABLED=0`, the release ldflags with
  the commit and its date from git) and installs `lode(1)` from
  `tools/genman`; `test do` runs `lode --version`. No second repository,
  token or secret; a locally built binary is not quarantined, so the
  unsigned binary needs no `xattr` step. The release bumps the formula's
  `tag:` in a PR before tagging; `release.yml` refuses a tag the formula
  does not name. goreleaser still builds the archives and checksums on
  the (private) GitHub release for `gh release download`; its
  `homebrew_casks` entry is gone. Verified on macOS arm64: `brew install
  --HEAD` from a temporary tap fetched the branch over SSH, built in 34 s,
  `lode --version`, `man lode` and `brew test` passed. Also `make install`
  (`PREFIX`, default `/usr/local`) for clones.
- **Release workflow** (`release.yml`): `v*` tags only; job 1 checks the
  tagged commit is on `main`, job 2 calls `ci.yml` (now also
  `workflow_call`) so the full CI — integration and macOS included — must
  pass on the tag, job 3 runs goreleaser with `contents: write`; the
  workflow default is `contents: read`. No `${{ }}` expression reaches a
  `run:` line (the only one uses `$GITHUB_SHA` from the environment).
- **Snapshot on every PR.** The CI `cross` job also runs `goreleaser
  check` and `goreleaser release --snapshot --clean` after `make cross`:
  with the warm build cache it takes seconds, runs in parallel with the
  slower jobs, and catches a broken release config, man page or cask
  before a tag does. Path filtering was not worth a new action.
- **`lode --version`** existed since M1 (`version`, `--version`); the
  release build fills version, short commit and date (`lode 0.1.0
  (abc1234, 2026-12-01) go1.27.4 darwin/arm64`). `make build` strips the
  tag's `v` like goreleaser's `{{ .Version }}`, so both print `0.1.0`.
  `go install` builds fall back to the module version.
- **`make ci` covers the release config** through `release-dry`
  (`goreleaser check` + snapshot) when goreleaser is installed, and says
  it skipped them otherwise; CI always runs them.

### Man page

- **Generated, not committed.** lode has no CLI framework, so the
  commands and flags became data (`cli.Commands`, `cli.Flags`, each with
  a one-line summary and a man page paragraph); `lode help` (`cli.Usage`)
  and `cli.ManPage` both render them. The page adds the config template
  (`config.Template`, the same text `lode config edit` writes), the
  config types and workspace tabs (`config.Types`, `backend.Kind.Tabs`),
  the global key bindings (`internal/tui/keys`), password sources,
  safety, hand-off, environment, files and exit status.
  `tools/genman` writes `manpages/lode.1.gz` (gzip without name or time,
  reproducible); `make man` and goreleaser's `before` hook run it (dated
  with the commit). Because nothing is committed, nothing can go stale;
  `TestManPage` checks that every command, flag, tab and section is in
  the page, that text is escaped (no stray control lines, `\-` in
  options, non-ASCII as `\[uXXXX]`), and lints it with `mandoc -T lint`
  where mandoc exists (macOS).

### README and demo

- **The GIF is recorded by vhs** (0.12) from `docs/demo.tape` with
  `make demo` (build, seed, `./lode` on `PATH`): picker → `pg-local`
  Tables and a table preview → a Query → `ctrl+o` to `redis-local`, key
  tree → `ctrl+o` to `kafka-local`, `lode.orders` from newest−20,
  following. 1280×720 at 10 fps, Catppuccin Mocha, ≈1.8 MB. Only the
  `example.config.yaml` connections (localhost) and the compose test
  password through `env:LODE_TEST_PASSWORD` (exported by make, not in the
  tape); no secret appears on screen.
- **README** is for users now: features, install (Homebrew once
  published, `go install`, archives), quick start, a config example with
  placeholder hosts (`*.example.com`), keys per workspace, production
  safety, hand-off, files, troubleshooting, local try-out, status,
  development. The detailed per-tab behaviour moved to `man lode` and
  `?` in the app.
- **SPEC §11 terminals / themes** cannot be checked by an agent: the
  manual steps were in the M8 brief (now
  [history/milestones/M8.md](history/milestones/M8.md)) and are kept in
  [development.md](development.md#manual-check-terminals-and-themes).

## After v1 — adding connections from the picker

- **`a` on the home screen opens an "Add connection" form** (the shared
  `form` component): type, name, then only the fields that type uses —
  `url` (SQL, Redis), `mode` (Redis), `brokers` / `tls` / `sasl` (Kafka;
  `username` + `password` for plain / scram, `region` + `profile` for
  `aws-msk-iam`) — then `env` and `read-only` (`auto` follows the env:
  the choice reads `auto (yes)` for prod). Hidden fields keep their
  values, so switching the type back and forth loses nothing; values of
  hidden fields are never written. Brokers may be separated by commas or
  spaces. `ctrl+t` tests, `ctrl+s` saves, `esc` closes; the form takes
  every plain key (SPEC §6.2). `ctrl+c` cancels a running test and quits
  otherwise, as everywhere.
- **Validation is `config.Load`'s own**, run on the entry alone
  (`config.Entry.Check`), plus two stricter rules for the form: the
  password must be a source (`env:`, `cmd:`, `keychain:`) and the URL must
  not hold a password. SPEC §4 allows plain-text passwords in a
  hand-written file; a form that writes them for the user would make the
  discouraged way the easy one. The password field is masked as soon as
  its text cannot be the start of a source, so a password typed there by
  mistake is never on screen. Errors block saving; warnings (e.g. SASL
  plain without TLS) do not and show in the side panel after the reload.
- **Test before saving.** `ctrl+t` runs the home screen's check (secret,
  connect, ping, version) on the entry without touching the file; an
  empty name is fine for a test. The result stays in the form.
- **The config file is edited as text, not re-encoded.** Marshalling the
  whole file would drop comments and reorder keys, so `config.Add`
  renders only the new item (goccy/go-yaml, which quotes values such as
  `"no"` or `cmd:` commands with `: `) and inserts it after the last
  non-comment line of the top-level `connections` list, with the list's
  own indentation, line endings and blank-line separation. A missing
  file is created from the template; a missing `connections` key is
  appended. Flow lists (`connections: [ … ]`), aliases, several YAML
  documents and invalid YAML are refused with a pointer to `e`.
- **Verify, then replace atomically.** The edited text is parsed again
  and must contain every existing connection and the defaults unchanged
  plus exactly the new entry; anything else (e.g. a `|+` block scalar at
  the end of the list) refuses the add and leaves the file alone. The
  file is replaced through a temporary file and a rename in its
  directory, keeping its permissions; a symlinked config (dotfiles) is
  written through the link, which stays a link.
- **After saving** the config is reloaded and re-checked like `r`, the
  filter is cleared and the new connection selected.

## After v0.2.0 — public repository

- **The repository goes public under MIT** (owner's decision; supersedes
  M8's "private repository"). MIT matches the Charm libraries lode is
  built on; every dependency is MIT, BSD or Apache-2.0 except the MySQL
  driver (MPL-2.0, file-level copyleft on the driver's own files, which
  lode uses unmodified). Release archives now ship `LICENSE` (named
  explicitly in `.goreleaser.yaml`, so a missing file fails the build
  instead of shipping without one).
- **History is published as it is.** It was scanned for secrets (every
  commit on every branch: only the compose test password and example
  hosts). Rewriting authors would not hide them: GitHub keeps the pull
  request refs, so only a new repository would, at the cost of the PR
  history. Merged branches are deleted before the switch; new commits use
  the owner's GitHub noreply address.
- **Homebrew: the same source formula, over HTTPS.** `Formula/lode.rb`
  fetches `https://github.com/aurelius15/lode.git` (tag / `main`) instead
  of `ssh://`, declares `license "MIT"`, and the tap is added with the
  HTTPS URL. It stays a source build in this repository rather than a
  goreleaser cask in a separate tap: the archives are not signed or
  notarized, so a cask's binary would be quarantined by macOS, and a
  separate tap needs a token. Options for later are in
  [releasing.md](releasing.md#notes).
- **`go install` needs no setup**: the module is served by the public Go
  module proxy, so `GOPRIVATE` and the SSH `insteadOf` rule are gone from
  the docs.
- **macOS CI on every PR once public.** The `macos` job's condition is
  `github.event_name != 'pull_request' || !github.event.repository.private`:
  macOS minutes cost 10x on a private repository but nothing on a public
  one, so the switch needs no workflow change.
- **Community files**: `CONTRIBUTING.md` (setup, `make ci` / `make it`,
  goldens, conventions), `SECURITY.md` (GitHub private vulnerability
  reporting, scope: credentials, read-only mode, hand-off),
  issue templates for bugs and features (blank issues off, security
  reports sent to the advisory form), and `.github/dependabot.yml`
  (weekly, grouped: Go modules and GitHub Actions). Dependabot only bumps
  versions of existing dependencies, so SPEC §3 still governs new ones.
- **The `ci-ok` gate becomes enforceable**: a public repository on the
  free plan has rulesets, so `main` requires a PR and the `ci-ok` check
  (no approvals, so autonomous merges keep working). The settings are in
  [releasing.md](releasing.md#repository-settings).
- **v0.2.1 is the first public release.** Tags up to v0.2.0 predate the
  licence, so their archives carry none.

## After v0.2.1 — user name sources

- **User names take the password sources.** `sasl.username` (Kafka) and a
  new `username:` key (SQL, Redis) accept `keychain:`, `env:` and `cmd:`
  like `password:`, or a plain name. Managed services often issue the
  user name with the password (a Confluent API key and secret, a
  generated database user), and keeping one in the keychain and the other
  in the file split one credential in two. SPEC §4's "same password
  sources" for SASL was ambiguous about the user name; it now says so.
- **`username:` replaces the URL's user, never both.** A source cannot sit
  in the URL (`postgres://env:PGUSER@…` reads as user `env`, password
  `PGUSER`), hence a key of its own. Setting it next to a user in the URL
  is an error, as for `password:`. On Kafka connections it warns like any
  key the type does not use; the SASL user stays in `sasl.username`.
- **Resolved once, with the password** (`backend.Credentials`): the user
  name first, then the password, through the same caching resolver, so a
  keychain prompt appears once per source. The result is a copy of the
  connection with the resolved user in the URL (SQL, Redis; a password in
  the URL is kept) or in `sasl.username` (Kafka), handed to the drivers
  and the hand-offs unchanged; the backends and `internal/handoff` needed
  no change. A source that resolves to an empty value is an error
  (`username: env:X is empty`) rather than a login as nobody.
- **User names are not secrets.** The home screen shows the configured
  source (`env:PGUSER`), not the resolved name, since resolving there
  would be I/O in `View` and could raise a keychain prompt. The resolved
  name is not wrapped like a password: it can appear in server errors
  (pgx says `user=…`) and in hand-off arguments (the usql URL,
  redis-cli `--user`), as a user in the URL always did. A plain-text user
  name gets no warning.
- **The add form** shows `username` for every type: optional for SQL and
  Redis (between `url` and `password`), required for Kafka plain / scram.
  It is never masked and may be a plain name.

## After v0.3.0 — export format choice

- **One export dialog with a format choice.** `e` used to export CSV and
  `E` JSON lines, and the hint bar's `e/E export` hid which was which. The
  Query tab's export dialog (title `Export result`) now has a
  `format  ◂ CSV ▸` line above the path: `tab` / `shift+tab` cycle CSV →
  JSON lines → JSON. The `confirm` component gained the choice
  (`Options.Choices`, `Choice`, `ChoiceName`) for any dialog kind, drawn
  like the form's choice fields; `←` `→` stay with the path's text cursor.
- **The extension follows the format** only while the path ends in the
  previous format's extension (`.csv` ↔ `.jsonl` ↔ `.json`); a name the
  user typed with another extension is kept as it is.
- **`e` starts at the last exported format** (CSV until something is
  exported; per Query tab, in memory, a cancelled dialog does not count),
  so a JSON user presses `tab` once. `E` stays and starts at JSON lines.
- **JSON** is one array of the same row objects as JSON lines (same
  value rules), indented by two spaces, one element per row, `[]` for no
  rows, written row by row like the other formats.

## After v0.3.0 — faster CI and releases

Before: about 8½ minutes per CI run and 12 to 16 per release. Where the
time went, measured from the job logs:

- **`internal/tui` tests waited on cursor blinks.** The synchronous test
  driver (`drive` / `runCmd`) runs each command and gives up after
  `cmdTimeout` (30 ms; 2 to 10 s in the integration tests). Every focus
  and keystroke in a text input returns bubbles' 530 ms blink timer, whose
  message the driver drops anyway, so the unit tests spent 99 of 127 s
  and the integration tests 152 of 178 s waiting on blinks. That package
  is the longest step of the test, race, macOS and integration jobs.
- **The integration job ran the unit tests again** (`go test -tags
  integration ./...`), `internal/tui` included.
- **The build cache was frozen.** actions/setup-go keys its cache on
  `go.sum` alone and shares it between jobs, so it was written once, by
  the first job to finish, and then only restored: the race, cross and
  macOS builds and the release's goreleaser build (3½ min) were cold.

What changed:

- **`components.CursorMode`.** Every text input and area is made with
  `components.NewTextInput` / `NewTextArea`, which set the cursor to
  `CursorMode` (blinking). The `internal/tui` tests' `TestMain` sets it
  static, which renders the same under the driver (it never delivers a
  blink) and returns no blink timers. golangci-lint's `forbidigo` rejects
  `textinput.New` / `textarea.New` anywhere else, so a new input cannot
  bring the waits back. A test-only knob in the product code, chosen over
  teaching the driver to recognise blink commands: those wrapped by the
  workspace (`wrapTab`) are opaque closures.
- **`make it` runs only `TestIntegration*`**, in the packages with
  `integration`-tagged files; `make it-names` fails if such a file has a
  test named otherwise, which `make it` would skip.
- **A cache per job** (`.github/actions/setup-go`): Go from go.mod with
  setup-go's cache off, and `GOMODCACHE` + `GOCACHE` restored from the
  newest entry of the same job on main (keyed by OS, arch, Go version,
  job, `go.sum` and commit). Only pushes to main save one, as the job's
  last step: other refs' caches cannot be read by pull requests, and
  saving them would only evict main's from the 10 GB repository budget
  (about 6 × 300–500 MB per push to main). The release's goreleaser job
  restores the `cross` job's cache, which built the same four platforms.
- **The compose Redis cluster has `init: true`**: `tail` as PID 1
  ignored SIGTERM, so `make it-down` waited 10 s for the kill.
- **Not changed: the release still runs the whole CI on the tag**, though
  the tagged commit already passed it on main. Reusing that result would
  save runner minutes but little time (a tag pushed right after the
  merge runs both at once) and would make the release depend on another
  workflow's run.

## After v0.3.1 — integration packages side by side

`make it` runs the integration packages at the same time against the one
compose stack. Some tests compared what a server held before and after,
and saw what another package created meanwhile: the TUI's offset-reset
wizard group (`lode-it-wizard-…`) in the Kafka backend's "browsing
created no consumer group" check (SPEC §11, `TestIntegrationBrowseAndProduce`,
failing at random), and the SQL backend's scratch tables in the TUI's
"public · 7 tables". `make it` then ran one package at a time (`-p 1`),
which cost about 10 s of tests, serialised the test builds too, and
left `go test -tags integration` over several packages flaky.

- **Test-made names carry a prefix, and checks leave those out.** What an
  integration test creates on the shared services is named `lode_it_…`
  (SQL tables and views) or `lode-it…` (Kafka topics and groups, Redis
  keys and channels): names the seed and lode never use
  ([development.md](development.md#conventions)). `-p 1` is gone.
- **Consumer groups.** Both SPEC §11 checks (the Kafka backend's and the
  TUI's `TestIntegrationKafkaWorkspace`, which raced the backend's own
  `itGroup` groups the same way) fail on a group that appeared while
  browsing unless it starts with `lode-it-`. Groups that disappeared
  meanwhile are ignored: browsing cannot delete one.
- **Table count.** The TUI test expects the seed's seven tables plus the
  `lode_it_` rows on screen; both come from the one listing the header
  counts, so the sum is exact whatever the SQL tests hold at that moment.
- **Not chosen: looking for the group lode would use.** Browsing assigns
  partitions directly (`kgo.ConsumePartitions`) and has no group id, so
  there is no name to look for; a group lode created by mistake would get
  some other name, which the before/after listing catches.
- **Not chosen: new groups with offsets in the browsed topic.** The TUI
  browses the seeded `lode.orders`, where the other tests' groups commit
  offsets too.
- **Gap.** A group that browsing created and named `lode-it-…` would
  pass; only an id copied from the backend test's topic (`lode-it-<n>`)
  could have that name.
- **The wizard test leaked its group.** It closed its Kafka client with
  `defer`, which runs before `t.Cleanup`, so the group's deletion failed
  unseen and every local `make it` left a `lode-it-wizard-…` group behind
  (CI starts from a fresh stack). The client now closes in a cleanup
  registered before the deletion's.

## After v0.3.1 — releases from the formula bump

Before, a release took two steps: merge the PR that bumps the formula's
`tag:`, then a person tags the merge commit and pushes the tag, which
runs `release.yml`. Between the two, stable `brew install` failed (the
formula named a tag that did not exist), for as long as the person took.

- **Merging the bump publishes the release.** A `release` job at the end
  of `ci.yml` runs on pushes to `main` (not forks), after `ci-ok`: if the
  tag the formula names does not exist, it creates the annotated tag
  (`lode X.Y.Z`, tagger `github-actions[bot]`) on that commit, pushes it
  and runs goreleaser (with the `cross` job's cache and
  `GORELEASER_CURRENT_TAG`). It is a job of the same run, not
  `release.yml` on the tag, because a tag pushed with the `GITHUB_TOKEN`
  starts no workflow. That is a gain, too: the commit's CI has just
  passed, so the CI does not run a second time on the tag. The stable
  `brew install` gap shrinks to the length of a CI run.
- **The version comes from the formula, checked against the tags.**
  `tools/formulatag` (`make formula-tag`, in `make ci` and the `cross`
  job, which hands the tag to `release` as a job output) requires
  exactly one `tag: "…"` in the formula, a stable semantic version
  `vMAJOR.MINOR.PATCH` (no leading zeros, pre-release or build part), and
  not below the highest stable tag on `origin` (`git ls-remote`, so a
  shallow clone does): the formula is what `brew install` builds, so it
  only moves forward. Running it on every PR makes a bad bump fail its
  `ci-ok` before it can merge; the `release` job needs no checks of its
  own. Whether the bump skips versions is not checked (a minor bump
  resets the patch). A Go tool with unit tests rather than shell in the
  workflow, like the other `tools/`. A stable tag pushed by hand above
  the formula's (which `release.yml` then refuses) fails every PR's
  check until it is deleted, as the manual path's recovery says anyway.
- **Each tag is published once, by whoever created it.** A person's tag
  runs `release.yml` (unchanged: on `main`, the formula names it, the
  whole CI, goreleaser); the `release` job publishes only tags it pushed
  itself. Its `git push` of the tag is the lock: if a person pushed the
  tag first, the push fails, the job sees the tag on GitHub and stops
  with a notice. A shared concurrency group with `release.yml` was not
  used: `release.yml` calls `ci.yml`, so the nested `release` job would
  wait on its own caller's group.
- **Re-runs.** On a push where the tag exists, the job publishes only if
  the tagger is `github-actions[bot]`, the tag is on this commit and no
  GitHub release exists: that is a re-run after goreleaser failed, and it
  resumes. A released tag, or a tag a person pushed, is left alone; a
  bot tag on another commit with no release gets a warning to re-run that
  commit's run. A partial release (goreleaser failed after creating it)
  counts as released, so it is deleted by hand before the re-run; telling
  it from a complete one was not worth the code. A failed CI run on the
  bump creates no tag, and the next commit of `main` whose CI passes,
  still naming the release, is tagged instead.
- **Pre-releases take the manual path only.** The formula names stable
  releases, or `brew install` would give everyone the release candidate.
  `release.yml` now accepts a tag `vX.Y.Z-<pre-release>` on `main`
  without the formula naming it (goreleaser's `prerelease: auto` marks
  the GitHub release), and rejects tags that are not versions. Its
  changelog and the next stable one's are cut at the pre-release tag, as
  goreleaser does; setting `GORELEASER_PREVIOUS_TAG` to skip it was left
  until a pre-release is actually cut.
- **`release.yml` grants its `ci.yml` call `contents: write`.** A called
  workflow cannot ask for more than its caller grants, and GitHub checks
  that when the run starts, before any `if`: the `release` job counts
  though it is skipped on a tag (its `if` needs `refs/heads/main`).
  `ci.yml`'s own `contents: read` keeps every other job read-only.

## After v0.3.1 — ordering the Data view by a column

SPEC §6.1 sorts every list client-side; the Data view pages a table on the
server, so ordering it is a new ORDER BY, and on a big table without a
suitable index that query reads and sorts the whole table for every page.

- **Keys.** `o` orders the Data view by the selected column ascending, `O`
  descending; the same key again goes back to the default order (primary
  key, or the server's natural order). Separate keys rather than one that
  cycles, so a descending order of an unindexed column costs one query, not
  two. A click on the header of the selected column cycles ascending →
  descending → default (SPEC §6.1 "click a column header to sort"); a click
  on another header only selects that column, as before, so a stray click
  never starts a query. The order resets to page 1 and keeps the column
  cursor; the header shows `▲` / `▼` and the title `ordered by <col> ▲`.
  The order lives with the Data view: leaving it and opening the table
  again starts in the default order.
- **Pages stay stable.** The ORDER BY is the column followed by the primary
  key as tie-breakers (`sqldb.OrderKeys`), all in one direction, so OFFSET
  pages neither repeat nor skip rows with equal values, and one index —
  read backwards for DESC — can serve all of it. An order by the key's
  first column is the key itself and keeps keyset paging (with `<` for
  DESC); any other column pages with OFFSET. Tables without a primary key
  order by the column alone, so equal values may shift between pages, as
  their default OFFSET paging already may. NULLs sort where the server puts
  them (Postgres: last ascending, first descending; MySQL / MariaDB: the
  other way round): an explicit `NULLS LAST` would keep Postgres from using
  a plain index for DESC.
- **When lode asks first.** Before the first page in a new order, lode asks
  the server (`sqldb.Browser.OrderIndex`, once per column and Data view)
  for an index that serves exactly that ORDER BY: one whose parts start
  with the column and the key's columns, all stored in one direction —
  on InnoDB counting the primary key every secondary index ends with, so
  an index on the column alone serves it there, but `(status, created_at)`
  does not serve `ORDER BY status, id` (MySQL sorts the whole table, as
  EXPLAIN shows). Indexes that cannot return rows in a plain ORDER BY
  order do not count: partial, expression, hash, prefix, invisible or
  ignored, another operator class, collation or NULLS placement, MEMORY's
  HASH indexes. On Postgres an index that only starts with the column also
  counts when its runs of equal values are small (no value, NULL included,
  on more than 1,000 rows by the planner's statistics, or a NOT NULL
  unique column): the planner reads the index and sorts each run by the
  key (Incremental Sort, Postgres 13+), which EXPLAIN shows costs about the
  rows a page touches; with few distinct values it sorts a large run first.
  Without such an index, and unless the table is small (row estimate up
  to 10,000), a dialog explains why the order may be slow — no index, a
  view or foreign table lode cannot judge, or an index check that failed —
  with the row estimate and the request timeout; `y` orders anyway, `n` /
  `esc` / `ctrl+c` keep the current order. Paging an accepted order does
  not ask again. Sorting is a read, so read-only connections order too.
- **Not in this change:** ordering by several columns, and ordering the
  Query tab's result (its statement is the user's; a client-side sort of a
  capped result would mislead).

## After v0.4.0 — completion in the Query editor and the Console

Before this change the Console completed only Redis command names with
`tab`, and the Query editor completed nothing. Now both complete as you
type, using the server's own names. SPEC §6.4 and §6.5 describe the
behaviour; this section records the choices behind it.

- **What completes.**
  - Query editor:
    - The dialect's keywords and functions. At the start of a statement,
      only the keywords that can start one.
    - Table, view and schema (or database) names where a table goes:
      after FROM, JOIN, UPDATE, INTO, TABLE, TRUNCATE, ONLY and LATERAL;
      after DESC / DESCRIBE / EXPLAIN at the start of a statement on MySQL;
      after a comma in FROM. Of the keywords, only ONLY and LATERAL are
      offered there.
    - Columns of the tables the statement names, through aliases: `o.`
      lists the columns of `orders o`.
    - `schema.` lists that schema's tables, and `schema.table.` lists the
      table's columns.
    - Nothing completes inside a string literal or a comment.
  - Console:
    - Command names, as the first word.
    - Subcommands of container commands (`CONFIG GET`).
    - Keys wherever the command takes a key, from COMMAND's first, last
      and step key positions (or the subcommand's own).
    - Nothing completes in a value.
- **When it opens.**
  - The list opens by itself while a word is typed (a qualifier's dot
    counts) and narrows as you type. It closes when the word is already
    the only candidate, on any key other than typing or deleting, on
    `esc`, and on a click.
  - `tab` after a word completes: a single candidate is taken at once,
    and several open the list. Elsewhere in the editor `tab` still
    indents.
  - `ctrl+space`, which the terminal sends as ctrl+@, opens the list at
    the cursor even with nothing typed. `tab` is the main key, because
    macOS takes ctrl+space to switch input sources.
  - In the list:
    - `tab` takes the highlighted item.
    - `↑↓` and `pgup` / `pgdn` choose.
    - `enter` takes the item only after `↑↓` moved the highlight, so a
      typed word followed by `enter` still inserts a newline or runs the
      command.
    - `esc` closes only the list; a second `esc` leaves the editor as
      before.
- **Case and quoting.**
  - Keywords and commands follow the case of the typed prefix
    (`sel` → `select`, `SEL` → `SELECT`).
  - With nothing typed, they follow the statement's first word, or for
    Redis subcommands the command. Otherwise they are upper case.
  - Names are inserted as the engine needs them: bare when it reads them
    back unchanged, quoted otherwise. Postgres uses `"…"`, and also for
    names with upper-case letters, which it would fold. MySQL / MariaDB
    use backticks. Reserved words are always quoted.
  - Redis keys that need it are quoted with redis-cli's rules.
- **SQL names.**
  - One catalog query per Query tab, on the first completion. It returns
    the name, kind and schema of the tables, views, materialized views and
    foreign tables the user can see:
    - Postgres: `pg_class`, limited to schemas with USAGE, without
      partitions or temporary schemas.
    - MySQL / MariaDB: `information_schema.TABLES`.
  - The catalog is capped at 20,000 entries (`sqldb.CatalogLimit`). Past
    that, the list says "more tables than lode lists".
  - The catalog also returns the search path: Postgres
    `current_schemas(true)`, or the current database on MySQL. It ranks
    unqualified names and resolves them.
  - Tables outside the path are offered qualified once a prefix is typed.
  - Columns come from `Describe`, one table at a time, once a statement
    names it. They are not in the catalog, so the first load stays small
    on big schemas.
  - A statement that may write (`sqldb.MayWrite`) marks the names stale,
    and the next completion reloads them. DDL run elsewhere shows up after
    such a statement or when the connection is opened again.
- **Ranking.**
  - Where a table goes: tables on the search path, then those of system
    schemas, then schemas, then qualified tables outside the path, then
    keywords.
  - Elsewhere: columns, aliases, functions, then keywords.
  - Prefix matches come before substring matches. Substring matching
    applies to names only, from two characters on.
  - The list holds at most 200 items.
- **Redis keys.**
  - Keys are searched with SCAN MATCH `<prefix>*` (glob characters
    escaped), never KEYS (`redis.KeysWithPrefix`). Each search:
    - runs at most 10 steps of COUNT 500, on every master in a cluster;
    - stops once it has 100 keys;
    - starts 150 ms after the last keystroke, within the request timeout.
  - A longer prefix narrows the last search's keys without asking again
    when that search reached the end of the keyspace. Otherwise it
    searches again, and meanwhile narrows the keys it already has.
  - An incomplete search says "more keys may match". An error, such as an
    ACL user without SCAN, stops key completion with a note.
  - Keys are not filtered by type, which would take a TYPE call per key.
  - COMMAND is loaded once per Console, on the first completion. It gives
    names, key positions and subcommands. Redis 7+ lists subcommands
    itself; for 6.2 lode has a short built-in list of the common container
    commands' subcommands, without key positions.
- **The list.**
  - A bordered box below the word, or above it when it does not fit. In
    the Console it is always above, since the input is the last line.
  - Labels line up under the word, up to 8 rows. Each row shows the name
    and a detail: keyword, function, table or view, or the column type
    (`table · type` when the statement names several tables).
  - A footer shows the position, plus a note while names load.
  - Names pass through `decode.SingleLine`, so control characters in a
    server's names never reach the terminal.
  - The box stays off the frame's side borders.
- **Not in this change:**
  - completion in the Keys tab's MATCH filter;
  - columns of subqueries and CTEs;
  - function signatures;
  - filtering keys by type.

## After v0.5.0 — checks read secrets again

A connection broken by a missing or wrong secret stayed broken after `c`
or `r`, even once the secret was fixed. The TUI's resolver cached every
value it read for the life of the process, including an empty `cmd:`
output (a password-manager command in a pipeline exits 0 when the item is
missing) and a wrong value, and checks read from that cache. Only errors
were not cached, so a `keychain item not found` recovered while an empty
or stale value never did.

- **Checks read the sources again.** Every check (on start, `c`, `r`,
  after the editor, the add form's `ctrl+t`) re-reads the user name and
  password sources (`secret.Resolver.Reread`) and caches the result.
  Workspaces and hand-offs keep using the cache, so opening one still
  does not prompt. A keychain item that asks the user each time
  ("Allow" rather than "Always Allow") now asks on every check too: a
  check is how the user asks whether the secret works, so it has to read
  it.
- **Considered: clearing the cache on `r` only.** That left `c`, the add
  form's test and the reload after the editor on the old value, and it
  could not tell which open workspaces hold a stale secret.
- **A failed re-read keeps the cached value.** The check reports the
  error, but a denied or timed-out prompt does not take away a value that
  works, and open workspaces carry on.
- **Workspaces holding the old value are reset**, like a config change:
  fresh tabs that reconnect lazily with the new value. A check reports the
  sources whose value differed from the cached one
  (`backend.Result.SecretsChanged`, sources only); the app resets every
  open workspace whose connection uses one of them, so connections sharing
  a keychain item or variable move together. Reconnecting in place would
  keep tab state but would also drop a running consumer or transaction
  without a word; a reset is what a config change already does.
- **A `cmd:` that prints a new value on every call** (a short-lived token
  such as `aws rds generate-db-auth-token`) resets its open workspaces on
  every check. Such tokens expire, so a workspace that kept the first one
  would fail on its next reconnect; the reset reconnects with a fresh
  one. Telling a rotating token from a fixed secret is not possible from
  the output alone.
- **A stale check result still reports its change.** A check superseded
  by `r` has already cached the new value, so its result is dropped for
  the status but not for the workspace reset; otherwise a workspace would
  keep the old value with nothing left to reset it.
- **`env:` is unchanged:** it reads lode's own environment, which a
  running process cannot see change. Restart lode after exporting a new
  value.
- `lode check` never cached, so nothing changes there.

## After v0.5.1 — README pitch, comparison and Windows

- **The opening says two things**: one terminal UI for every engine, with
  a workspace per type, and safety with production (read-only for
  `env: prod`, the red header, confirmations, secrets out of argv and
  logs). The feature bullets keep the detail; the safety bullet now says
  how read-only is enforced rather than repeating the opening.
- **"Compared to other tools" follows the feature bullets**, before
  Install: it answers the first question a new reader has after the
  pitch, and Install stays one short scroll away. Six rows, the tools a
  user of each engine is most likely to know: lazysql, Harlequin,
  pgcli / mycli, iredis, kaskade, kcat.
- **Claims about other tools come only from their own README**, read in
  December 2026, and the section says so. A capability their README does
  not state is left out rather than guessed, and "Where lode differs"
  only states facts about lode. The table also says where lode does less
  (Avro, Protobuf, Schema Registry, creating or editing topics), so it
  reads as a map, not a pitch. When a row goes stale, fix it from the
  tool's README or drop it.
- **Windows is "not supported yet", not a non-goal.** SPEC names macOS
  and Linux (§1, the release platforms in §3) but rules nothing out; there
  are no Windows builds and CI does not run there (`cmd:` sources and the
  editor also go through `/bin/sh`). The README says so under Install and
  in the Status list and asks for an issue, as scope beyond §2 does
  (§12). No SPEC change: behaviour is the same.

## After v0.5.1 — prebuilt Homebrew formula in aurelius15/homebrew-tap

`brew install` built lode from source with Go: about 30 s, with Go
installed as a build dependency. After each stable release, a formula in
a separate tap, `aurelius15/homebrew-tap`, now installs the release's
archive instead (`brew install aurelius15/tap/lode`). This change only
adds it: the source formula here stays, and so does its release trigger.

- **The tap supersedes two earlier reasons for keeping the formula
  here** (owner's decision): M8's *Private repository; source formula in
  this repository* (the repository is public now, so Homebrew can
  download the archives) and v0.2.0's *Homebrew: the same source
  formula, over HTTPS*, whose "a separate tap needs a token" is answered
  by a deploy key in an environment (below). Its other reason, the
  quarantine, still rules out a cask.
- **A formula, not a cask.** The archives are not signed or notarized:
  macOS quarantines what a cask downloads and Gatekeeper blocks it, while
  Homebrew does not quarantine a formula's download. Go's linker
  ad-hoc signs darwin/arm64 binaries, which is all Apple silicon needs to
  run one. Revisit as a cask if the binaries are ever signed with a
  Developer ID and notarized.
- **Rendered by `tools/brewformula`, not goreleaser's `brews`.** `brews`
  is deprecated (since goreleaser v2.10, for `homebrew_casks`: a cask,
  above), and `goreleaser check`, which CI runs with `~> v2`, fails on
  deprecated options. A Go tool with unit tests, like `formulatag`. Its
  golden file (the v0.5.1 formula, from v0.5.1's own `checksums.txt`) is
  regenerated by running the tool, not with an `-update` flag, which
  stays `internal/tui`'s alone; `ruby -c` checks it where Ruby is
  installed. The stable-version rules are a copy of `formulatag`'s (a
  dozen lines; both are commands, and sharing them would have meant
  changing `formulatag` and the release check in this change).
- **The formula.** `desc`, `homepage` and `license` as in
  `Formula/lode.rb`; `on_macos` / `on_linux` × `on_arm` / `on_intel`,
  each with the release download URL and its SHA-256; `bin.install
  "lode"` and `man1.install "manpages/lode.1.gz"` from the archive; a
  `head do` block (the git URL, branch `main`, `depends_on "go" =>
  :build`) whose install is `Formula/lode.rb`'s exactly (a test compares
  them), so `--HEAD` keeps working from the tap; `test do` checks `lode
  --version`. An explicit `version` line: Homebrew reads the version from
  the `/releases/download/vX.Y.Z/` URL only since 6.0.14, and an older one
  (say with `HOMEBREW_NO_AUTO_UPDATE`) would read `64` from the archive
  name (`…_arm64`), which breaks `test do` and upgrades. A redundant
  `version` costs only a `brew audit --strict` note, an audit users never
  run on a third-party tap.
- **Written after the release is published, from its `checksums.txt`.**
  The sums exist only then, so the tap never decides whether a release
  happens; the release trigger is untouched. The job downloads the
  release's assets and checks them against `checksums.txt` before
  rendering. The tool requires all four archives, refuses a pre-release tag and a tag
  below the release the tap names (`-current`; the same tag again is a
  re-run), and the job pushes only when the formula changed, so a re-run
  or a second call is harmless.
- **Called once per release, from the path that published it.** ci.yml's
  `tap` job needs `release` and runs when its new `published` output is
  `true`; release.yml's `tap` job follows `goreleaser` for a tag without
  `-` (its `on-main` job lets only `vX.Y.Z` and `vX.Y.Z-<pre-release>`
  through). Each path publishes only its own tags, so each release is
  written once. One call site was not possible: a release created with
  the `GITHUB_TOKEN` starts no workflow, so tap.yml cannot listen for
  `release: published`. Neither job is in `ci-ok`'s `needs`: they run
  after the merge, and are skipped on pull requests. tap.yml is also
  `workflow_dispatch`, for recovery and for backfilling v0.5.1. Job-level
  `concurrency: homebrew-tap` (it holds when called and when run by
  hand) without cancelling.
- **A deploy key in an environment, not a token or a repository
  secret.** The key can push to the tap and nothing else, and does not
  expire with a person's token. It is the secret
  `HOMEBREW_TAP_DEPLOY_KEY` of the `homebrew-tap` environment, which only
  `main` and `v*` tags may use, so a run for any other branch (a pull
  request's) cannot read it; a repository secret would be readable from
  any branch of this repository. A reusable workflow's job reads its
  environment's secrets directly, so the callers pass no `secrets:`. The
  lode checkout in that job keeps no token (`persist-credentials:
  false`); a step fails early, pointing to releasing.md, if the key is
  missing.
- **Checked on every pull request.** CI's `cross` job runs `make
  brew-formula` after the goreleaser snapshot: `-snapshot` takes the
  version from the archive names (a snapshot version, which a release
  would refuse) and renders `dist/lode.rb`, so renaming an archive or
  dropping a platform fails the pull request, not the tap job after a
  release. `make ci` runs it after `release-dry`; it skips when there is
  no `dist/` and fails when `dist/` has no `checksums.txt` (tap.yml
  downloads that name).
- **Left for a later change**: moving the release trigger off
  `Formula/lode.rb` here and retiring it, and pointing the README's
  Install at the tap once it carries a release (v0.5.1 is backfilled by
  hand with `gh workflow run tap.yml -f tag=v0.5.1` after this merges).

## After v0.5.1 — releases from RELEASE; the in-repo formula retired

The previous change put a prebuilt formula in `aurelius15/homebrew-tap`
and left `Formula/lode.rb` here, which built from source and triggered
releases. The tap now carries v0.5.1 (backfilled by hand; `brew install
aurelius15/tap/lode` and `brew test` checked on a Mac), so this change
moves the release trigger and retires the formula here.

- **The in-repo formula is retired.** It built lode from source on every
  install (about 30 s, with Go as a build dependency); the tap's formula
  installs the release archive in seconds, and its `--HEAD` build is the
  one the old formula had. Two formulae for one program would drift, and
  users would have to choose a tap. `Formula/lode.rb` is deleted; the
  README, releasing.md and SPEC §3 name `aurelius15/tap` only.
- **The release trigger is a `RELEASE` file**: one line, the tag
  (`v0.5.1` now). Merging a PR that changes it releases, as the formula
  bump did. `tools/releasetag` (`make release-tag`; formerly
  `tools/formulatag`, `make formula-tag`) keeps every rule: one stable
  `vMAJOR.MINOR.PATCH`, not below the latest stable tag on `origin`,
  checked in `make ci` and the `cross` job, so a bad bump fails its pull
  request. The file must be the tag and at most a final newline (no
  spaces, carriage return or second line), so release.yml's shell
  comparison with a pushed tag (`"$(cat RELEASE)"`) agrees with the
  tool. The `cross` step's id becomes `release-tag`; the job output
  stays `tag`, which the `release` and `tap` jobs read. Nothing else in
  the release path changes: the `release` job, its re-run rules,
  release.yml (a stable tag must be the one `RELEASE` names; a
  pre-release need not) and the tap jobs.
- **Why a file named `RELEASE`.** The tag has to be in the merged commit,
  so that a reviewed pull request is what releases and CI can check the
  version before the merge. Nothing else here can hold it: `main.version`
  is set by ldflags, goreleaser takes the version from the tag, and the
  tap's formula is written after the release. Not `VERSION`: the
  Makefile's `VERSION` is `git describe` (the build's version, such as
  `0.5.1-3-gabc1234` between releases), and a file of that name holding
  something else would mislead. `RELEASE` names what it holds: the
  release the next merge publishes, or the latest one.
- **`tap_migrations.json`** at the repository root, `{"lode":
  "aurelius15/tap"}`, for users who tapped `aurelius15/lode` (this
  repository as its own tap). The format is Homebrew's (docs, "Migrating
  a formula to a tap": delete the formula in the old tap and add it to
  `tap_migrations.json`; Homebrew's own taps use it): old formula name to
  the new tap, or to `tap/new-name` for a formula also renamed, which
  lode is not. In Homebrew's current code (`brew update`'s reporter),
  when the deleted formula is installed from the old tap, the install
  moves to `aurelius15/tap` if that tap is installed, the tap is added
  first if it is trusted, and otherwise brew prints the commands
  (`brew tap`, `brew trust`, `brew reinstall lode`). Homebrew migrates
  formulae within its own organisation; **between two third-party taps
  this is unverified** (no one has run it on a Mac with the old tap).
  The manual fallback, in the README and releasing.md: `brew uninstall
  lode && brew untap aurelius15/lode && brew install
  aurelius15/tap/lode`. The file stays: it costs nothing while anyone
  may still have the old tap.
- **brewformula's template and golden file are the formula's only
  definition.** Its test comparing the HEAD build, head URL and Go
  dependency with `Formula/lode.rb` went with the file. The rendered
  formula is unchanged, and so is the golden.
- **releasing.md's examples** move from v0.4.0, which is below the latest
  release and would now be refused, to v0.5.2 (and v0.6.0-rc.1 for a
  pre-release).
- **On merge**, `RELEASE` names v0.5.1, which is released: the `release`
  job finds the tag and its release and publishes nothing; the tap is
  untouched.
- **CodeQL drops Ruby.** Default setup had picked Ruby up from the
  formula. Without it the repository has no Ruby code (the brewformula
  golden file is `*.golden`), and CodeQL's Ruby analysis fails with
  "could not process any code written in Ruby". The owner removes Ruby
  from the default setup's languages, leaving GitHub Actions and Go
  ([releasing.md](releasing.md#repository-settings)). It is not part of
  `ci-ok`, so it holds up neither merges nor releases.
- **Supersedes**: *After v0.3.1 — releases from the formula bump*, for
  where the version comes from (its mechanism stands, with `RELEASE` in
  place of the formula's `tag:`); the source-formula parts of *M8*
  (*Private repository; source formula in this repository*, with the
  release bumping the formula's `tag:` and `release.yml` refusing a tag
  the formula does not name) and of *After v0.2.0 — public repository*
  (*Homebrew: the same source formula, over HTTPS*); and, in *After
  v0.5.1 — prebuilt Homebrew formula in aurelius15/homebrew-tap*, "the
  source formula here stays, and so does its release trigger", the test
  comparing the HEAD build with `Formula/lode.rb`, and *Left for a later
  change* (this is that change).

## After v0.5.1 — copying an export to the clipboard

The Query result and the Kafka Messages export could only write a file.
This change lets the same dialog copy the export to the clipboard.

- **`ctrl+y` in the export dialog, not a new key on the result.** The
  dialog already holds the choice that matters, the format (`tab`); the
  clipboard is a second destination for the same export, so it is a
  second way to confirm the dialog: `enter` writes the file, `ctrl+y`
  copies, `esc` cancels. A separate key on the grid (`Y`, say) would need
  its own format choice or a hidden "last format", and `E` already takes
  the capital of `e`. `y` is lode's copy key everywhere, but the dialog's
  path input takes plain letters as text, so the copy is `ctrl+y`; the
  path input does not bind it (bubbles textinput has no kill ring). The
  dialog's key hints show it (`tab format · enter export · ctrl+y copy ·
  esc cancel`), and the help overlays list `e then ctrl+y`.
- **The dialog component gains an alternate confirm** (`confirm.Options.Alt`,
  result `AltConfirmed`) rather than a clipboard flag: the dialog stays
  ignorant of what the action is. It works with an empty input, since the
  path is not used, and its hint sits between the confirming key and the
  cancel key.
- **Same text as the file.** The clipboard gets exactly what the file
  would hold (the same writers, into a string), so CSV headers, NULL
  handling and the JSON shapes need no second description. The format is
  remembered as for a file export, so `e` starts there next time.
- **No size limit of its own.** The rows are already capped by
  `query_row_limit` (default 1,000) and the messages by `kafka_buffer`
  (default 5,000). `pbcopy` takes any size; OSC 52 limits depend on the
  terminal (and tmux), and a terminal that drops a long sequence does so
  silently, so lode cannot report it. The status message names what was
  copied (`copied 120 rows as CSV`, `copied 4 messages as JSON lines`),
  not the size, and a failed copy says `copy failed: …` as `y` does.
- **The text is built off the update loop**: the dialog's command renders
  it and hands it to the app as a `workspace.CopyMsg`, whose new `Done`
  field carries the status message (empty keeps `y`'s `copied "…"`).

## After v0.6.0 — the tap job's deploy key when called

v0.6.0 was the first release through ci.yml's `tap` job, which calls
tap.yml as a reusable workflow. The job ran in the `homebrew-tap`
environment (its deployment rules let `main` through) and stopped at
its first step: `secrets.HOMEBREW_TAP_DEPLOY_KEY` was empty, although
the environment holds the secret. Run by hand (`workflow_dispatch`, as
for the v0.5.1 backfill and then for v0.6.0) the same job reads it.

- **The callers pass `secrets: inherit`** (ci.yml's and release.yml's
  `tap` jobs). *After v0.5.1 — prebuilt Homebrew formula* said a reusable
  workflow's job reads its environment's secrets directly, so the callers
  pass no `secrets:`; that was not so here: a called workflow's
  `secrets` context held nothing the caller did not pass, environment
  secrets included. A named mapping (`secrets: HOMEBREW_TAP_DEPLOY_KEY:
  …`) cannot fix it, because the calling job has no environment and so
  no such secret to pass; `inherit` lets the called job's environment
  supply it.
- **What `inherit` exposes.** Every secret the calling workflow can read
  goes to tap.yml, which is this repository's own workflow at the same
  ref, reviewed like ci.yml. The deploy key stays an environment secret,
  so only `main` and `v*` runs get it; nothing becomes readable from a
  pull request.
- **Not checked before the next release.** The tap job runs only after a
  release is published, so this is confirmed by v0.6.1 or v0.7.0. If it
  fails again, the release is out and the documented recovery holds:
  `gh workflow run tap.yml --repo aurelius15/lode -f tag=vX.Y.Z`.
- **Supersedes**, in *After v0.5.1 — prebuilt Homebrew formula in
  aurelius15/homebrew-tap*, "A reusable workflow's job reads its
  environment's secrets directly, so the callers pass no `secrets:`".

## After v0.6.0 — serving connections to coding agents (MCP, read-only)

Issue #53. `lode mcp [name...]` runs a Model Context Protocol server on
stdin / stdout so a coding agent (Claude Code, `claude mcp add --scope
user lode -- lode mcp`) can read schemas, rows, keys and messages
through lode's connections without seeing a credential. SPEC §5 and §7.4
say what it does; this records why.

- **MCP rather than JSON subcommands** (`lode query <name> --json`). A
  long-running server resolves each secret once (a `keychain:` or
  `cmd: op read …` prompt per connection, not per call), keeps
  connection pools, takes SQL as a JSON argument instead of a shell-quoted
  one, and lets the client allow tools one by one
  (`mcp__lode__sql_query`) instead of `Bash(lode:*)`. A JSON CLI can
  come later for scripts; nothing here blocks it.
- **Dependency: `github.com/modelcontextprotocol/go-sdk`** (v1.9.1, the
  latest when added), the official Go SDK, over the community
  `mark3labs/mcp-go`. Pure Go, so `CGO_ENABLED=0` holds. It brings
  `google/jsonschema-go` (tool schemas from the input / output structs),
  `segmentio/encoding`, `yosida95/uritemplate`, `golang.org/x/oauth2` and
  `golang.org/x/time`; oauth2 is linked though stdio never uses it,
  because the `mcp` package imports its auth helpers. The typed
  `mcp.AddTool` derives each tool's input and output schema from Go
  structs, validates arguments and output, and turns a handler error into
  an `isError` result the agent reads.
- **Always read-only, whatever `readonly:` says.** Phase 1 opens every
  backend with `readonly: true`, so the existing guards (§7.1) apply with
  no new safety code, and registers no write tool. A connection the user
  made writable for the TUI is still read-only for an agent: writes
  through an agent need their own opt-in (`--allow-writes`, never on
  prod), left for a later issue. `sql_query` also refuses what `MayWrite`
  flags before sending it: the read-only session would refuse most of
  it, but not built-ins with side effects (`nextval`,
  `pg_advisory_lock`), and the refusal explains itself.
- **Prod only when named.** With no names the server skips `env: prod`
  connections: everything an agent reads goes to its model provider, and
  prod data should go there only on purpose. Naming the connection in
  the client's command (`lode mcp orders-prod`) is that purpose; no new
  config key was needed. Invalid connections are listed with their
  problems so the agent can tell the user why one is missing.
- **The tool set.** No `sql_preview_rows` (`sql_query` with `LIMIT`
  covers it) and no SQL activity / info tools (an agent can query
  `pg_stat_activity` or `SHOW STATUS`). Redis `INFO` is flagged
  `@dangerous` and `SLOWLOG` / `CLIENT LIST` `admin`, so the console
  policy refuses them on read-only connections; `redis_info` and
  `redis_slowlog` are lode's own fixed reads, as the Info and Activity
  tabs are. Big keys (a long walk of the keyspace), client and latency
  listings, Kafka's offset-reset dry run (a step towards a write) and
  produce are left out.
- **Limits.** Claude Code's MCP docs (checked December 2026): a tool
  result over 10,000 tokens shows a warning; one over
  `MAX_MCP_OUTPUT_TOKENS` (25,000 by default), or any text result over
  50,000 characters, is saved to a file in the session and replaced in
  the conversation by a reference to it. The model then has to read the
  file, so a result should stay under 50,000 characters. 32 KiB of JSON
  for a result's rows, keys, items, messages or list entries, and 4 KiB
  per value, leave room for the columns and flags; listings stop at
  1,000 entries or the 32 KiB, whichever comes first
  (`TestResultsFitInline`). The SDK sends the result twice
  (`structuredContent` and the same JSON as text), and clients read
  one. The row, key, item and message counts are a sample an agent can
  ask to grow up to a cap.
- **`readOnlyHint`** on every tool is accurate, and Claude Code uses it to
  run read-only calls in parallel; it does not affect permission
  prompts, so users still allow the tools in their own settings.
  `sql_query` has a 30 s timeout because nobody is there to press
  ctrl+c; the cancellation path is the Query tab's (§6.4).
- **Redis: one backend per DB.** `SelectDB` swaps a backend's client, so
  two calls on different DBs at once would race; the server caches a
  backend per connection and DB (`name/db`) and opens it with
  `SelectDB` when the DB is not the URL's. A cluster connection whose
  URL names a DB (a config warning, not an error) uses DB 0, as the TUI
  does; only an explicit `db` other than 0 is refused.
- **Kafka reads** stop at the high watermarks of when they started, the
  Messages tab's bounded read, so a call ends by itself. `newest` alone
  is refused (it reads only future messages); the default start is
  `newest-10`. Messages come back by partition, then offset. A read that
  finds nothing before its 15 s timeout fails rather than returning an
  empty list that looks like an empty topic.
- **Side effects the flags miss.** The console policy refuses by
  `COMMAND` flags, and `PUBLISH` / `SPUBLISH` are flagged `pubsub`, not
  write: on a read-only TUI connection they run (a deliberate console
  action). An agent publishing into live subscribers is not "read", so
  lode mcp refuses them by name, with the read-only script variants
  (`EVAL_RO`, `EVALSHA_RO`, `FCALL_RO`, which may publish) and `SCRIPT`
  (`SCRIPT LOAD` caches a script). Found by the second review of #54.
- **Kafka samples are shared between partitions.** A first version
  returned the first `limit` records to arrive, so `newest-10` on a
  12-partition topic could come from one or two partitions and still
  look like "the newest". Now the read resolves the start (`Resolve`),
  splits the limit evenly over the partitions that have messages (what
  one cannot use goes to the others), and reads exactly those ranges
  (`ConsumeSpec.Offsets` / `Until`): the newest of each for `newest-N`,
  the first after the position otherwise. This also bounds the read to
  `limit` records, so nothing is read and dropped.
- **Nested replies** (`XREAD`, a script returning a set) are trimmed at
  any depth, not only at the top level.
- **Wide rows**: each value of a row gets a share of the result limit
  (between 256 bytes and 4 KiB), so one row of many long values still
  fits; the DDL says `ddl_truncated` when cut.
- **The statement check, tightened** (second review of #54; it also
  serves the TUI's prod confirmation, §7.2). `MayWrite` and
  `ChangesSession` now see a function name that is quoted
  (`"pg_terminate_backend"(1)`, `` `GET_LOCK`(…) ``) or followed by a
  comment before its parenthesis, count Postgres `U&"…"` calls as
  unknown (may write), and treat text with several statements as may
  write. Built-ins that run SQL given as text (`query_to_xml`,
  `ts_stat`, `ts_rewrite`) and every `dblink…` function (its own
  connection is not read-only) count as side effects: the check cannot
  see into the text, and the read-only session does not stop
  `pg_terminate_backend` or a dblink connection. MySQL / MariaDB now
  force `multiStatements` off for every connection, as §6.4 already
  said; a URL turning it on could run `SET SESSION
  transaction_read_only = 0; DELETE …` in one call. **Not covered**:
  the lexer assumes default string handling, so with MySQL
  `NO_BACKSLASH_ESCAPES` / `ANSI_QUOTES` or Postgres
  `standard_conforming_strings = off` a string such as `'a\'` can hide a
  call; user-defined functions stay undetected. The read-only session is
  still the protection against writes.
- **Values.** SQL JSON columns come back as text, not embedded JSON
  (the export's conversion lives in the TUI package, and agents read the
  text fine); RESP3 maps are `[key, value]` pairs, since keys need not be
  strings; a Redis error reply (`WRONGTYPE …`) is a tool error. SQL
  integers beyond ±2^53 (snowflake ids) are text: a client that decodes
  JSON numbers as floats would change their last digits, and an agent
  would then query a wrong id.
- **Backend cache.** Backends open on first use, one lock per key, so a
  keychain prompt for one connection does not hold up calls to another;
  a failed open is not cached, and a call waiting for another's open
  gives up when its own context ends. A backend dropped by a check while
  it was being opened is closed by its opener, and calls that waited for
  it open afresh rather than fail; dropping never waits for an open (a
  keychain prompt) to finish. `check_connection` reads the secrets again
  (`Checker.Check`) and closes the backends of a connection whose secret
  changed, as the TUI resets its workspaces (§4).
- **The debug log** records tool, connection, time and failure, not the
  error text: a server error can quote the statement (`syntax error at or
  near "…"`) or a key, which §8 keeps out of the log.
- **Config** is read once at start; after editing it the client
  reconnects the server (`/mcp` in Claude Code). `cli.Fatal` (was
  `fatal`) is exported so `main` refuses an unusable file before serving.

## After v0.7.0 — coding agents get only opted-in connections (`mcp: true`)

`lode mcp` now serves only the connections whose config says `mcp: true`
(default `false`). SPEC §4, §5 and §7.4 say what it does; this records
why. It replaces the v0.7.0 rule "every connection except `env: prod`
ones, prod when named" (section "serving connections to coding agents"
above).

- **A config key rather than names.** Under the v0.7.0 rule, keeping a
  non-prod connection from an agent meant naming every other connection
  in the client's command, which goes stale as connections are added.
  The key lives with the connection, so the config alone says what an
  agent can reach, and the names in the command only pick a subset.
- **Opt-in, not opt-out.** A first version had `mcp:` default to `true`,
  with `false` hiding a connection. Opt-in won on the cost of a mistake:
  a connection forgotten without `mcp: true` costs the user one line
  when the agent cannot see it; one forgotten without `mcp: false` sends
  its rows to the agent's model provider, which cannot be undone. With
  opt-in, a connection added later (by hand or with the picker's `a`
  form, which does not ask) never reaches an agent by default, and a
  stage copy with customer data needs no remembering. It also replaces
  two rules (prod excluded, prod when named) with one, so prod needs no
  special case: `mcp: true` on it is as deliberate as naming it was, and
  every connection is read-only over MCP anyway.
- **Naming does not override.** `lode mcp <name>` on a connection
  without the key exits 1 before serving with a message naming the key,
  as an unknown name does: a client command written earlier must not
  widen what the config allows. To an agent such a connection does not
  exist: `list_connections` leaves it out and the tools refuse it as
  unknown.
- **Breaking for v0.7.0 users.** A `lode mcp` that served every non-prod
  connection now serves none until the config marks some, and a
  `lode mcp orders-prod` exits 1 until `orders-prod` has `mcp: true`. The
  server says so: a warning on stderr (which MCP clients log) when no
  connection is marked, `list_connections` returns a `note` telling the
  agent how the user opts a connection in, and the instructions say only
  opted-in connections are listed. The release notes need to say it.
- **A bad value is a warning.** `mcp: yes` and `mcp: on` are strings in
  YAML 1.2 (goccy/go-yaml), not booleans. Anything but `true` or `false`,
  an empty `mcp:` included, serves nothing and is reported as a warning,
  not an error: it fails closed, so unlike `env: production` it cannot
  drop a safety default, and the TUI keeps opening the connection. The
  key is read from the raw entry before the rest is decoded, so it holds
  when another key fails to decode (`readonly: maybe`: the connection is
  then listed invalid, as invalid connections are) and when it comes
  from a merge key.
- **Duplicate names.** The loader renames only valid duplicates
  (`name#n`); an invalid one keeps the name. `Config.ServedOverMCP`
  serves only the entry a name resolves to (and `lode ls` asks it too),
  and the server lists an entry's problems by its position
  (`Problem.Index`, `Config.ProblemsOf`), not its name or line (lines
  are 0 when `connections:` is an alias, and shared in flow style). So
  an entry with `mcp: true` cannot stand in for, or carry the problems
  of, another of the same name, and a renamed `name#n` keeps its own.
- **`lode ls` shows it** in an `MCP` column, so what an agent can reach
  can be checked without starting a server. The picker does not show it
  and the TUI ignores it: a change of `mcp:` alone does not reset an
  open workspace on reload (`sameConn`).
- **Merge-key order** (found by the review): goccy/go-yaml let a merge
  key written after an entry's own keys override them, so `mcp: false`
  then `<<: *with-mcp-true` served the connection, and an explicit
  `env: prod` lost its read-only default the same way. Fixed in the
  loader: see *YAML merge keys as YAML defines them* below.

## After v0.7.0 — suggestions for unknown config keys

- **Optimal string alignment, not plain Levenshtein.** Two neighbouring
  characters swapped is one edit, not two, because that is the typo a
  misspelled key usually is: `passowrd` and `timeot` are each one edit
  from the key meant, and `tsl`, `evn` and `ulr` name `tls`, `env` and
  `url`. It is the same loop as Levenshtein with one extra comparison
  against the row before last, so it needs no dependency (SPEC §3).
- **At most one edit for keys of up to four characters, two for longer
  ones.** A fixed budget keeps short keys honest: with two edits `pass`
  would name `sasl`, which is not what someone who wrote `pass` meant.
  The budget is taken from the key in the file, not the candidate, so the
  same unknown key is judged the same way against every list.
- **Compared in lower case**, so `PASSWORD`, `TIMEOUT`, `URL`, `TLS` and
  `ENV` are read as the keys they plainly are. The suggestion printed is
  the known key's own spelling, which is lower case throughout.
- **Ties keep the first key in the list.** The lists are written in a
  fixed order, so the warning for a given key never changes between runs.
- **A candidate whose length differs by more than the budget is skipped
  without measuring.** The difference alone already costs that many
  edits, so the result is unchanged and the check stays cheap no matter
  how long the unknown key is.
- **Only key names are printed, never values**, so a hint cannot leak a
  secret; `TestProblemsNeverContainSecrets` keeps guarding that.

## After v0.7.0 — YAML merge keys as YAML defines them

The config loader decodes merge keys (`<<`) by the YAML merge key type
(https://yaml.org/type/merge.html): an entry's own keys win over merged
ones wherever `<<:` stands, and in `<<: [*a, *b]` the earlier mapping
wins. SPEC §4 says so; this records why and how.

- **The bug.** goccy/go-yaml (v1.19.2, the latest) applies a mapping's
  entries in order and lets the last write win. With `<<: *dev` written
  after `env: prod`, the entry became a dev one, and with it lost the
  prod read-only default (§7.1); `readonly: true` and `mcp: false`
  could be overridden the same way. In a merge list the later mapping
  won. Putting `<<:` first avoided it, but nothing told the user, and
  YAML allows any order.
- **Fix the decoding, not reject the order.** An error for `<<:` after
  an entry's own keys would have been simpler, but it refuses valid YAML
  (and makes the connection unusable) for a style other tools read
  correctly.
- **lode decodes the tree itself** (`decodeYAML`,
  `internal/config/merge.go`). The library parses the file; a small
  decoder then walks mappings, lists, anchors, aliases and merges, and
  decodes scalars as the library's decoder does: plain scalars by the
  same rules, and scalar tags such as `!!str` and `!!binary` by the same
  conversions (`convertTag`), applied to the value decoded here, so a
  tag on an alias works. It makes the values the library makes
  (`map[string]any`, `[]any`, its scalar types, its key strings):
  `TestDecodeMatchesLibrary` compares the two wherever the library
  follows YAML. An alias gives
  the value its anchor decoded to, shared, so each node is decoded once
  and the work is linear (goccy decodes a merged mapping again at every
  merge, which is exponential in a chain of merges;
  `TestMergeKeysLinear`). A merged value is shared with its anchor too,
  so the loader must only read the decoded maps (it does).
- **Why not keep the library's decoder.** Two versions did, and both ran
  into its alias handling. Reordering the merges in the syntax tree
  before decoding broke aliases to anchors the merge's siblings define
  (`x: &v 1` then `<<: {k: *v}`). Renaming merge keys so the library
  decoded them as ordinary keys sent merges through its alias path,
  which, inside an anchored node, decodes an alias to an anchor defined
  in that node as null: an anchored template holder
  (`x-templates: &t {pg: &pg {…}, pg-prod: {<<: *pg, env: prod}}`) or
  an anchored `connections: &all` list then failed to load. The
  library's merges resolve through another path that does not have that
  bug, which is why these files loaded before.
- **What else changes**, all at the edges:
  - Inside an anchored node, an alias to an anchor that node defines
    gives the anchor's value; the library gave null (`TestAnchoredTemplates`).
  - An alias names the anchor defined last *before* it, as YAML defines
    it; the library used the anchor's last definition in the file for
    merges, so `d: &d {env: dev}`, `c: {<<: *d}`, `e: &d {env: prod}`
    gave `c` env prod.
  - A tag and an anchor name the same node in either order: with
    `a: !!str &v 5`, `*v` is `"5"`; the library gave the untagged 5.
  - A `!!map` tag on the file's mapping is accepted; the library refused
    it ("tag was used where mapping is expected"). So are a few tagged
    anchors it refused (`<<: &m !!map {…}`; `!!null &v x`, then `*v`).
  - Two top-level keys that are the same string only once decoded (an
    alias key and the key it names, `~` and `null`) keep the last value;
    the library reported a duplicate key there (only at the top level).
  - A file starting with a `%YAML` or `%TAG` directive gives its
    connections their lines; they were 0 (the loader looked them up in
    the directive).
  - Only the document the loader uses (the first with content, as
    `yaml.Unmarshal` picks it) is decoded. A later document is still
    parsed, so a syntax error in it fails the load, but an alias it
    cannot resolve no longer does: lode never reads that document.
  - A `<<:` whose value is not a mapping or a list of them reports
    "the value of << must be a mapping or a list of mappings" at the
    merge key, instead of the library's type error at the value. A
    null key at the top level reads as `null` in an unknown-key warning
    (it was empty).
- **No new dependency**, and no change to goccy/go-yaml: a fix upstream
  would be better, and this decoder can go when the library merges by
  the spec, resolves aliases inside anchored nodes and gives an anchor
  written after a tag the tagged value (`TestMergeKeys`,
  `TestMergeKeysAnchors`, `TestAnchoredTemplates` and
  `TestMergeKeyCannotDropProd` then pass on plain `yaml.Unmarshal`).

## After v0.8.0 — query plans for coding agents (`sql_explain`)

`lode mcp` has an 18th tool, `sql_explain`: the plan of one query, and
with `analyze: true` the plan with actual rows and times. SPEC §7.4 says
what it does; this records why. The TUI is unchanged.

- **A tool rather than `EXPLAIN` through `sql_query`.** `sql_query`
  already ran `EXPLAIN …` as a read. The tool adds three things: it
  knows each engine's syntax, so an agent asks the same way everywhere;
  it names the format of what comes back; and it returns the plan whole.
  `sql_query` cuts each cell at 4 KiB, and MySQL's tree or a JSON plan is
  a single cell, so all but small plans came back cut. A plan gets the
  result limit instead: 32 KiB of lines, each line cut at 4 KiB like a
  value.
- **The format people read.** Postgres text, MySQL tree, MariaDB JSON
  (MariaDB has no tree format). Text and tree are what the engines' docs
  and most writing about plans use, and they are much smaller than JSON.
  There is no `format` argument; one can be added if agents need JSON.
- **Lines, not one string.** `plan` is a list of lines, so the result
  limit cuts between lines and counts their JSON size, escapes included,
  the way it counts rows. Postgres prints a row per line; MySQL and
  MariaDB one value holding every line, which is split. At most 10,922
  rows are read (32 KiB / 3, the JSON size of an empty line with its
  comma): more lines never fit, and a plan of a table with thousands of
  partitions is not read in full only to be cut.
- **Reads only, as in `sql_query`.** The statement must be one query
  starting with `SELECT`, `WITH`, `VALUES` or `TABLE`, since lode puts
  the `EXPLAIN` in front of it, and then pass `MayWrite`, with or
  without `analyze`. The shape is checked first because its errors say
  more: `delete …` or `select 1; select 2` is "only one SELECT, WITH,
  VALUES or TABLE statement can be explained", not "may write", and an
  `EXPLAIN`, `DESCRIBE` or `DESC` (on MariaDB also `ANALYZE`) points to
  `analyze` and to `sql_describe_table`. Both checks must pass, so the
  order changes only the message. A plain `EXPLAIN` of a write would not
  run it, but explaining writes is left for later: one rule for both
  tools is simpler to trust, and an agent can explain the `SELECT` that
  finds the rows a write would touch.
- **`VALUES` and `WITH` on every engine.** MySQL's grammar (8.0.21,
  8.4) makes a table value constructor a `select_stmt`, which `EXPLAIN`
  takes, and MariaDB's (11.4) `explainable_command` takes `select`, which
  includes `WITH` and `VALUES`; the integration tests run both, and
  `TABLE`, with and without `analyze`.
- **No `TABLE` on MariaDB.** MariaDB has no `TABLE` statement, and
  `ANALYZE` followed by `TABLE` reads like `ANALYZE TABLE`, which
  updates statistics. Whatever MariaDB's grammar makes of `ANALYZE
  FORMAT=JSON TABLE t`, lode never sends it.
- **`analyze` runs the query to the end.** It has the same refusal, the
  read-only session (applied again before the statement, §7.1) and the
  30 s timeout with a server-side cancel as `sql_query`. Unlike
  `sql_query`, which stops at its row limit, `EXPLAIN ANALYZE` reads
  everything the query reads; the tool description says so, and the
  timeout bounds the load. Postgres adds `BUFFERS` (pages hit and read),
  which tells a cold read from a slow plan. Prod connections get no
  special case: every connection is read-only over MCP and served only
  with `mcp: true`.
- **Shared row locks are not refused** (found by the review, and true of
  `sql_query` before it). `MayWrite` flags `FOR UPDATE` and `LOCK IN
  SHARE MODE` but not `FOR SHARE` or `FOR KEY SHARE`, so such a query
  passes; with `analyze` it runs to the end, at most 30 s. Flagging them
  changes `MayWrite`, and with it the TUI's prod confirmation and the
  Query tab's row-limit stop, so it is left for its own pull request.
- **MySQL versions.** `FORMAT=TREE` needs MySQL 8.0.16, and `EXPLAIN
  ANALYZE FORMAT=TREE` 8.0.21. The grammars of 8.0.18, 8.0.21 and 8.4
  were read for this: 8.0.18–8.0.20 take no format after `ANALYZE`. The
  format is named rather than left to the default because the default
  can be JSON (8.4 takes it from the `explain_format` variable). Older
  8.0 releases, all out of support, get the server's syntax error; SPEC
  §9's MySQL 8.0+ holds for everything else.
- **Built in `sqldb`, run through `Query`.** `sqldb.Explain` builds the
  statement from per-engine prefixes in the dialect files (SPEC §12) and
  `sqldb.PlanFormat` names the format, so the backend interfaces do not
  change. Running it through `Query` applies the read-only setting again
  and cancels on the server. `Explain` does not check `MayWrite`; its
  callers do, so a later TUI key could explain writes on a writable
  connection.

## After v0.8.0 — filtering Kafka messages by their headers

The Messages tab's `/` filter matched only the key and the value, and
`kafka_read_messages` had no filter, so neither found the messages of
one trace (a `trace-id` header) without reading them all. SPEC §6.6 and
§7.4 say what the filter does now; this records why.

- **One filter, in the backend.** `kafka.Filter` (`ParseFilter`,
  `Match`) replaces the Messages tab's own matcher and serves
  `kafka_read_messages` too, as the Redis console policy and `MayWrite`
  serve both the TUI and lode mcp: an agent and a person get the same
  answer for the same text.
- **A header reads as `key=value`**, the syntax the produce form takes.
  One text then covers the usual searches: `trace-id=9f2c` (that
  header), `trace-id` (every message carrying it) and `9f2c` (the value
  wherever it is). The key, the value and each header are matched one at
  a time, so a substring never spans two headers and `re:^…$` anchors to
  one header. No `h:` or `key:` prefix to choose what is searched: a
  value that happens to contain the text matches too, which a filter
  that narrows a buffer can live with, and `key=value` text rarely
  appears in a JSON value.
- **A filtered `kafka_read_messages` searches the range** rather than
  filtering the `limit` messages an unfiltered read would return, which
  would make the filter useless past a handful of messages. It reads
  each partition from the start position to the high watermark of when
  it started (`newest-N`: the last N), bounded by the same 15 s. The
  default start stays `newest-10`, so a search with no start covers
  little; the argument's description tells the agent to pair the filter
  with a start such as `time:-1h`.
- **Matches are shared between partitions, as messages are.** The fix
  that made unfiltered reads share the limit (after v0.6.0) applies to
  matches too: a broad filter must not return the first `limit` matches
  of whichever partition the broker answered first. Each partition keeps
  only the matches it could return (the first or, for `newest-N`, the
  last `limit`, at most one result's size), so memory stays bounded,
  and the limit is shared by their match counts with the same `share`.
  A search for the first matches stops as soon as every partition still
  being read has more matches than its share: reading on could not
  change the result, so a broad filter on a big topic ends at once
  instead of scanning for 15 s. "More than", not "at least": a
  partition that has exactly its share (a single partition with exactly
  `limit` matches) reads one more, so `truncated` says whether matches
  were left out, as an unfiltered read's does (found by the review).
  The check runs only once every partition still being read has a
  match, since one without cannot be settled; on a topic of a thousand
  partitions it ran on every match and made the search CPU-bound. A
  `newest-N` search reads its whole window, which N bounds.
- **A partition counts as read to its end** when its record at the high
  watermark minus one arrives. On a transactional topic that offset is
  usually a commit marker, which the consumer reads but never passes
  on, so such a partition never counts as done and a broad search
  there runs on to the end of the range or the 15 s. The result is
  still right; only the early stop is lost. Fixing it needs the
  consumer to report where each partition ended, left until it matters.
- **`scanned` and timeouts.** A filtered result says how many messages
  it checked, so "no match in 30 messages" does not read like "no
  match". A search that runs out of time after reading something
  returns its matches with `truncated` instead of failing: unlike an
  unfiltered read, finding nothing in 15 s is a real answer there. One
  that read nothing fails as before.
- **Not done:** no header column in the Messages list (the side panel
  and the message view show them), and no server-side filtering (Kafka
  has none; every message in the range crosses the network either way).

## After v0.8.0 — jq over Kafka messages for coding agents

`kafka_read_messages` takes a jq program (`jq`) and a jq expression to
count by (`count_by`), so an agent can do over MCP what
`kcat -C … | jq` does in a shell: keep the messages that matter,
reshape them or count them before anything reaches its context. It
builds on the filter and the range search of the section above: `jq`
and `count_by` run on the same range, after the filter. SPEC §7.4 says
what they do; this records why.

- **Why on lode's side.** A result holds 32 KiB, so an agent sees a few
  dozen messages a call; finding seven FAILED orders among a million took
  paging, or kcat and jq in a shell, outside lode's opt-in, read-only
  and secret handling. Done in lode, the messages that do not match never
  reach the model provider either.
- **`jq`, beside `filter`.** `filter` is the Messages tab's `/` filter
  and stays that. The jq program is one argument doing what `| jq -c`
  does: `select(…)` drops a message, and the outputs replace key, value
  and headers in the result (`output`), so a projection fits many more
  messages into one result. A message matches when the program has an
  output, so the limit is shared between partitions by matches and the
  search stops early exactly as with `filter`. No separate scan limit:
  `start` sets the range, the read timeout bounds it, and `scanned`
  says how much was read.
- **The input** is the message as the tool returns it, uncut, with the
  value parsed when it is one JSON value in UTF-8 (numbers kept exact, as
  `json.Number`), so `.value.status` works on JSON messages and a big id
  compares exactly; a key, value or header that is not UTF-8 is base64
  with `*_encoding`, as in results, also when it would otherwise be JSON
  (`json.Valid` accepts Latin-1 inside strings, and decoding would turn
  it into U+FFFD; found by the review). The key stays text (a numeric key is
  not turned into a number); headers stay a list of `{key, value}`, as
  names may repeat, and `from_entries` reads them by name.
- **`count_by`** runs on each message that matches, or on each output of
  `jq`, and returns how often each value came, most frequent first, ties
  by their JSON, instead of messages; `limit` is the number of values,
  so the default answers "the top 20". An expression may give several
  values (`.value.items[].sku`). It reads the whole range (no early
  stop: every message counts). Values are told apart by their whole JSON,
  so two long values sharing their first 4 KiB stay two (the first
  version grouped by the cut text; found by the review); a value is shown
  cut past 4 KiB, which makes the result `truncated`. A counter keeps its
  values as JSON, keyed by the JSON itself up to 64 bytes and by its
  SHA-256 beyond, so 10,000 values cost at most about 40 MB. At most
  10,000 distinct values are counted by value and later ones together in
  `other`; a message whose programs give more than 1,000 values is
  skipped as an error. `counts` is `[]`, not absent, when nothing was
  counted.
- **Errors.** A program that does not compile is a tool error before
  anything is read. One that fails on a message (`.value.x` on a text
  value) skips that message and the result says how many failed
  (`jq_errors`) with the first error (`jq_error`), so the agent can fix
  the program (`.value.x?`) instead of losing the read. `halt` ends a
  message's outputs without an error, as it ends jq.
- **Dependency: `github.com/itchyny/gojq`** (v0.12.20), a pure-Go jq,
  so `CGO_ENABLED=0` holds. It brings `itchyny/timefmt-go`, and its
  `go.mod` raises the indirect `mattn/go-isatty` (0.0.20 → 0.0.24) and
  `mattn/go-runewidth` (0.0.27 → 0.0.31; the goldens are unchanged).
  v0.12.19 would have raised neither, but v0.12.20 fixes a panic when
  iterating on after an invalid path error and a long recurrence in
  `jn` / `yn`, which matter in a server that runs programs it is sent.
- **A program sees only its message.** gojq as a library gives `$ENV`
  and `env` an empty object unless a loader is passed, and lode passes
  none (`env:` passwords live in lode's environment); `input`, `inputs`,
  `debug`, `stderr`, `input_filename` and modules do not compile;
  regular expressions are Go's, linear in time. A program runs under the
  read's context, checked between gojq's steps, so `range(1e15)` or
  endless recursion ends with the read's 15 s, and the read returns what
  it found. A panic in gojq becomes that message's error: the SDK does
  not recover a handler's panic, which would end `lode mcp`. lode walks
  outputs recursively, so one nested deeper than 10,000 levels (as deep
  as encoding/json reads) is that message's error, not a stack overflow.
- **Not bounded: one huge step.** The context is checked between steps,
  not inside one, and Go cannot recover from running out of memory or
  stack. So a single step that needs more than the machine has ends
  `lode mcp`, as it would end jq in a shell: `[] | .[5e8] = 1` (an 8 GB
  array), `"x" * 2e9`, `tojson` or `==` on a value nested millions deep
  (built in a loop that keeps each step small), or big-integer
  arithmetic whose last step outlives the deadline (found by the
  review). Nothing in the process can bound gojq's built-ins; running
  each read's programs in a child process (re-executing lode, with a
  memory cap, killed at the deadline) would, at the cost of a pipe round
  trip per message and process management. Not done here: such a
  program is contrived rather than a slip, it comes from the user's own
  agent on the user's own machine, and what it costs is availability,
  not data or secrets: the tools fail until the client starts `lode mcp`
  again (`/mcp` in Claude Code). SPEC §7.4 says so. Worth doing if
  agents are ever sent programs they did not write.
- **Outputs are values.** Integers beyond ±2^53, NaN, ±Inf and numbers
  no float64 holds (`1e400` in a message) come back as text, as SQL
  values do, so a client that decodes JSON numbers as floats cannot
  change an id or fail on the result. An output whose JSON is over 4 KiB
  comes back as that JSON, cut, as a string, so the result stays valid
  JSON, and a message's outputs stop at a result's size (commas
  counted); both say `truncated`.

## After v0.9.0 — cluster slot ranges checked before use

- **A slot range outside 0..16383, or one that ends before it starts, is
  dropped.** Redis Cluster has 16384 hash slots, so such a range names
  no slot of the cluster; the node and its other ranges stay. Both
  topology readers (CLUSTER SHARDS and CLUSTER NODES) share the one
  check, so they agree on what a server's reply means.
- **Checked before narrowing to `int`.** The slot numbers arrive as
  64-bit integers; bounding them first means no conversion can wrap on
  a platform where `int` is 32 bits (CodeQL's
  `go/incorrect-integer-conversion`). Releases are 64-bit only, so this
  changes nothing a release did with a well-behaved server.

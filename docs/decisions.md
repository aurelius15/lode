# Decisions

Choices made where SPEC.md is silent or where the implementation deviates
from it. Newest milestone last.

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
- **Milestones merge autonomously** once `ci-ok` is green, with a merge
  commit so each milestone's `M<n>:` commits stay visible on `main`.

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
  partitioned parents, never analysed tables on Postgres 14+; Postgres 13
  reports 0). MySQL 8 caches `TABLE_ROWS` (`information_schema_stats_expiry`),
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
  partition bounds, sequence ownership — use `pg_dump` for those.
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
  driver cancels by closing the connection; a server-side `KILL QUERY`
  arrives with M3's cancel.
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

# lode — terminal UI for MySQL, MariaDB, Postgres, Redis and Kafka

This is the specification of lode **as it is built**. It says what lode
does and the rules it must keep; it is the reference for changing it. A
pull request that changes behaviour updates this file in the same pull
request (§12).

- Why something is the way it is, and detail too fine for this file:
  [docs/decisions.md](docs/decisions.md). Section numbers there
  ("SPEC §6.5") refer to this file.
- How to build, test and ship: [docs/development.md](docs/development.md),
  [docs/releasing.md](docs/releasing.md).
- How v1 was planned and built (the original milestones and their
  briefs): §10 and [docs/history/](docs/history/).

Screens below are sketches. The exact renders are the golden files in
`internal/tui/testdata/`; where a sketch and a golden disagree, the golden
is right.

## 1. Summary

A single-binary terminal dashboard (macOS first, Linux second) for day-to-day work with **MySQL, MariaDB, PostgreSQL, Redis (and Valkey) and Apache Kafka**.
Visual and interaction reference: [witr](https://github.com/pranshuparmar/witr) — tabs, a filterable list with a side detail panel, live auto-refresh, mouse support, adaptive light/dark theme, plus a plain CLI mode.

The key idea: **pick a connection first, then get a workspace built for that connection type.** SQL databases, Redis and Kafka clusters each have their own tabs, actions and side panels.

`usql`, `redis-cli` and `kcat` are not dependencies. If they are installed, lode offers them as escape hatches: it hands the terminal to them on the current connection and resumes when they exit (§6.7).

## 2. Scope

**In scope**
- One YAML config listing every database, Redis and Kafka connection; connections can also be added from the picker with a form.
- Connection picker home screen → type-specific workspace with four tabs.
- SQL: browse schemas, preview data (ordered by any column), run queries, view results, export CSV / JSON lines / JSON to a file or the clipboard, watch and cancel running sessions, server info.
- Redis: browse keys safely (SCAN, never KEYS), inspect values of every type, run commands in a console with pub/sub, watch clients, slowlog, latency, memory and big keys.
- Kafka: browse topics and partitions, read messages (from newest / oldest / offset / timestamp, live tail) without a consumer group, produce, watch consumer-group lag, reset offsets safely, brokers.
- Safe by default with production: read-only mode, environment colouring, confirmations, secrets never stored, shown or passed in argv.
- Fast: the picker is usable at once; every network call is async with a spinner and a timeout.
- Coding agents: `lode mcp` serves the connections marked `mcp: true` to an MCP client such as Claude Code, read-only (§7.4).

**Not supported yet** — the design must not block adding them later
- Inline editing of table rows, migrations, ER diagrams.
- SSH tunnels / bastions.
- Schema Registry, Avro / Protobuf decoding.
- Redis Sentinel and ElastiCache IAM auth; editing Redis values in a form (use the Console).
- Kafka TLS options beyond the system roots (CA file, client certificates, skip-verify); producing tombstones.
- Other backends (MongoDB, ClickHouse…) — backends are pluggable by `type`.
- Running multi-statement scripts with per-statement result tabs; transactions or locks that span several Query runs (§6.4).
- Ordering the Data view by several columns; sorting a Query result.
- Writes over MCP (`lode mcp` is read-only whatever the config says), MCP resources and prompts, MCP over HTTP.

## 3. Tech stack

| Concern | Choice |
|---|---|
| Language | Go (version in `go.mod`), `CGO_ENABLED=0` |
| TUI | `charmbracelet/bubbletea` v1.3.x + `bubbles` + `lipgloss` (same as witr); `charmbracelet/x/ansi` and `x/term` from the same tree |
| MySQL / MariaDB | `github.com/go-sql-driver/mysql` |
| PostgreSQL | `github.com/jackc/pgx/v5` (through `pgx/v5/stdlib`, so all engines share `database/sql`) |
| Redis / Valkey | `github.com/redis/go-redis/v9` (`UniversalClient` for standalone + cluster); `github.com/alicebob/miniredis/v2` for tests |
| Kafka | `github.com/twmb/franz-go` (`kgo`, `kadm`, `kmsg`, `sasl/*`, `pkg/kfake` for tests) |
| MSK IAM credentials | the AWS CLI v2 at run time (`aws configure export-credentials`), not the AWS SDK |
| Config | `github.com/goccy/go-yaml` |
| Clipboard | OSC 52 escape sequence, plus `pbcopy` on macOS |
| Coding agents (MCP) | `github.com/modelcontextprotocol/go-sdk` (the official Go SDK), stdio transport; `github.com/itchyny/gojq` (pure-Go jq) for `kafka_read_messages`' `jq` and `count_by` |
| TUI tests | `github.com/charmbracelet/x/exp/teatest` and `x/exp/golden`; `muesli/termenv` to pin the colour profile |
| Release | goreleaser v2 → darwin / linux × arm64 / amd64 archives + checksums on GitHub releases, published when a pull request that bumps the tag in `RELEASE` merges; after each stable release, a Homebrew formula installing those archives in `aurelius15/homebrew-tap` (rendered by `tools/brewformula`); `lode(1)` generated from the CLI's definitions |

Keep the dependency list minimal; a new dependency needs a reason, recorded in `docs/decisions.md`. Tools (`govulncheck`, `golangci-lint`, `goreleaser`, `vhs`) are not module dependencies.

## 4. Configuration

Path: `--config` flag, else `$LODE_CONFIG`, else `~/.config/lode/config.yaml`.

```yaml
defaults:
  query_row_limit: 1000   # rows a Query result keeps
  timeout: 5s             # connecting and every request (not Query statements)
  refresh: 3s             # Activity / Groups / Brokers auto-refresh
  kafka_buffer: 5000      # messages kept by the Kafka Messages tab (max 100,000)
  redis_scan_limit: 10000 # keys one Redis Keys search loads before asking (max 1,000,000)
  redis_separator: ":"    # groups Redis keys in the tree view (up to 8 characters)

connections:
  - name: orders-prod
    type: postgres                    # postgres | mysql | mariadb | redis | kafka
    url: postgres://app@orders.db.example.com:5432/orders?sslmode=require
    password: keychain:lode/orders-prod
    env: prod                         # local | dev | stage | prod  (colours the header)
    # readonly defaults to true when env: prod; set readonly: false explicitly to allow writes

  - name: billing-dev
    type: mariadb
    url: mariadb://10.0.3.12:3306/billing
    username: env:BILLING_DB_USER     # instead of a user in the URL; a name or a source
    password: env:BILLING_DB_PASSWORD
    env: dev

  - name: local-mysql
    type: mysql
    url: mysql://root@127.0.0.1:3306/app
    password: cmd:op read op://dev/local-mysql/password
    env: local
    mcp: true                         # lode mcp may serve it to coding agents (§7.4); default false

  - name: cache-prod
    type: redis
    url: rediss://default@cache.example.com:6379/0   # rediss:// = TLS
    password: keychain:lode/cache-prod
    mode: cluster                     # standalone (default) | cluster
    env: prod

  - name: redis-local
    type: redis
    url: redis://127.0.0.1:6379/0
    env: local

  - name: events-msk
    type: kafka
    brokers: [b-1.events.example.com:9098]
    tls: true
    sasl:
      mechanism: aws-msk-iam          # none | plain | scram-sha-256 | scram-sha-512 | aws-msk-iam
      region: eu-central-1
      profile: prod                   # AWS profile for MSK IAM
    env: prod

  - name: kafka-local
    type: kafka
    brokers: [localhost:9092]
    env: local
```

`lode config edit` (and `e` on the picker) creates the file from a commented template when it is missing (directory 0700, file 0600). `a` on the picker appends a connection through a form (§6.3).

**Rules**
- **Loading never exits.** Problems are collected with a severity, the connection and the line. An *error* makes the connection invalid: it is listed (marked `!`) but cannot be opened or checked; the others still open. *Warnings* (unknown keys such as `pasword:`, keys the type does not use, plain-text passwords, non-zero DB in cluster mode, SASL `plain` or `aws-msk-iam` without TLS, an `mcp:` that is not `true` or `false`) do not. An unknown key within one edit of a known one (two for keys over four characters) names it (`unknown key "pasword"; did you mean "password"?`); an unrelated key is reported on its own. The home screen shows both; `lode ls` and `lode check` print them to stderr.
- **Names** match `[A-Za-z0-9][A-Za-z0-9._-]*` (they become file names) and are unique: a later duplicate is invalid and listed as `name#<n>`.
- **`env`** is `local`, `dev`, `stage` or `prod`, or absent (neutral header, not read-only). Anything else is an error, so a typo such as `env: production` cannot silently drop the prod read-only default.
- **`mcp`** (default `false`): `true` lets `lode mcp` serve the connection to coding agents (§7.4). Without it a connection never reaches an agent, also when named, `env: prod` ones included. Any other value (`mcp: yes` is a string in YAML 1.2) is a warning and serves nothing.
- SQL connections use URLs with `dburl`-style schemes, the form `usql` accepts: `postgres` / `postgresql` / `pg`, and `mysql` / `mariadb` / `maria` for both MySQL and MariaDB (the flavour comes from `type`).
- **Password sources:** `keychain:<service>/<account>` (`/usr/bin/security find-generic-password -s <service> -a <account> -w`; macOS only), `env:<VAR>`, `cmd:<shell command>` (`/bin/sh -c`, stdout trimmed; a failure reports the exit code and the first line of stderr, never stdout). A plain-text password — in `password:` or in the URL — is allowed but triggers a warning in `lode check` and on the home screen, and is never displayed; a password in both the URL and `password:` is an error.
- Secrets are resolved lazily (on connect) with their own 30 s timeout, since keychain and password-manager CLIs may wait for the user. The TUI caches resolved secrets in memory for the process: workspaces and hand-offs use the cached value, so opening one does not prompt again. A connection check (on start, `c`, `r`, the add form's test) reads the sources again and caches what it reads, so a secret created, fixed or rotated while lode runs takes effect on the next check, and workspaces holding the old value are reset (§6.3). A source that fails on a re-read keeps its cached value for workspaces while the check reports the error. `env:` reads lode's own environment, which does not change while it runs. `lode check` does not cache. Secrets are never logged, never shown in the UI, never placed in process argv (§7.3).
- **User names** take the same sources, or a plain name: `sasl.username` for Kafka; for SQL and Redis an optional `username:` key replaces the user in the URL (setting both is an error). They are resolved on connect with the password but are not secrets: the UI shows the source, and the resolved name may appear in server errors and hand-off arguments. A source that resolves to an empty value is an error.
- Kafka SASL `plain` / `scram-*` use `username` + `password`. `aws-msk-iam` gets credentials from the AWS CLI v2 (`aws configure export-credentials --format process [--profile …]`, cached until two minutes before they expire), so every credential source the CLI supports works; `sasl.region` is passed to it as `AWS_REGION`. Kafka TLS uses the system roots and TLS 1.2+.
- Redis: `redis://` or `rediss://` (TLS) URL; the user in the URL is the ACL user (`default` if omitted); the path is the DB number. `mode: cluster` takes the URL host as the seed node and discovers the rest; DB is always 0 in cluster mode.
- YAML anchors and merge keys work as YAML defines them: an entry's own keys win over merged ones wherever `<<:` stands, so a merge cannot turn an explicit `env: prod` into another env, and in `<<: [*a, *b]` the earlier mapping wins; an alias names the anchor defined last before it, also inside an anchored node (an anchored `x-templates:` holder can merge its own templates). Unknown top-level keys (an `x-common:` anchor holder) are warnings.

## 5. CLI

```
lode                         # home: connection picker
lode <name>                  # open a connection directly
lode <name> --tab groups     # open on a tab: its name or number (1–4)
lode ls                      # list connections (name, type, env, readonly, mcp)
lode check [name...]         # connect + ping each (all by default), in parallel; exit 1 on any failure
lode mcp [name...]           # serve the mcp: true connections to coding agents over MCP on stdin / stdout, read-only (§7.4)
lode config path | edit      # print path / create if missing and open in $VISUAL, $EDITOR or vi
lode version                 # version, commit, build date, Go version, platform (also --version)
lode help                    # usage (also -h, --help)
```

- Flags: `--config <path>`, `--tab <tab>`, `--debug` (log to `~/.local/state/lode/debug.log`, mode 0600, secrets never logged), `--version`, `-h` / `--help`. Flags may appear anywhere. Subcommand names win over connection names.
- Exit status: `0` success; `1` a check failed, a name is unknown or invalid (for `lode mcp`, also one without `mcp: true`), or the config cannot be used; `2` invalid arguments.
- `lode mcp` serves the connections with `mcp: true`: the named ones, or all of them when none is named. An unknown name, the name of a connection without `mcp: true` or an unusable config file exits 1 before serving; with no connection marked it serves none and says so on stderr (§7.4). Stdout carries only the protocol.
- `lode check` prints a row per connection (status, server version, latency; errors on one line), in config order, or in the order named; an unknown name aborts before anything is checked. `lode ls` exits 1 only when the file itself is unusable; its `MCP` column says whether `lode mcp` serves the connection (`mcp: true`).
- The man page `lode(1)` is generated from the same command and flag definitions (`make man`), so it cannot drift from `lode help`.

## 6. UX

### 6.1 Global layout

```
 ● orders-prod  postgres 16.4  PROD   READ-ONLY                       1 Tables  2 Query  3 Activity  4 Info
┌ main list (filterable) ──────────────────────┬ side panel (details of highlighted row) ──────────────────┐
│                                              │                                                           │
└──────────────────────────────────────────────┴───────────────────────────────────────────────────────────┘
 status: last action / error · spinner · elapsed                                       context key hints
```

- Header: status dot, connection name, type and server version, env label and `READ-ONLY` badge; Redis adds `db0` or `cluster`. Header background by env: `prod` red, `stage` amber (black text), `dev` blue, `local` and no env neutral. The home header is always neutral.
- Status bar: the status message on the left, the current view's key hints on the right. In a workspace, when both do not fit, hints other than `? help` are dropped from the end (they are all in `?`) before the message is cut; on the picker the message is cut.
- Side panel takes 40% of the width; it auto-hides below 100 columns; `v` toggles it. Side-panel loads are debounced while the selection moves and cached until `r`.
- Adaptive colours for light and dark terminals; the terminal background is queried before Bubble Tea starts. Target size ≥ 80×24; below 60×10 lode shows "terminal too small".
- Mouse: click a row to select, click a tab to switch, wheel scrolls, click a column header to sort (again reverses).
- Every list supports `/` filter (substring of any column, case-insensitive; `esc` clears) and column sorting (`<` `>` cycle the sort column, `S` toggles direction). Unknown values (`–`) sort last. Exceptions: the Redis Keys `/` sets a server-side MATCH glob (§6.5) and the Kafka Messages filter also takes `re:` regexes (§6.6).
- **Terminal safety:** every server-provided string (names, values, errors, key names) is sanitised before rendering: control characters become `�`, newlines `↵` in single-line cells, invalid UTF-8 `�`. A stored escape sequence cannot redraw the screen.

### 6.2 Global keys

| Key | Action |
|---|---|
| `1`–`4`, `tab` / `shift+tab` | Switch tab |
| `↑↓` / `jk`, `pgup/pgdn`, `g` / `G` | Move |
| `←→` | Move between columns in grids (Data view, Query result) |
| `enter` | Open / drill in |
| `esc` | Back / clear filter / leave editor focus; from a tab's top level, home |
| `/` | Filter current list |
| `<` `>` / `S` | Sort column / direction |
| `v` | Toggle the side panel |
| `r` | Refresh now (on the picker: reload the config and re-check) |
| `y` | Copy highlighted value / name |
| `u` / `k` | Hand off to usql or redis-cli (SQL, Redis) / kcat (Kafka Topics and Messages) (§6.7) |
| `ctrl+o` | Quick-switch connection (fuzzy overlay) |
| `h` | Go to home (connection picker) |
| `?` | Context help overlay (keys for the current view) |
| `ctrl+c` | Cancel the running operation of the visible view; if nothing is running, quit |
| `q` | Quit (when not typing) |

**Focus rule:** when a text input (query editor, console, produce form, filter, dialog) has focus, every key goes to it — `esc` leaves the input — except `ctrl+o` and `ctrl+c`, which stay global.

- On the Kafka Topics and Messages tabs `k` is kcat, so `↑` moves up there.
- **Help overlay** (`?`): the keys of the current view (list, Data view, record view, DDL, wizard step …), the tabs and the general keys. It fits the terminal: sections go side by side when one column is too tall, and the box scrolls (`↑↓`, `pgup/pgdn`, `g` / `G`) when even that does not fit. `?`, `esc` and `q` close it; `ctrl+c` quits from it without cancelling anything.
- **Quick switcher** (`ctrl+o`, from anywhere, also while typing): every valid connection, the most recently shown workspaces first (so `ctrl+o enter` goes back), then the rest in config order, the current one last; open ones say `open`. Typing filters fuzzily on name, then type and env. `↑↓` / `tab` / `ctrl+p` / `ctrl+n` move, `enter` switches, `esc` / `ctrl+o` / `ctrl+c` close it (here `ctrl+c` does not quit). Switching hides the workspace on screen — its loads, refreshes and consumers stop as when going home — and shows the other one with its state.

### 6.3 Home — connection picker

```
 lode                                                       7 connections · 1 config warning
┌ Connections ──────────────────────────────────┬ orders-prod ─────────────────────────────┐
│ / filter                                      │ type      postgres                       │
│ SQL                                           │ host      orders.db.example.com:5432     │
│ ▸ ● orders-prod     postgres   PROD  RO       │ database  orders                         │
│   ● billing-dev     mariadb    DEV            │ user      app                            │
│   ✕ local-mysql     mysql      LOCAL          │ env       prod (read-only)               │
│ REDIS                                         │ status    ● ok  16.4  23 ms              │
│   ● cache-prod      redis ⎈    PROD  RO       │ password  keychain:lode/orders-prod      │
│   ● redis-local     redis      LOCAL          │                                          │
│ KAFKA                                         │                                          │
│   ● events-msk      kafka      PROD  RO       │                                          │
│   ○ kafka-local     kafka      LOCAL          │                                          │
└───────────────────────────────────────────────┴──────────────────────────────────────────┘
 checked 6 · 5 ok · 1 failed                  / filter · a add · c check · r reload · ? help · q quit
```

- Grouped by kind (SQL, REDIS, KAFKA), config order within a group; `⎈` marks Redis cluster mode. Status: `●` reachable, `✕` failed (error in the side panel), `○` not checked, a spinner while checking, `!` invalid.
- Checks (secret, read again rather than from the cache (§5) → connect → ping → a timed second ping for the latency → version) run in the background on start, in parallel, each bounded by `defaults.timeout` (the value lode started with: a changed timeout reaches workspaces on reload, the picker's checks after a restart). A failing version query (e.g. a Redis ACL user without `INFO`) does not fail the check.
- Side panel: connection details, the check result (errors in full), the password and user-name *sources*, the connection's problems and, when present, problems of the file itself.
- Keys: `enter` open, `c` re-check the highlighted connection, `r` reload the config file and re-check everything, `e` edit the config in `$VISUAL` / `$EDITOR` (created if missing; reloaded when the editor exits), `a` add a connection, `/` filter (name, type, env; survives opening a workspace and coming back).
- **Opened workspaces stay alive** until quit, so `ctrl+o` back and forth is instant and keeps tab state (selection, query text, message buffer). On a config reload a workspace whose connection was removed, became invalid or changed type is closed; one whose connection changed otherwise is reset (fresh tabs that reconnect lazily), and changed defaults reset the workspaces they affect. A check that reads a new value for a user name or password source resets the workspaces that use the source the same way.

**Add connection** (`a`): a form with type and name, then only the fields that type uses — `url` and optional `username` (SQL, Redis), `mode` (Redis), `brokers` / `tls` / `sasl` (Kafka) — then `password`, `env` and `read-only` (`auto` follows the env). `ctrl+t` tests the entry with the home check without touching the file; `ctrl+s` saves; `esc` closes.
- Validation is `config.Load`'s own, plus two stricter rules: the password must be a source (`env:`, `cmd:`, `keychain:`) and the URL must not hold one. The password field is masked as soon as its text cannot be the start of a source.
- The file is edited as text, not re-encoded: the new entry is inserted after the last item of `connections` with the list's own indentation, line endings and spacing, so comments and order survive. The edited text is parsed again and must hold every existing connection and the defaults unchanged plus exactly the new entry, else nothing is written; the file is replaced atomically (temporary file + rename, mode kept, symlinks followed). Layouts it cannot edit safely (flow lists, aliases, several documents, invalid YAML) are refused with a pointer to `e`.
- After saving, the config is reloaded and re-checked and the new connection selected.

### 6.4 SQL workspace (postgres, mysql, mariadb)

Same four tabs for all three engines; engine differences live in the backend dialect.

The backend opens on the first request (the password resolved through the shared caching resolver); a failed open is retried by the next request. Each view has one request slot: a new request cancels the previous one and stale results are dropped. Leaving a view cancels its requests and showing it again resumes them. Every read cancels on the server when its context ends: Postgres sends a cancel request; MySQL / MariaDB drop the connection and send `KILL QUERY` from another one.

**Namespace selector:** Postgres lists `schema.table` within the URL's database, with a schema selector (`s` cycles the schemas, then `*`; default `public`); MySQL / MariaDB list `database.table` with a database selector (default from URL). `*` always means every non-system schema / database. System namespaces (`pg_catalog`, `information_schema`, `pg_toast`; `information_schema`, `mysql`, `performance_schema`, `sys`) are hidden unless `a` shows them; Postgres temporary schemas are never listed.

**Tab 1 — Tables**

```
┌ public · 42 tables ───────────────────────┬ public.orders ───────────────────────────┐
│ / filter                                  │ table · ≈ 1.2M rows · 840 MB              │
│ name ▲         kind   rows≈   size        │ COLUMNS                                   │
│ ▸ orders       table  1.2M    840 MB      │ id          bigint       PK               │
│   order_items  table  4.8M    2.1 GB      │ user_id     bigint       not null  fk ix  │
│   payments     table  900K    310 MB      │ status      text         not null         │
│   v_daily      view   –       –           │ created_at  timestamptz  default now()    │
│                                           │ INDEXES                                   │
│                                           │ orders_pkey  (id)  unique                 │
└───────────────────────────────────────────┴───────────────────────────────────────────┘
 enter preview · d DDL · u usql · s schema · a system schemas · y copy name · ? help
```

- Kinds: table, partitioned, view, matview, foreign (Postgres), sequence (MariaDB).
- Row counts are estimates (`pg_class.reltuples`, `information_schema.TABLES.TABLE_ROWS`), labelled `≈`, `–` when unknown (views, never-analysed tables). Sizes are data + indexes (+ TOAST) with 1024-based units.
- Side panel: a summary line, columns (name, type, flags: PK, not null, key roles `uq` `fk` `ix`, extra, default), indexes, foreign keys out and in. A panel that does not fit ends with "… N more lines · d shows the DDL".
- `y` copies the qualified name (`public.orders`).
- `enter` → **Data view** (full screen), 100 rows a page, the same grid as the Query tab:
  - With a primary key, pages are keyset-ordered by it — unless a key column does not compare the way it sorts on MySQL / MariaDB (DECIMAL, FLOAT, ENUM, SET, BIT, JSON …), which page with `ORDER BY key … OFFSET`. Without a primary key, `LIMIT … OFFSET` in the server's natural order. The title says which. `n` / `N` next / previous page; `r` reloads the page.
  - `←→` move the column cursor; `enter` opens the record view; `y` copies the value.
  - **Ordering:** `o` / `O` order by the selected column ascending / descending; the same key again restores the default order. A click on the selected column's header cycles ascending → descending → default. The ORDER BY is the column plus the primary key as tie-breakers, all in one direction, so pages neither repeat nor skip rows; ordering by the key's first column keeps keyset paging. NULLs sort where the server puts them.
  - **Before an order that may be slow**, lode asks the server whether an index serves exactly that ORDER BY (checked once per column). When there is none — no index, a view or foreign table — and the table is not small (estimate above 10,000 rows), or when the check itself fails, a dialog explains why, with the row estimate and the request timeout; `y` orders anyway, `n` / `esc` / `ctrl+c` keep the current order. Read-only connections order too.
- `d` → DDL: `SHOW CREATE TABLE` for MySQL / MariaDB; for Postgres a definition reconstructed from the catalog (columns, constraints, indexes, partitioning, inheritance, foreign-table options, view definitions), clearly labelled as reconstructed. `y` copies it.

**Tab 2 — Query**

```
┌ query ───────────────────────────────────────────────────────────────────────────────┐
│ select status, count(*) from orders where created_at > now() - interval '1 day'      │
│ group by 1 order by 2 desc;                                                          │
├ result · 4 rows · 38 ms ─────────────────────────────────────────────────────────────┤
│ status      count                                                                    │
│ ▸ paid      18234                                                                    │
│   pending   1203                                                                     │
└──────────────────────────────────────────────────────────────────────────────────────┘
 4 rows · 38 ms                   ctrl+r run · tab complete · ctrl+p/n history · esc results
```

- Editor (bubbles `textarea`, a third of the height) on top, result grid below. The editor has focus when the tab is first shown (later, focus is where it was left); there every plain key is text, and `tab` inserts two spaces unless it follows a word (completion, below). `esc` moves focus to the result, `i` returns to the editor.
- **Completion** while typing:
  - What it offers:
    - the dialect's keywords and functions, keeping the typed case;
    - where a table goes (after `FROM`, `JOIN`, `UPDATE`, `INTO` …): tables, views and schemas;
    - elsewhere, the columns of the tables the statement names, through aliases (`o.` lists the columns of `orders o`; `schema.` lists that schema's tables);
    - nothing inside strings and comments.
  - Names are quoted when the engine needs it.
  - Where names come from:
    - table names from one catalog query per tab (at most 20,000, the search path first), loaded on the first completion;
    - columns from `Describe` once a statement names their table;
    - both are reloaded after a statement that may write.
  - Keys:
    - the list opens by itself while a word is typed;
    - `tab` after a word completes (a single candidate at once);
    - `ctrl+space` lists completions at the cursor;
    - in the list, `tab` takes the highlighted item, `↑↓` choose, `enter` takes the item only after `↑↓` moved the highlight, and `esc` closes the list.
- `ctrl+r` runs the whole buffer as **one statement**: Postgres rejects several (extended protocol), MySQL / MariaDB keep `multiStatements` off whatever the URL says; trailing semicolons are trimmed.
- **Each run uses a pooled connection; no session state carries over.** Statements that change the session (`BEGIN`, `SET`, `USE`, `LOCK`, temporary tables, advisory locks …) close their connection afterwards; for statements without rows the result says so.
- **No request timeout** for Query statements (`defaults.timeout` bounds connecting only). `ctrl+c` cancels on the server (Postgres cancel request; MySQL / MariaDB `KILL QUERY`). A running statement survives leaving the tab; a second `ctrl+c` quits.
- Results are capped at `query_row_limit`; the title says "first 1000 rows" when capped, and a reading statement is stopped at the cap rather than streamed to the end. A statement that may write (`… RETURNING`, a data-modifying CTE) is never stopped that way; its remaining rows are read and dropped.
- Statements without rows show "N rows affected" (Postgres: the command tag, e.g. `UPDATE 3`).
- Grid: horizontal + vertical scroll, columns auto-fit up to 40 cells (truncate with `…`), numbers right-aligned, NULL dim as `NULL`.
- `enter` on a row → **record view**: vertical `column: value` list, full values, JSON (by column type or content) pretty-printed, binary as a hex dump; `←→` previous / next row. Shared with the Data view.
- `e` exports the result through a dialog with a format choice (`tab` cycles CSV / JSON lines / JSON); `e` starts at the last format used, `E` at JSON lines. Default path `~/Downloads/<conn>-<YYYYMMDD-HHMMSS>.csv`, the extension follows the format. Files are created 0600 and **never overwritten**; missing directories are created 0700. `ctrl+y` in the dialog copies the result in the chosen format to the clipboard (§3) instead of writing a file; the path is ignored, and the format is remembered as for `e`. The rows are the ones shown (at most `query_row_limit`).
- History: per connection in `~/.local/state/lode/history/<conn>.sql` (0600), newest 500, walked with `ctrl+p` / `ctrl+n`. Statements that mention `password` or `IDENTIFIED BY|WITH` stay in memory for the session and are never written.

**Tab 3 — Activity** (auto-refresh every `refresh`, §8)

- Postgres: `pg_stat_activity`; MySQL / MariaDB: `information_schema.PROCESSLIST` (+ `INNODB_TRX` for transaction starts). lode's own session is excluded.
- Columns: pid / id, user, db, client, state, duration (server clock; sorted descending by default), query (one line, never narrower than 16 cells: on a narrow terminal `client` is dropped first; it is in the side panel anyway).
- Side panel: state, wait event (Postgres), duration, transaction start and age, application, client, database, connection age, the whole query. `y` copies the query.
- **Idle** sessions — Postgres `idle`, MySQL / MariaDB `Sleep` without an open transaction — and background processes are hidden until `a` (`· 3 idle hidden`). A sleeping connection inside a transaction stays visible (`Sleep · in transaction`), as `idle in transaction` does.
- `x` cancel query (`pg_cancel_backend` / `KILL QUERY`), `X` terminate session (`pg_terminate_backend` / `KILL CONNECTION`). Both always ask (§7.2) and are unavailable on read-only connections.

**Tab 4 — Info** (loads when shown and on `r`; no auto-refresh)

- Five sections, each with its own error: version; uptime and replication role; connections (current / max with a usage bar); the 10 largest databases; key settings (Postgres: `max_connections`, `shared_buffers`, `work_mem`, `statement_timeout`; MySQL / MariaDB: `max_connections`, `innodb_buffer_pool_size`, `long_query_time`, `sql_mode`). `y` copies the version.

### 6.5 Redis workspace (Redis 6.2+, Valkey 7.2+; standalone and cluster)

The header shows the current DB (`db0`) or `cluster`. In standalone mode `D` in the Keys tab or `SELECT n` in the Console switches DB (0–15); not available in cluster mode. Both tabs follow the DB.

**Tab 1 — Keys**

```
┌ keys · match user:* · 2,140 scanned ───────┬ user:88213:session ───────────────────────┐
│ / match pattern (glob), e.g. user:*        │ hash · 4 fields · TTL 23m · mem 412 B     │
│ key                   type    TTL    size  │ field        value                        │
│ ▸ user:88213:session  hash    23m    412B  │ user_id      88213                        │
│   user:88213:cart     string  –      2.1K  │ created      2026-11-30T17:58:02Z         │
│   user:88210:feed     zset    1h     18K   │ device       ios                          │
│   user:88199:events   stream  –      1.2M  │ ip           10.0.4.17                    │
└────────────────────────────────────────────┴───────────────────────────────────────────┘
 match user:* · 2,140 keys scanned · complete   enter value · t tree/flat · T TTL · x delete · D db · / match
```

- **Never use `KEYS`.** Keys load with `SCAN … MATCH <pattern> COUNT 500`, one request running steps until it has 500 keys, the scan ends or 1 s passed; the next page loads when the selection nears the end. In cluster mode every master is scanned and the results merged. At `redis_scan_limit` keys scanning stops with a note; `m` scans another limit's worth; `ctrl+c` stops scanning.
- In this tab `/` sets the server-side MATCH glob (default `*`; `enter` scans, `esc` goes back to `*`). The title and status bar show the pattern, how many keys were scanned and whether the scan is complete.
- For visible rows only, `TYPE`, `PTTL` and `MEMORY USAGE … SAMPLES 0` are fetched in one pipeline; rows scrolled out of view are not refreshed. A refused `MEMORY USAGE` leaves the size `–`.
- `t` toggles a tree grouped by `redis_separator`, branches first with key counts (of the loaded keys); `→` opens a branch, `enter` opens or closes it, `←` closes it (on a key: closes the branch holding it and selects the branch). Sorting is off in the tree.
- Side panel renders by type (first 100 items, with a count of the total): string → JSON pretty-printed / UTF-8 text / hex dump (the decoder Kafka uses); hash → field / value (`HSCAN`); list → index / value (`LRANGE`), total from `LLEN`; set → members (`SSCAN`), total from `SCARD`; zset → score / member (`ZRANGE … WITHSCORES` windows, in score order), total from `ZCARD`; stream → consumer groups with pending count and lag (`XINFO GROUPS`) then the 50 newest entries (`XREVRANGE`); RedisJSON → `JSON.GET` pretty-printed. Other types say "use the Console".
- `enter` → full-screen value view, paged as it scrolls (`HSCAN` / `SSCAN` cursors, `LRANGE` / `ZRANGE` windows, `XREVRANGE` pages), up to 200,000 items or 32 MiB; strings up to 256 KiB. `y` copies the value.
- `T` sets or removes a TTL (`90s`, `15m`, `1d12h` or seconds; `0` = `PERSIST`), `x` deletes the key (`UNLINK`, confirm, §7.2). Both unavailable in read-only. `y` copies the key (or a branch's prefix).

**Tab 2 — Console**

```
┌ console · db0 ─────────────────────────────────────────────────────────────────────────┐
│ > HGETALL user:88213:session                                                           │
│ 1) "user_id"  2) "88213"  3) "created"  4) "2026-11-30T17:58:02Z" …                    │
│ > TTL user:88213:session                                                               │
│ (integer) 1380                                                                         │
│ > ▌                                                                                    │
└────────────────────────────────────────────────────────────────────────────────────────┘
 enter run · ↑↓ history · tab complete · ctrl+l clear · esc leave input
```

- redis-cli-like single-line input; arguments are split with redis-cli's quoting rules. A scrollback of the last 200 commands; each reply shows at most 20 lines. `esc` leaves the input: `↑↓` select a reply, `enter` opens it whole, `y` copies it, `i` returns.
- Replies rendered like redis-cli (RESP3 types: maps, sets, doubles, booleans, big numbers, nulls).
- History per connection (`<conn>.redis`, 0600, newest 500). Commands carrying secrets (`AUTH`, `HELLO … AUTH`, `CONFIG SET` of a `pass` / `auth` parameter, `MIGRATE … AUTH`, `ACL SETUSER`) are shown redacted and never written.
- **Completion**, with the Query editor's keys (§6.4):
  - command names, keeping the typed case;
  - subcommands (`CONFIG GET`);
  - keys wherever the command takes one (`COMMAND`'s key positions).
  - Keys come from `SCAN MATCH <prefix>*`, never `KEYS`. A search runs 150 ms after the last keystroke, at most 10 steps of `COUNT 500` (on every master in cluster mode), and stops at 100 keys; when a search stops early the list says more keys may match.
- `SUBSCRIBE` / `PSUBSCRIBE` / `SSUBSCRIBE` switch to a streaming view of messages (time, channel, decoded payload; last 1,000 kept) until `esc` or `ctrl+c`, which unsubscribes; leaving the tab unsubscribes too, so nothing runs in the background.
- `SELECT n` switches the workspace's DB (refused in cluster mode).
- **Blocked always** (with an explanation): `MONITOR` (use redis-cli via `u`), `SHUTDOWN`, `DEBUG`, `KEYS` (the Keys tab uses SCAN), `SYNC`, `PSYNC`; and commands that change one connection's state, since each command runs on a pooled connection: `MULTI` / `EXEC` / `DISCARD` / `WATCH` / `UNWATCH`, `AUTH`, `HELLO`, `RESET`, `QUIT`, `READONLY` / `READWRITE`, `ASKING`, `UNSUBSCRIBE` / `PUNSUBSCRIBE` / `SUNSUBSCRIBE`, `CLIENT REPLY | TRACKING | CACHING | NO-EVICT | NO-TOUCH`.
- **Confirmation required** (§7.2): `FLUSHDB`, `FLUSHALL`, `CONFIG SET`, `CLIENT KILL`, `SCRIPT FLUSH`, `FUNCTION FLUSH`.
- **Read-only:** before running, the command's flags are looked up in the connection's cached `COMMAND` table (subcommands first, so `CONFIG GET` and `CONFIG SET` are judged apart), and anything flagged `write` or `admin`, or in the categories `@write`, `@admin` or `@dangerous`, is refused; so are `EVAL`, `EVALSHA`, `FCALL` (use the `_RO` variants), the confirmation list, and unknown commands or commands whose flags cannot be read.
- **Cluster:** `FLUSHDB`, `FLUSHALL`, `DBSIZE`, `SCRIPT FLUSH`, `FUNCTION FLUSH`, and any command whose `COMMAND` tips say `request_policy:all_shards` / `all_nodes` (Redis 7+: `INFO`, `CONFIG SET` …), run on every master and the replies are combined; the confirmation says so. Other keyless commands answer from one node. Blocking commands are bounded by `defaults.timeout`.

**Tab 3 — Activity** (auto-refresh)

- Default view: `CLIENT LIST` — id, addr, name, lib, db, age, idle, last command. Sorted by idle ascending (busiest first); `a` hides clients idle more than 60 s.
- Side panel: all fields of the selected client, in the server's order.
- `s` switches to **slowlog** (`SLOWLOG GET 128`, newest first; the panel shows the whole command); `L` to `LATENCY LATEST` (usually empty: the latency monitor is off by default, and the list says so); `esc` or the same key again returns to the clients. `y` copies the client address, the command or the event.
- `x` kills a client (`CLIENT KILL ID` on its own node; confirm); unavailable in read-only.
- In cluster mode `n` cycles a node selector (all nodes, merged with a node column → each node).
- These are fixed read commands, so they work on read-only connections. An ACL user that may not run them gets a clear message ("the ACL user may not run CLIENT LIST") instead of an error.

**Tab 4 — Info** (loads when shown and on `r`)

- From one `INFO`: version, mode, role and replicas, uptime; memory (`used_memory`, `maxmemory` and its policy, fragmentation, a usage bar); throughput (ops/s, connected / blocked clients, hit ratio = `keyspace_hits / (keyspace_hits + keyspace_misses)`, evicted and expired keys); keyspace per DB (the current one marked); persistence (RDB, AOF). `y` copies the version.
- Cluster mode adds a CLUSTER section (every node with role, slot ranges, health) and shows one node's stats; `n` cycles the nodes.
- **Big keys** (on demand, `b`): a SCAN over up to 50,000 keys (every master in cluster mode) with `MEMORY USAGE`, showing the top 20 by size as they are found. Rate-limited to 5,000 keys a second so it doesn't load production; progress is shown; `ctrl+c` stops and keeps what was found; hiding the tab stops it. In its view `r` / `b` run it again, `y` copies a key, `esc` closes it.

### 6.6 Kafka workspace

The backend never joins a consumer group or commits offsets while browsing (§7.1). Every read uses direct partition assignment on a client of its own.

**Tab 1 — Topics**

```
┌ topics · 37 ───────────────────────────────────────┬ orders.events ──────────────────────────┐
│ / filter                                           │ partitions 12 · RF 3 · cleanup delete    │
│ name              parts  RF  messages≈  retention  │ retention.ms 604800000 (7d)              │
│ ▸ orders.events     12    3     48.2M   7d         │ p  leader  replicas  isr    low    high  │
│   payments.events    6    3      3.1M   7d         │ 0  1       1,2,3     1,2,3  0      4.1M  │
│   users.cdc          3    3    902.4K   compact    │ 1  2       2,3,1     2,3,1  0      4.0M  │
└────────────────────────────────────────────────────┴──────────────────────────────────────────┘
 enter messages · p produce · k kcat · a internal topics · y copy name · ? help
```

- Messages ≈ Σ(high − low watermark) over partitions. Retention shows `7d`, `∞`, `compact` or `7d+compact`. Offsets or configs that cannot be read show `–` rather than failing the list.
- Internal topics (flagged by the broker, or starting with `_`: `__consumer_offsets`, `_schemas`, …) hidden; `a` toggles.
- Side panel: partition table (leader, replicas, ISR, low / high; under-replicated or leaderless partitions highlighted with `!`), non-default topic configs with their source; sensitive values are never shown.
- `enter` → Messages tab for this topic; `p` → produce form.

**Tab 2 — Messages** (for the selected topic)

```
┌ orders.events · from: newest · following ● · 1,204 buffered ┬ p3 @ 4123987 ──────────────┐
│ / filter key/value/headers                                  │ time   2026-11-30 18:24:51 │
│ p  offset    time      key           value                  │ key    order-88213         │
│ ▸ 3  4123987  18:24:51  order-88213  {"type":"paid","amo…   │ headers                    │
│   7  4098112  18:24:50  order-88211  {"type":"created",…    │   trace-id  9f2c…          │
│   1  4130021  18:24:50  order-88210  {"type":"created",…    │ value                      │
│                                                             │ {                          │
│                                                             │   "type": "paid",          │
│                                                             │   "amount": 129.90         │
└─────────────────────────────────────────────────────────────┴────────────────────────────┘
 t topic · f stop · o start · P partition · space pause · e export · y copy value · p produce · k kcat
```

- Opening a topic starts at `newest`, following, all partitions. `t` picks another topic (full-screen, filterable).
- Start position (`o`): `newest` (tail; default), `newest − N` per partition, `oldest`, exact `offset` (with a partition), `timestamp` — relative (`-15m`, `-2h`, `-1d12h`), local (`2026-11-30 18:24`), RFC 3339, or Unix seconds / milliseconds; resolved to exact offsets per partition via ListOffsets, clamped to each partition's range.
- `P` partition filter: all or one; like a new start position, it drops the buffer and reads again.
- `f` follow on / off: off stops a live tail and keeps the buffer (`ctrl+c` does the same), on resumes it from the next offsets. A read started while follow is off (`r`, `o`, `P`) is bounded: it ends at the high watermarks of when it started. `space` pauses rendering without dropping messages (`paused ‖ +37`).
- Leaving the tab stops the consumer; showing it again resumes at the next offsets per partition, so nothing is skipped and nothing runs in the background. `ctrl+c` stops reading; `r` restarts from the start position, dropping the buffer.
- `/` filter: substring of the key, the value or a header (case-insensitive), each header read as `key=value` like the produce form takes it, so `trace-id=9f2c` finds that header and `trace-id` every message carrying one; prefix `re:` for a Go regular expression (case-sensitive), matched against each of them in turn (`re:^trace-id=9f2c`). Applied client-side to the buffer and to new messages as they arrive. `kafka_read_messages` takes the same filter (§7.4).
- Buffer: a ring of `kafka_buffer` messages; dropping the oldest shows a status-bar note. Listed newest first.
- Decoding: valid JSON → compact in the list, and for the value pretty-printed in the side panel (the key stays one line); valid UTF-8 → text; otherwise a hex dump (`hexdump -C`). `enter` shows the whole message; `y` copies the value (binary as `0x…`).
- `e` exports the filtered buffer, oldest first, as JSON lines: `topic`, `partition`, `offset`, `timestamp`, `key`, `value`, `headers`; bytes that are not UTF-8 are base64 with a `*_encoding` field. Same file rules as the Query export, and `ctrl+y` in the dialog likewise copies the lines to the clipboard instead.
- `p` → produce form (also from Topics): key (empty = none), value and headers (multi-line, `key=value` per line), optional partition; `ctrl+s` sends and shows the resulting partition / offset, and the form stays open for the next record. The topic and partition are checked first (producing must not auto-create a topic); acknowledgement from all in-sync replicas; an empty value is sent as an empty value, never a tombstone. Unavailable in read-only.

**Tab 3 — Groups** (auto-refresh)

```
┌ consumer groups · 14 · 2 idle hidden ─────────────────────┬ billing-consumer ──────────────────────────┐
│ / filter                                                  │ state Stable · 3 members · range           │
│ group               state    members  topics  lag ▼       │ lag 182,331 · 1 topic · 6 partitions       │
│   old-reporting     Empty    0        1       9.8M        │ topic            p  committed  end    lag  │
│ ▸ billing-consumer  Stable   3        1       182,331 ↑   │ payments.events  0  1.02M      1.08M  60.1K│
│   orders-indexer    Stable   6        2       1,204   =   │ …                                          │
└───────────────────────────────────────────────────────────┴────────────────────────────────────────────┘
 enter details · o reset offsets · a show idle · y copy name · ? help
```

- Classic groups and KIP-848 consumer-protocol groups.
- Lag = end offset − committed offset per partition, computed by lode; partitions without a commit are `–`, not 0, and left out of the total. Sorted by total lag descending, with a trend (`↑` / `↓` / `=`) against the previous refresh.
- Dead groups and Empty groups without lag ("idle") are hidden until `a`; Empty groups *with* lag stay visible — they are the ones an offset reset is for. At most 500 groups are described per refresh (active ones first); the rest are listed with their state and `–` (`lag of 500 of 3,214`).
- Side panel: state, members and protocol, lag summary, per topic-partition committed / end / lag and client, and the members (client, host, assigned partitions). `enter` opens the full per-partition details; `o` works there too.
- `o` **reset offsets wizard** (unavailable in read-only; refused before step 1 unless the group is `Empty`, and why):
  1. Scope: all topics of the group (the partitions it committed) or one topic; all partitions or one.
  2. Target: `earliest`, `latest`, `timestamp`, `offset`, `shift ±N` (partitions without a commit are skipped).
  3. Dry-run table: topic, partition, current → new, delta (`b` or `backspace` goes back to the target).
  4. Confirm by typing the group name — on every connection, since a reset cannot be undone.
  - The backend refuses a group that is not Empty (Kafka's requirement) or does not exist, both at the dry run and again right before committing.

**Tab 4 — Brokers** (auto-refresh)

- Cluster ID, controller (`*`), Kafka version (per-broker guesses from ApiVersions), broker list (id, host:port, rack, leaders, replicas, out-of-sync partitions; brokers partitions name but metadata does not list are `unavailable`), under-replicated and offline partition counts across the cluster. `y` copies host:port.

### 6.7 Hand-off to external tools

| Key | Tool | Behaviour |
|---|---|---|
| `u` (any tab of a SQL workspace, when not typing) | `usql` | Opens on the connection's URL; dashboard resumes when usql exits |
| `u` (any tab of a Redis workspace, when not typing) | `redis-cli`, else `valkey-cli` | Opens on the current host / DB (`-n <db>`; `-c` in cluster mode, `--tls --sni <host>` for `rediss://`, `--user` when the URL names one) |
| `k` (Kafka Topics / Messages) | `kcat` | Opens `kcat -C -t <topic>` with the tab's partition and start position (newest → `end`, newest − N → `-N`, oldest → `beginning`, offset, timestamp → `s@<ms>`) |

- If the binary isn't on PATH, the status bar says how to install it (`brew install xo/xo/usql`, `redis`, `kcat`) — before any keychain prompt.
- **Never put secrets in argv.** usql: Postgres passwords go in a temporary pgpass file named by `PGPASSFILE`; MySQL / MariaDB passwords (and Postgres ones a pgpass line cannot hold) go in the URL inside the `USQL_DSN` environment variable. redis-cli: `REDISCLI_AUTH` (and `VALKEYCLI_AUTH`). kcat: a temporary `-F` config file with brokers and SASL / TLS settings; `aws-msk-iam` is refused (kcat cannot do it).
- Temporary files: a private directory (0700) per launch, files 0600, removed when the tool exits (any status, also when it cannot start) or when lode quits first.
- **Read-only carries over to usql** through the same session parameters in its URL (§7.1). redis-cli cannot be made read-only: on read-only connections lode prints "redis-cli is not read-only — use a read-only ACL user" before starting it.
- Back in lode the status bar says `back from usql` or the exit error.

## 7. Safety

### 7.1 Read-only mode
- Defaults: `true` when `env: prod`, `false` otherwise; explicit `readonly:` always wins.
- **Postgres:** `default_transaction_read_only=on` as a startup parameter (`options=-c default_transaction_read_only=on`, appended to any existing `options`).
- **MySQL:** session variable `transaction_read_only=1` (go-sql-driver treats unknown DSN params as system variables).
- **MariaDB:** `tx_read_only=1` (MariaDB's name for the same variable).
- **Before every Query statement** on a read-only connection the setting is applied again, so an earlier `set_config(…)` or `SET SESSION …` cannot open the door to writes.
- **Redis:** there is no server-side read-only session, so lode enforces it in the Console via the command flags (§6.5) and hides key actions. The real protection is an ACL user without write permissions; the README shows how to create one.
- **Kafka:** browsing never joins a group or commits; produce and offset reset are refused.
- **UI and backend both refuse.** Write actions (cancel / terminate sessions, kill clients, delete keys, set TTLs, produce, offset reset) are hidden from hints and help and refused with a status-bar explanation; the backends refuse them again on read-only connections (`ErrReadOnly`), so a UI bug cannot write. lode's own fixed reads (Redis `CLIENT LIST`, `INFO`, `SLOWLOG`) stay available.
- Docs must state that the real protection is a read-only database user / Redis ACL user / Kafka ACL; lode's read-only mode is a guardrail.

### 7.2 Confirmations
- Destructive actions confirm with a dialog that says what will happen:
  - SQL cancel query / terminate session; Redis kill client — yes / no; on `env: prod` (only reachable with `readonly: false`) the session or client id must be typed.
  - Redis delete key — yes / no; on `env: prod` the key name must be typed.
  - Redis console `FLUSHDB`, `FLUSHALL`, `CONFIG SET`, `CLIENT KILL`, `SCRIPT FLUSH`, `FUNCTION FLUSH` — yes / no; on `env: prod` the connection name must be typed.
  - Kafka offset reset — the group name is always typed, after a dry run.
- Running a statement that may write on an `env: prod` connection that is not read-only asks first (`y` only; `enter` does nothing). "May write" is anything but a plain read (`SELECT`, `WITH`, `VALUES`, `TABLE`, `EXPLAIN`, `SHOW` … without data-modifying words), and includes built-ins with side effects (`nextval`, `pg_advisory_lock`, `pg_terminate_backend`, `GET_LOCK`, …) also when quoted or followed by a comment, built-ins that run SQL given as text (`query_to_xml`, `ts_stat`, `dblink…`), and text holding several statements. User-defined functions are not detected; the read-only session is the real protection.
- Ordering the Data view where no index serves the order asks first (§6.4): not destructive, but it can load the server.

### 7.3 Secrets
- Never logged, never rendered, never written to history, never in argv. Resolved secrets are wrapped in a type whose every formatting path redacts. History files are mode 0600; the debug log holds no secrets, and for console commands only the command word and argument count.
- Hand-off tools get passwords through a temporary 0600 file or an environment variable (`USQL_DSN`, `REDISCLI_AUTH`, plus `VALKEYCLI_AUTH` for valkey-cli; §6.7). Those variables are in the child's environment, which only the same user and root can read.

### 7.4 Coding agents (MCP)

`lode mcp [name...]` runs a [Model Context Protocol](https://modelcontextprotocol.io) server on stdin / stdout for coding agents (`claude mcp add --scope user lode -- lode mcp`) over the connections marked `mcp: true` (§4). Its tools work through the same backends, secret resolver and rules as the TUI.

| Kind | Tools |
|---|---|
| All | `list_connections` (name, type, env, config problems; never URLs or credentials), `check_connection` (connect + ping, credentials read again) |
| SQL | `sql_list_schemas`, `sql_list_tables` (filter), `sql_describe_table` (columns, indexes, foreign keys both ways, DDL), `sql_query`, `sql_explain` (a query's plan; `analyze` runs it) |
| Redis | `redis_scan` (SCAN, never KEYS; type, TTL, size), `redis_get` (type-aware first page), `redis_command` (the console policy, §6.5), `redis_info`, `redis_slowlog` |
| Kafka | `kafka_list_topics`, `kafka_describe_topic`, `kafka_read_messages` (filter on key, value or headers; jq; count_by), `kafka_list_groups`, `kafka_describe_group` (lag), `kafka_brokers` |

- **Which connections.** Only those with `mcp: true`: all of them, or the named ones. Everything an agent reads goes to its model provider, so a connection's data goes there only when the user opted it in, prod included. To an agent the others do not exist: `list_connections` leaves them out and the tools refuse them as unknown; naming one in the command exits 1 before serving. With none marked the server serves none, says so on stderr, and `list_connections` tells the agent how the user opts a connection in. Invalid connections with `mcp: true` are listed with their own problems and refused by the tools.
- **Always read-only.** Every backend is opened read-only whatever `readonly:` says, so §7.1 applies in full: the SQL read-only session, re-applied before every statement; Redis commands flagged write, admin or dangerous refused before they are sent; Kafka produce and offset reset refused by the backend. No tool writes, and every tool is annotated `readOnlyHint`. On top of that, `sql_query` and `sql_explain` refuse statements that may write (§7.2's "may write", built-ins with side effects included) before sending them; `redis_command` also refuses what the console would confirm, subscribe to or `SELECT` (tools take a `db` argument; each DB gets its own backend), and commands the flags let through that still act on others: `PUBLISH`, `SPUBLISH`, `EVAL_RO`, `EVALSHA_RO`, `FCALL_RO` and `SCRIPT`.
- **Plans.** `sql_explain` takes one `SELECT`, `WITH`, `VALUES` or `TABLE` statement (not `TABLE` on MariaDB) without `EXPLAIN` and puts the engine's own `EXPLAIN` in front: Postgres `EXPLAIN (FORMAT TEXT)`, MySQL `EXPLAIN FORMAT=TREE` (8.0.16+), MariaDB `EXPLAIN FORMAT=JSON`. With `analyze` the query runs to the end and the plan adds actual rows and times: `EXPLAIN (ANALYZE, BUFFERS, FORMAT TEXT)`, `EXPLAIN ANALYZE FORMAT=TREE` (MySQL 8.0.21+), MariaDB `ANALYZE FORMAT=JSON`; its rows are discarded. The plan comes back as the server prints it, a line per element, with its format named (`text`, `tree`, `json`).
- **Limits.** Results are bounded so they fit an agent's context and say `truncated` when cut: `sql_query` returns 100 rows unless asked (at most `defaults.query_row_limit`) and stops after 30 s, as `sql_explain` does; `redis_scan` 100 keys (at most 1,000) within `defaults.timeout`; `redis_get` 100 items (at most 1,000); `kafka_read_messages` 20 messages (at most 500) shared evenly between the partitions (the newest of each for `newest-N`, the first after the position otherwise), from `oldest`, `newest-N`, `offset:N` (one partition) or `time:T` to the high watermarks of when it started, within 15 s, never with a consumer group; listings 1,000 entries. With a `filter` (the Messages tab's `/` filter, §6.6) `kafka_read_messages` searches the whole range instead (for `newest-N` the last N of each partition) and shares the limit between the partitions by their matches: the newest matches of each for `newest-N`, the first ones otherwise. A search for the first matches stops once reading on could not change what it returns; `scanned` says how many messages it checked, and a search that runs out of time after reading something returns what it found, `truncated`, rather than failing as a read with nothing to show does. `jq` and `count_by` (below) search the range the same way, after the filter. A value (cell, item, key, message, plan line) is cut at 4 KiB, a result's rows, keys, items, messages, plan lines or list entries at 32 KiB of JSON, so a result stays under the 50,000 characters past which Claude Code moves it to a file. Other requests use `defaults.timeout`.
- **Values.** SQL numbers and booleans stay JSON numbers and booleans (integers beyond ±2^53 as text, so no client rounds them), binary values that are not text are `0x…` hex, times RFC 3339; Redis binary values `0x…` hex; Kafka keys, values and headers text, or base64 with `*_encoding: base64` when not UTF-8.
- **jq over Kafka messages.** `kafka_read_messages` takes a jq program, `jq`, run (with gojq) on each message the filter lets through, as `kcat -C … | jq -c` would: its input is the message as the tool returns it, uncut, `{partition, offset, timestamp, key, value, headers: [{key, value}]}`, with the value parsed when it is one JSON value in UTF-8 (numbers exact) and anything not UTF-8 base64 with `*_encoding`. A message matches when the program has an output (`select(…)` drops it), and its outputs replace key, value and headers in the result (`output`). `count_by`, a jq expression run on each message that matches (on each output of `jq` when given), returns `counts` instead of messages: each value with how often it came, most frequent first, `limit` of them (`values` says how many there were, at most 10,000 counted by value, the rest in `other`; a long value is counted whole and shown cut), over the whole range with no early stop, and `matched` says how many messages were counted. A program that does not compile is a tool error before anything is read; one that fails on a message (or, in a count, gives more than 1,000 values for it, or has an output nested deeper than 10,000 levels) skips that message, and the result says how many with `jq_errors` and the first error in `jq_error`. A program sees only its message: `$ENV` and `env` are empty, and `input`, `debug`, `stderr`, `input_filename` and modules do not compile. It runs under the read's 15 s, so a program that loops ends with the read; a single step that needs more memory or stack than the machine has (`[] | .[5e8] = 1`, `"x" * 2e9`, `tojson` of a value nested millions deep) runs inside lode mcp and ends it, as it would end jq, and the client starts it again (`/mcp` in Claude Code). Outputs follow the SQL rules (integers beyond ±2^53, NaN, ±Inf and numbers no float64 holds as text); one whose JSON is over 4 KiB comes back as that JSON, cut, as a string, and a message's outputs stop at a result's size.
- **Secrets** are resolved once per connection through one caching resolver, as in the TUI, so a keychain or password-manager prompt comes on first use, not per call; `check_connection` reads them again and drops backends holding a changed one (§4). Secrets never appear in results. The debug log names each tool call's tool, connection, time and whether it failed — never statements, keys, arguments or a tool's error text, which may quote them; opening a backend and checking a connection log as in the TUI (§8).
- Tool errors (refusals, server errors, timeouts) are tool results with `isError`, so the agent reads them.

## 8. Architecture

```
cmd/lode/main.go
internal/config/          load, defaults, validation, env → readonly; the template; Add (edit the file as text)
internal/secret/          keychain:, env:, cmd: resolvers; secret.Value (redacts)
internal/backend/backend.go     Kind, Open(conn) dispatch by type, Conn (ping, version), Credentials
internal/backend/sqldb/         SQL interfaces + dialects: postgres*.go, mysql*.go (mysql + mariadb flavours),
                                page.go, query.go, statement.go (MayWrite), cancel.go; sqldbtest/ (fake)
internal/backend/redis/         go-redis wrapper (standalone + cluster): browse, console + policy.go, admin, info, bigkeys
internal/backend/kafka/         franz-go wrapper: topics, consume, start, filter, produce, groups, reset, cluster, awsiam;
                                kafkatest/ (fake)
internal/cli/             ls, check, config, version, help; command / flag definitions; man page
internal/mcpserver/       `lode mcp`: MCP tools over the backends, read-only; result limits; backend cache; jq (gojq)
internal/tui/app.go       root model: home | workspaces, overlays (help, switcher), hand-off
internal/tui/home/        picker, add-connection form
internal/tui/workspace/   the workspace shell: tabs, header, message routing
internal/tui/session/     lazily opened backend, per-view request slots, auto-refresh
internal/tui/sqlws/       tables, dataview, recordview, ddlview, query, export, activity, info
internal/tui/redisws/     keys, tree, value, console, reply, activity, info, bigkeys
internal/tui/kafkaws/     topics, messages, buffer, topicpick, produce, export, groups, reset, brokers
internal/tui/components/  splitlist (list + side panel), grid, filterbar, confirm, form, textview, bars, frame
internal/tui/keys/        global key bindings (also used by the man page)
internal/tui/status/      background check results
internal/tui/theme/       colours, env palette, adaptive colours
internal/handoff/         usql, redis-cli, kcat launchers (temp files, environment)
internal/decode/          shared value decoder (JSON / UTF-8 / hex) and terminal-safe strings
internal/export/          export files (0600, never overwrite, ~ expansion)
internal/history/         per-connection history files
internal/clipboard/       OSC 52 + pbcopy
tools/                    genman (man page), releasetag (release tag check), brewformula (Homebrew tap formula), kafkaseed, redisseed (sample data)
```

### Backend interfaces

The UI depends only on these interfaces; each kind's interface embeds smaller ones, so a feature adds methods without changing the others. The code is the reference for signatures.

| Kind | Interface | Embeds (methods) |
|---|---|---|
| SQL | `sqldb.SQL` | `Browser` (Flavor, DefaultNamespace, Namespaces, Tables, Describe, DDL, Page, OrderIndex), `Querier` (Query), `Admin` (Activity, Cancel, Info), `Completer` (Catalog), Close |
| Redis | `redis.Redis` | `Browser` (Scan, Meta, Value, SetTTL, Delete, SelectDB), `Console` (Check, Exec, Flags, Commands, Subscribe), `Admin` (Nodes, Clients, SlowLog, Latency, KillClient, Info, BigKeys), IsCluster, ReadOnly, DB, Close |
| Kafka | `kafka.Kafka` | `Browser` (Topics, TopicDetail, Resolve, Consume, Produce), `GroupAdmin` (Groups, GroupDetail, PlanReset, ApplyReset), `ClusterAdmin` (Cluster), Close |

- `Consume` returns a record channel and an error channel; it never uses a group id. Redis `Check` turns a console command into a plan (run, blocked, refused, confirm, subscribe, select) so the UI and `Exec` share one policy.
- A workspace tab implements `workspace.Tab` (Key, Update, View, Status, Hints, Help, Capturing, Activate, Deactivate, Cancel); the shell routes each tab's command results back to that tab, so tabs must not use `tea.Sequence`.

### Rules
- All I/O happens in `tea.Cmd`s; `Update` and `View` never block.
- Each request gets a context with `defaults.timeout` (except Query statements, §6.4, and waiting for a keychain prompt); navigating away cancels in-flight requests for that view, and showing it again resumes them.
- Auto-refresh via `tea.Tick`: the next tick is scheduled only after a refresh finished; a refresh slower than the interval doubles it (max 30 s) and the title says `every 6s (slow)`; a hidden tab gets no ticks and refreshes when shown; a failed refresh keeps the last rows; a failed first load does not auto-refresh.
- Errors go to the status bar (and the side panel when tied to a row); the app never panics on backend errors.
- The UI depends only on the interfaces; backends are testable without the TUI.
- Debug log (`--debug`) to `~/.local/state/lode/debug.log`, secrets redacted, no query text, key names or command arguments.

## 9. Testing

- **Unit tests** (`make test`): config, secrets, CLI output; Kafka backend on `franz-go/pkg/kfake` (topics, produce / consume, groups with lag, KIP-848, offset reset rules); Redis backend on `miniredis` (SCAN paging, values, TTL, delete, console policy; a hook records every command sent). miniredis lacks `MEMORY USAGE`, `CLIENT LIST` details and cluster mode — those are covered by integration tests.
- **MCP tests:** `internal/mcpserver` drives the tools through an in-memory MCP client on `sqldbtest.Fake`, `kafkatest.Fake` and the real Redis backend on miniredis; its integration tests run them on the compose services.
- **TUI tests:** `teatest` golden files for every screen (`internal/tui/testdata/*.golden`: ASCII profile, forced dark background, mostly 120×30), plus `TestViewFitsTerminal`, which renders every screen at 80×24, 99×30, 120×30 and 200×50 and asserts every line is exactly the terminal width. UI tests use `sqldbtest.Fake`, `kafkatest.Fake` and the real Redis backend on miniredis.
- **Integration tests** (build tag `integration`, names `TestIntegration*`, `make it`): `testdata/docker-compose.yml` with `postgres:17`, `mysql:8.4`, `mariadb:11.4`, `redis:7.4`, `valkey/valkey:8`, a 3-master Redis cluster and `apache/kafka` (KRaft, single node), on offset localhost ports. `make seed` loads sample data: SQL schemas (`testdata/seed`), Kafka topics and lagging Empty groups (`tools/kafkaseed`), Redis keys of every type including large ones and a stream with a consumer group (`tools/redisseed`). Packages run in parallel against the same services, so test-made objects are named `lode_it_…` / `lode-it…` and checks leave those out.
- **Supported versions:** Postgres 13+, MySQL 8.0+, MariaDB 10.6+, Redis 6.2+ / Valkey 7.2+, Kafka 2.8+. CI runs the versions in the compose file; engine-specific queries say in a comment which versions they were checked against.
- `make ci` runs what CI runs except integration: tidy, vet, lint, test, race, build, cross-compile, govulncheck, the release tag in `RELEASE`, goreleaser check + snapshot, the tap's formula from the snapshot. Details in [docs/development.md](docs/development.md).

## 10. History

lode v1 was built in eight milestones, one pull request each, by a coding agent working from this spec and a brief per milestone:

| # | Scope |
|---|---|
| M1 | Config, secrets, `lode ls` / `lode check`, home picker with live status, theme, header, help overlay |
| M2 | SQL Tables tab + Data view + record view |
| M3 | Query tab: editor, grid, cancel, history, CSV / JSON export |
| M4 | Kafka Topics + Messages (all start positions, follow, filter, decode, export) + produce |
| M5 | Groups tab with lag + reset wizard |
| M6 | Redis: Keys tab (SCAN, tree view, type-aware side panel, value view) + Console (flag checks, pub/sub) |
| M7 | Activity and Info tabs for SQL and Redis (incl. slowlog, big keys); Brokers tab; `ctrl+o` switcher; usql / redis-cli / kcat hand-off; read-only end to end |
| M8 | goreleaser, Homebrew formula, README with GIF (vhs), man page — released as v0.1.0 |

Since then lode changes one pull request at a time (§12). The milestone briefs, the original spec and the list of later changes by release are in [docs/history/](docs/history/).

## 11. Acceptance checks

What must stay true. Each check names the tests that keep it; a change that breaks one is a regression.

- `lode` opens the picker at once; unreachable hosts don't block the UI — checks run in the background with a timeout (tests use a closed port and a listener that never answers).
- Postgres / MySQL / MariaDB show Tables / Query / Activity / Info; Redis Keys / Console / Activity / Info; Kafka Topics / Messages / Groups / Brokers — `TestOpenWorkspaceTabsPerKind`, a golden per tab.
- Browsing Redis keys never issues `KEYS` and never blocks the server — `INFO commandstats` before and after browsing and big keys in `internal/backend/redis` integration tests (seeded keys, not 1M).
- On a read-only Redis connection, `SET`, `DEL` and `FLUSHDB` are refused in the Console before reaching the server — `TestIntegrationReadOnlyConsole`, `TestIntegrationReadOnlyRedis` (Redis, Valkey, cluster).
- Switching between two open connections with `ctrl+o` keeps each workspace's state — `TestSwitcherKeepsWorkspaceState`.
- A 50-column, 1,000-row result scrolls smoothly; the record view shows full values — grid and record view tests.
- A long query can be cancelled with `ctrl+c` and the database shows it cancelled — `TestIntegrationQueryCancel`, `TestIntegrationReadCancel`.
- Message browsing creates no consumer group — `TestIntegrationBrowseAndProduce`, the kfake tests.
- Timestamp start position `-15m` lands on the right offsets per partition — `TestResolveStartPositions` and the integration read.
- Offset reset refuses a non-Empty group and shows a correct dry run for an Empty one — `TestIntegrationResetRefusesNonEmptyGroup`, `TestIntegrationResetEmptyGroup`, the reset goldens.
- Over MCP every connection is read-only, also with `readonly: false`: writes are refused before reaching the server or by the server's read-only session, and reading Kafka creates no group — `TestOpensReadOnly`, `TestSQLQueryRefusesWrites`, `TestSQLExplainRefusesWrites`, `TestRedisCommandRefusesWrites`, `TestIntegrationMCPSQLReadOnly`, `TestIntegrationMCPRedisReadOnly`, `TestIntegrationMCPKafka`.
- Over MCP a jq program sees only its message (no environment, input, files or stderr) and ends with the read — `TestJQSeesOnlyItsInput`, `TestJQStopsWithTheRead`, `TestKafkaJQTimeout`.
- Over MCP only connections with `mcp: true` are served, also when others are named, `env: prod` ones included — `TestSelect`, `TestListConnections`, `TestMCPKey`, `TestRunMCPNotOptedIn`.
- On an `env: prod` connection: red header, `READ-ONLY` badge, write SQL rejected by the server, produce / reset / kill / delete unavailable and refused by the backend, usql hand-off also read-only — `TestIntegrationReadOnlySQL`, `TestIntegrationReadOnlyRedis`, `TestIntegrationReadOnlyKafka`, the read-only goldens, the hand-off tests.
- A merge key cannot override an entry's own keys, so an explicit `env: prod`, `readonly: true` or `mcp: false` holds wherever `<<:` stands — `TestMergeKeyCannotDropProd`, `TestMergeKeys`, `TestAnchoredTemplates`.
- No secret appears in `ps`, logs, history files or the UI — hand-off tests assert argv, environment and temporary files; history and debug-log tests; `secret.Value` redaction tests.
- Every screen fits the terminal from 80×24 up — `TestViewFitsTerminal`.
- Works in macOS Terminal, iTerm2, Ghostty and WezTerm, light and dark themes, ≥ 80×24 — **manual**: the checklist in [docs/development.md](docs/development.md#manual-check-terminals-and-themes).

## 12. Changing lode

- **This file describes lode as it is.** A change in behaviour — a key, a screen, a rule, a default — updates the relevant section here in the same pull request. Choices this file does not need to carry go to `docs/decisions.md`, in a new section at the end.
- Where this spec is silent, pick the simplest behaviour consistent with the rest of lode (and witr's style) and record the decision in `docs/decisions.md` rather than stopping to ask.
- Keep the safety rules (§7) and the acceptance checks (§11). A change that touches read-only mode or secrets comes with tests that show writes are still refused and secrets still never reach logs, history, the screen or argv.
- Prefer small, composable components (`splitlist`, `grid`, `confirm`, `form`) reused across tabs over per-tab custom widgets.
- Keep engine-specific SQL in the dialect files only, with each query in a named constant and a comment saying which versions it was checked against.
- New dependencies only for a clear reason (§3), recorded in `docs/decisions.md`.
- Scope beyond §2 ("not supported yet") starts with an issue, so the change is agreed before it is built.

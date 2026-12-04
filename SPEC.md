# lode — terminal UI for MySQL, MariaDB, Postgres, Redis and Kafka

## 1. Summary

A single-binary terminal dashboard (macOS first, Linux second) for day-to-day work with **MySQL, MariaDB, PostgreSQL, Redis (and Valkey) and Apache Kafka**.
Visual and interaction reference: [witr](https://github.com/pranshuparmar/witr) — tabs, a filterable list with a side detail panel, live auto-refresh, mouse support, adaptive light/dark theme, plus a plain CLI mode.

The key idea: **pick a connection first, then get a workspace built for that connection type.** SQL databases, Redis and Kafka clusters each have their own tabs, actions and side panels.

`usql`, `redis-cli` and `kcat` are not dependencies. If they are installed, lode offers them as escape hatches (hand the terminal to them on the current connection, return to the dashboard when they exit).

## 2. Goals / non-goals

**Goals (v1)**
- One YAML config listing every DB and Kafka cluster.
- Connection picker home screen → type-specific workspace.
- SQL: browse schema, preview data, run queries, view results, export CSV, watch and cancel running sessions.
- Redis: browse keys safely (SCAN, never KEYS), inspect values of every type, run commands in a console, watch clients, slowlog and memory.
- Kafka: browse topics and partitions, read messages (from newest / oldest / offset / timestamp, live tail), produce, watch consumer-group lag, reset offsets safely.
- Safe by default with production: read-only mode, environment colouring, confirmations.
- Fast: open to usable screen < 300 ms locally; every network call async with a spinner and a timeout.

**Non-goals (v1)** — design must not block adding them later
- Inline editing of table rows, migrations, ER diagrams.
- SSH tunnels / bastions (v2).
- Schema Registry, Avro / Protobuf decoding (v2).
- Redis Sentinel and ElastiCache IAM auth (v2); editing Redis values in a form (use the Console instead).
- Other backends (MongoDB, ClickHouse…) — but backends must be pluggable by `type`.
- Running multi-statement scripts with per-statement result tabs.

## 3. Tech stack

| Concern | Choice |
|---|---|
| Language | Go (latest stable), `CGO_ENABLED=0` |
| TUI | `charmbracelet/bubbletea` v1.3.x + `bubbles` + `lipgloss` (same as witr) |
| MySQL / MariaDB | `github.com/go-sql-driver/mysql` |
| PostgreSQL | `github.com/jackc/pgx/v5` |
| Redis / Valkey | `github.com/redis/go-redis/v9` (`UniversalClient` for standalone + cluster); `github.com/alicebob/miniredis/v2` for tests |
| Kafka | `github.com/twmb/franz-go` (`kgo`, `kadm`, `sasl/*`, `pkg/kfake` for tests) |
| Config | `github.com/goccy/go-yaml` |
| Clipboard | OSC 52 escape sequence, fallback `pbcopy` |
| TUI tests | `github.com/charmbracelet/x/exp/teatest` |
| Release | goreleaser → darwin/arm64, darwin/amd64, linux/amd64, linux/arm64; own Homebrew tap |

Keep the dependency list minimal; justify anything beyond this table.

## 4. Configuration

Path: `$LODE_CONFIG` → `~/.config/lode/config.yaml`. `--config` flag overrides both.

```yaml
defaults:
  query_row_limit: 1000
  timeout: 5s
  refresh: 3s

connections:
  - name: orders-prod
    type: postgres                    # postgres | mysql | mariadb | redis | kafka
    url: postgres://app@orders.xxxx.eu-central-1.rds.amazonaws.com:5432/orders?sslmode=require
    password: keychain:lode/orders-prod
    env: prod                         # local | dev | stage | prod  (colours the header)
    # readonly defaults to true when env: prod; set readonly: false explicitly to allow writes

  - name: billing-dev
    type: mariadb
    url: mariadb://billing@10.0.3.12:3306/billing
    password: env:BILLING_DB_PASSWORD
    env: dev

  - name: local-mysql
    type: mysql
    url: mysql://root@127.0.0.1:3306/app
    password: cmd:op read op://dev/local-mysql/password
    env: local

  - name: cache-prod
    type: redis
    url: rediss://default@cache.xxxx.euc1.cache.amazonaws.com:6379/0   # rediss:// = TLS
    password: keychain:lode/cache-prod
    mode: cluster                     # standalone (default) | cluster
    env: prod

  - name: redis-local
    type: redis
    url: redis://127.0.0.1:6379/0
    env: local

  - name: events-msk
    type: kafka
    brokers: [b-1.events.xxxx.kafka.eu-central-1.amazonaws.com:9098]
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

**Rules**
- SQL connections use URLs with `dburl`-style schemes (`postgres://`, `mysql://`, `mariadb://`), the same form `usql` accepts, so hand-off is trivial.
- Password sources: `keychain:<service>/<account>` (shell out to `/usr/bin/security find-generic-password -s <service> -a <account> -w`), `env:<VAR>`, `cmd:<shell command>` (stdout, trimmed). A plain-text password is allowed but triggers a warning in `lode check` and on the home screen.
- Secrets are resolved lazily (on connect), never logged, never shown in the UI, never placed in process argv.
- Validate on load; show config errors on the home screen instead of exiting (the user can still open valid connections).
- Kafka SASL `plain` / `scram-*` use `username` + `password` (same password sources).
- User names take the same sources, or a plain name: `sasl.username` for Kafka; for SQL and Redis an optional `username:` key replaces the user in the URL (setting both is an error). They are resolved on connect with the password but are not secrets: the UI shows the source, and the resolved name may appear in server errors and hand-off arguments.
- Redis: `redis://` or `rediss://` (TLS) URL; username in the URL is the ACL user (`default` if omitted); path is the DB number. `mode: cluster` takes the URL host as the seed node and discovers the rest; DB is always 0 in cluster mode.

## 5. CLI

```
lode                         # home: connection picker
lode <name>                  # open a connection directly
lode <name> --tab groups     # open a specific tab
lode ls                      # list connections (name, type, env, readonly)
lode check [name...]         # connect + ping each, print table, exit 1 on any failure
lode config path | edit      # print path / open in $EDITOR
lode version
```

## 6. UX

### 6.1 Global layout

```
┌ header: ● orders-prod  postgres 16.4  PROD  READ-ONLY ───────── 1 Tables 2 Query 3 Activity 4 Info ┐
│ main list (filterable)                       │ side panel (details of highlighted row)              │
│                                              │                                                      │
└ status bar: last action / error · spinner · elapsed · context key hints ──────────────────────────────┘
```

- Header background by env: `prod` red, `stage` amber, `dev` blue, `local` neutral. `READ-ONLY` badge when read-only.
- Side panel takes ~40% width; auto-hides below 100 columns; `v` toggles it.
- Adaptive colours (`lipgloss.AdaptiveColor`) for light and dark terminals.
- Mouse: click a row to select, click a tab to switch, wheel scrolls, click a column header to sort.
- Every list supports `/` filter (substring, case-insensitive, `esc` clears) and column sorting (`<` `>` cycle sort column, `S` toggles direction).

### 6.2 Global keys

| Key | Action |
|---|---|
| `1`–`4`, `tab` / `shift+tab` | Switch tab |
| `↑↓` / `jk`, `pgup/pgdn`, `g` / `G` | Move |
| `enter` | Open / drill in |
| `esc` | Back / clear filter / leave editor focus |
| `/` | Filter current list |
| `r` | Refresh now |
| `y` | Copy highlighted value / name |
| `ctrl+o` | Quick-switch connection (fuzzy overlay) |
| `h` | Go to home (connection picker) |
| `?` | Context help overlay (keys for the current tab) |
| `ctrl+c` | Cancel the running operation; if nothing is running, quit |
| `q` | Quit (when not typing) |

**Focus rule:** when a text input (query editor, produce form, filter) has focus, all plain keys go to it; only `esc`, `ctrl+…` and `F`-keys are handled globally.

### 6.3 Home — connection picker

```
 lode                                                     8 connections · 1 config warning
┌ Connections ───────────────────────────────┬ orders-prod ──────────────────────────────┐
│ / filter                                   │ type      postgres                        │
│ SQL                                        │ host      orders.xxxx.rds.amazonaws.com   │
│ ▸ ● orders-prod     postgres   PROD  RO    │ database  orders                          │
│   ● billing-dev     mariadb    DEV         │ env       prod (read-only)                │
│   ○ local-mysql     mysql      LOCAL       │ status    ● ok  16.4  23 ms               │
│ REDIS                                      │ password  keychain:lode/orders-prod        │
│   ● cache-prod      redis ⎈    PROD  RO    │                                           │
│   ● redis-local     redis      LOCAL       │                                           │
│ KAFKA                                      │                                           │
│   ● events-msk      kafka      PROD  RO    │                                           │
│   ✕ kafka-local     kafka      LOCAL       │ enter open · c check · e edit config      │
└────────────────────────────────────────────┴───────────────────────────────────────────┘
```

- Grouped by kind (SQL, Redis, Kafka); `⎈` marks Redis cluster mode. Status dot: `●` reachable, `✕` failed (error in side panel), `○` not checked.
- Checks run in the background on start (parallel, with timeout) and on `c`.
- `enter` opens the workspace. Opened workspaces stay alive in memory until quit, so `ctrl+o` back and forth is instant and keeps tab state (selection, query text, message buffer).

### 6.4 SQL workspace (postgres, mysql, mariadb)

Same four tabs for all three engines; engine differences live in the backend dialect.

**Namespace selector:** Postgres lists `schema.table` within the URL's database, with a schema selector (`s` cycles, default `public`, `*` = all non-system schemas). MySQL/MariaDB list `database.table` with a database selector (default from URL, `*` = all non-system databases). Hide system schemas/databases unless `a` toggles them (like witr's `a`).

**Tab 1 — Tables**

```
┌ public · 42 tables ───────────────────────┬ public.orders ───────────────────────────┐
│ / filter                                  │ COLUMNS                                   │
│ name           kind   rows≈   size        │ id          bigint       PK               │
│ ▸ orders       table  1.2M    840 MB      │ user_id     bigint       not null  ix     │
│   order_items  table  4.8M    2.1 GB      │ status      text         not null         │
│   payments     table  900K    310 MB      │ created_at  timestamptz  default now()    │
│   v_daily      view   –       –           │ INDEXES                                   │
│                                           │ orders_pkey  (id)  unique                 │
│                                           │ orders_user_id_idx  (user_id)             │
└───────────────────────────────────────────┴───────────────────────────────────────────┘
 enter preview · d DDL · u usql · y copy name · a system schemas
```

- Row counts are estimates (`pg_class.reltuples`, `information_schema.TABLES.TABLE_ROWS`), labelled `≈`.
- Side panel: columns (name, type, nullability, default, key), indexes, foreign keys (out and in), total size.
- `enter` → **Data view** (full screen): `SELECT * … LIMIT 100`, `n`/`N` next/previous page (keyset when PK exists, else OFFSET), uses the same result grid as the Query tab.
- `d` → DDL: `SHOW CREATE TABLE` for MySQL/MariaDB; for Postgres show column + index + constraint definitions (`pg_get_indexdef`, `pg_get_constraintdef`), clearly labelled as reconstructed.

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
 ctrl+r run · ctrl+p/n history · esc results · enter row view · e export csv/json
```

- Editor (bubbles `textarea`) on top, result grid below; `esc` moves focus editor → grid, `i` returns to the editor.
- `ctrl+r` runs the whole buffer as one statement. Execution is cancellable (`ctrl+c` cancels the context → driver cancels the query).
- Results capped at `query_row_limit`; status bar says "showing first 1000 rows" when capped.
- Non-row statements show "N rows affected".
- Grid: horizontal + vertical scroll, column width auto-fit with a max (truncate with `…`), NULL rendered dim as `NULL`.
- `enter` on a row → **record view**: vertical `column: value` list, full values, JSON pretty-printed. Essential for wide tables.
- `e` export current result (path prompt with a format choice, `tab` cycles CSV / JSON lines / JSON; default `~/Downloads/<conn>-<timestamp>.csv`, the extension follows the format). `e` starts at the last format used, `E` at JSON lines.
- History: per connection, persisted to `~/.local/state/lode/history/<conn>.sql`, last 500 entries.

**Tab 3 — Activity** (auto-refresh every `refresh`, like witr's processes tab)

- Postgres: `pg_stat_activity` (excluding own backend); MySQL/MariaDB: `information_schema.PROCESSLIST`.
- Columns: id/pid, user, db, client, state, duration (sorted desc by default), query (truncated).
- Side panel: full query text, wait event / state info, transaction start.
- `a` toggles idle sessions.
- `x` cancel query (`pg_cancel_backend` / `KILL QUERY`), `X` terminate session (`pg_terminate_backend` / `KILL`). Both ask for confirmation; both disabled in read-only.

**Tab 4 — Info**

- Server version, uptime, current / max connections, database sizes (top 10), key settings (Postgres: `max_connections`, `shared_buffers`, `work_mem`, `statement_timeout`; MySQL/MariaDB: `max_connections`, `innodb_buffer_pool_size`, `long_query_time`, `sql_mode`), replication role if cheaply available.

### 6.5 Redis workspace (Redis 6.2+, Valkey 7.2+; standalone and cluster)

Header shows the current DB (`db0`) and mode. `D` switches DB (0–15) in standalone mode; not available in cluster mode.

**Tab 1 — Keys**

```
┌ keys · match user:* · 2,140 scanned ───────┬ user:88213:session ── hash · TTL 23m ──────┐
│ / match pattern (glob)                     │ field        value                        │
│ key                   type    TTL    size  │ user_id      88213                        │
│ ▸ user:88213:session  hash    23m    412B  │ created      2026-11-30T17:58:02Z         │
│   user:88213:cart     string  –      2.1K  │ device       ios                          │
│   user:88210:feed     zset    1h     18K   │ ip           10.0.4.17                    │
│   user:88199:events   stream  –      1.2M  │                                           │
└────────────────────────────────────────────┴───────────────────────────────────────────┘
 enter full value · t tree/flat · T set TTL · x delete · y copy key · u redis-cli
```

- **Never use `KEYS`.** Load keys with `SCAN … MATCH <pattern> COUNT 500`, page by page as the user scrolls, up to a cap of 10,000 keys per search (configurable) with a "scan more" prompt at the cap. In cluster mode, SCAN every master and merge.
- In this tab `/` sets the server-side MATCH glob (default `*`), unlike the substring filter elsewhere; the status bar shows the active pattern and how many keys were scanned.
- For visible rows only, fetch `TYPE`, `PTTL` and `MEMORY USAGE … SAMPLES 0` in one pipeline; rows scrolled out of view are not refreshed.
- `t` toggles a tree view grouped by the `:` separator (configurable), with key counts per branch, like RedisInsight.
- Side panel renders by type (first 100 items, with a count of the total):
  - string → JSON pretty-printed / UTF-8 text / hex dump (same decoder as Kafka messages)
  - hash → field/value table (`HSCAN`)
  - list → index/value (`LRANGE 0 99`), total from `LLEN`
  - set → members (`SSCAN`), total from `SCARD`
  - zset → member/score (`ZRANGE … WITHSCORES`), total from `ZCARD`
  - stream → last 50 entries (`XREVRANGE`) plus consumer groups with pending count and lag (`XINFO GROUPS`)
  - ReJSON (if the module is loaded) → `JSON.GET` pretty-printed
- `enter` → full-screen value view with paging for large collections (`HSCAN` / `SSCAN` / `ZSCAN` cursors, `LRANGE` windows, `XRANGE` pages).
- `T` set or remove TTL, `x` delete key (`UNLINK`, confirm). Both disabled in read-only.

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

- redis-cli-like single-line input with scrollback, command history (persisted per connection, mode 0600) and `tab` completion of command names (from `COMMAND`).
- Replies rendered like redis-cli (RESP3 types: maps, sets, doubles, nulls); long replies are truncated with "N more…" and can be opened in the full-screen value view.
- `SUBSCRIBE` / `PSUBSCRIBE` / `SSUBSCRIBE` switch the console into a streaming view of messages (channel, time, decoded payload) until `esc`, which unsubscribes.
- **Blocked always** (with an explanation): `MONITOR` (too heavy for production; use redis-cli via `u` if really needed), `SHUTDOWN`, `DEBUG`, and `KEYS` (suggest the Keys tab, which uses SCAN).
- **Confirmation required** (typed connection name on `env: prod`): `FLUSHDB`, `FLUSHALL`, `CONFIG SET`, `CLIENT KILL`, `SCRIPT FLUSH`, `FUNCTION FLUSH`.
- **Read-only:** before running, look up the command's flags via `COMMAND INFO` (cache them per connection) and refuse anything flagged `write`, `admin` or `dangerous`.

**Tab 3 — Activity** (auto-refresh)

- Default view: `CLIENT LIST` — id, addr, name, lib, db, age, idle, last command. Sorted by idle ascending (busiest first); `a` toggles hiding idle > 60 s.
- Side panel: all fields of the selected client.
- `s` switches to **slowlog**: `SLOWLOG GET 128` — time, duration, command (truncated), client; side panel shows the full command. `L` toggles to `LATENCY LATEST` where available.
- `x` kill client (`CLIENT KILL ID`, confirm); disabled in read-only.
- In cluster mode, a node selector (`n`) chooses which node's clients / slowlog to show (default: all, merged, with a node column).

**Tab 4 — Info**

- Version, mode (standalone / cluster with node list and slot ranges), role and replicas, uptime.
- Memory: `used_memory_human`, `maxmemory` and `maxmemory-policy`, fragmentation ratio, a usage bar.
- Throughput: `instantaneous_ops_per_sec`, connected / blocked clients, hit ratio = `keyspace_hits / (keyspace_hits + keyspace_misses)`, evicted and expired keys.
- Keyspace per DB: keys, keys with expiry, average TTL.
- Persistence: RDB last save and status, AOF enabled and status.
- **Big keys** (on demand, `b`): sampled SCAN over up to N keys (default 50,000) with `MEMORY USAGE`, showing the top 20 by size. Progress is shown; it can be cancelled; it is rate-limited so it doesn't load production.

### 6.6 Kafka workspace

**Tab 1 — Topics**

```
┌ topics · 37 ───────────────────────────────────────┬ orders.events ──────────────────────────┐
│ / filter                                           │ partitions 12 · RF 3 · cleanup delete    │
│ name              parts  RF  messages≈  retention  │ retention.ms 604800000 (7d)              │
│ ▸ orders.events     12    3     48.2M   7d         │ p  leader  replicas  isr    low    high  │
│   payments.events    6    3      3.1M   7d         │ 0  1       1,2,3     1,2,3  0      4.1M  │
│   users.cdc          3    3    902.4K   compact    │ 1  2       2,3,1     2,3,1  0      4.0M  │
└────────────────────────────────────────────────────┴──────────────────────────────────────────┘
 enter messages · p produce · k kcat · a internal topics
```

- Messages ≈ Σ(high − low watermark) over partitions.
- Internal topics (`__consumer_offsets`, `_schemas`, …) hidden; `a` toggles.
- Side panel: partition table (leader, replicas, ISR, under-replicated highlighted), non-default topic configs.
- `enter` → Messages tab for this topic.

**Tab 2 — Messages** (for the selected topic)

```
┌ orders.events · from: newest · following ● · 1,204 buffered ┬ p3 @ 4123987 ──────────────┐
│ / filter key/value                                          │ time   2026-11-30 18:24:51 │
│ p  offset    time      key           value                  │ key    order-88213         │
│ ▸ 3  4123987  18:24:51  order-88213  {"type":"paid","amo…   │ headers                    │
│   7  4098112  18:24:50  order-88211  {"type":"created",…    │   trace-id  9f2c…          │
│   1  4130021  18:24:50  order-88210  {"type":"created",…    │ value                      │
│                                                             │ {                          │
│                                                             │   "type": "paid",          │
│                                                             │   "amount": 129.90         │
└─────────────────────────────────────────────────────────────┴────────────────────────────┘
 f follow · o start position · P partition · e export · y copy value · k kcat
```

- **Never joins a consumer group or commits offsets.** Use direct partition assignment (`kgo.ConsumePartitions`) so browsing has zero side effects on the cluster.
- Start position (`o`): `newest` (tail; default), `newest − N` per partition, `oldest`, exact `offset` (with partition), `timestamp` (absolute or relative such as `-15m`, `-2h`; resolved via ListOffsets by timestamp).
- `P` partition filter: all or one.
- `f` follow on/off (live tail); `space` pauses rendering without dropping messages.
- `/` filter: substring on key or value; prefix `re:` for regex. Applied client-side to the buffer.
- Buffer: ring of 5,000 messages (configurable); oldest dropped with a status-bar note.
- Decoding of key and value: valid JSON → pretty-printed in the side panel and compact in the list; valid UTF-8 → text; otherwise hex dump preview.
- `e` export the filtered buffer as JSON lines (partition, offset, timestamp, key, value, headers).
- `p` → produce form (also from Topics): key, value (multi-line), headers (`k=v` per line), optional partition. Shows the resulting partition/offset. Disabled in read-only.

**Tab 3 — Groups** (auto-refresh)

```
┌ consumer groups · 14 ─────────────────────────────────────┬ billing-consumer ─────────────────────┐
│ / filter                                                  │ state Stable · 3 members              │
│ group               state    members  topics  lag ▼       │ topic            p  committed  end    lag   │
│ ▸ billing-consumer  Stable   3        1       182,331     │ payments.events  0  1.02M     1.08M  60.1K  │
│   orders-indexer    Stable   6        2       1,204       │ payments.events  1  1.01M     1.07M  61.0K  │
│   old-reporting     Empty    0        1       9.8M        │ …                                       │
└───────────────────────────────────────────────────────────┴───────────────────────────────────────┘
 enter details · o reset offsets · a show empty/dead
```

- Lag = end offset − committed offset per partition (partitions without commits shown as `–`, not 0).
- Sorted by total lag desc; lag trend indicator (`↑` / `↓` / `=`) compared with the previous refresh.
- Side panel: per topic-partition committed, end, lag, assigned member / client id / host.
- `o` **reset offsets wizard** (disabled in read-only):
  1. Scope: all topics of the group or one topic; all partitions or one.
  2. Target: `earliest`, `latest`, `timestamp`, `offset`, `shift ±N`.
  3. Dry-run table: partition, current → new, delta.
  4. Confirm by typing the group name.
  - Refuse unless the group state is `Empty` (Kafka requirement) and explain why.

**Tab 4 — Brokers**

- Cluster ID, controller, Kafka version where available, broker list (id, host:port, rack), under-replicated partition count across the cluster.

### 6.7 Hand-off to external tools

| Key | Tool | Behaviour |
|---|---|---|
| `u` (SQL workspace) | `usql` | `tea.ExecProcess` with the connection URL; dashboard resumes when usql exits |
| `u` (Redis workspace) | `redis-cli` (or `valkey-cli`) | Opens on the current host / DB (`-c` in cluster mode, `--tls` for `rediss://`); password passed via the `REDISCLI_AUTH` environment variable |
| `k` (Kafka Topics / Messages) | `kcat` | Opens `kcat -C -t <topic>` with the current start position |

- If the binary isn't on PATH, show `install with: brew install usql` (or `redis`, `kcat`) in the status bar instead.
- **Never put secrets in argv.** For kcat write a temporary `-F` config file (mode 0600, removed on exit) with broker and SASL/TLS settings. For usql prefer its passfile / environment support; only fall back to a password in the URL if there is no alternative, and document it.
- Read-only must carry over to usql (see 7.1 session parameters in the URL).

## 7. Safety

### 7.1 Read-only mode
- Defaults: `true` when `env: prod`, `false` otherwise; explicit `readonly:` always wins.
- **Postgres:** set `default_transaction_read_only=on` as a startup parameter (URL `options=-c default_transaction_read_only=on`).
- **MySQL:** session variable `transaction_read_only=1` (go-sql-driver treats unknown DSN params as system variables).
- **MariaDB:** `tx_read_only=1` (MariaDB name for the same variable).
- **Redis:** there is no server-side read-only session, so lode enforces it in the Console via `COMMAND INFO` flags (see 6.5) and hides key actions. The real protection is an ACL user without write permissions (e.g. `+@read -@write -@dangerous`); the README should show how to create one.
- **Redis hand-off:** redis-cli cannot be made read-only by lode. On read-only connections, show a one-line warning before opening it ("redis-cli is not read-only — use a read-only ACL user").
- UI-level: write actions (kill/cancel sessions, kill clients, delete keys, set TTL, produce, offset reset) hidden from hints and refused with a status-bar explanation.
- Docs must state that the real protection is a read-only DB user / Kafka ACL; lode read-only mode is a guardrail.

### 7.2 Confirmations
- Destructive actions confirm with a dialog; offset reset and terminating sessions on `prod` require typing the target name.
- Running a non-`SELECT` statement on an `env: prod` connection that is not read-only asks for confirmation first.

### 7.3 Secrets
- Never logged, never rendered, never written to history, never in argv. History files are mode 0600.

## 8. Architecture

```
cmd/lode/main.go
internal/config/          load, defaults, validation, env → readonly resolution
internal/secret/          keychain:, env:, cmd: resolvers
internal/backend/backend.go     Kind, Open(conn) dispatch by type
internal/backend/sqldb/         SQL interface + dialects
    sqldb.go  postgres.go  mysql.go (mysql + mariadb, with flavour switches)
internal/backend/redis/         go-redis wrapper (standalone + cluster), command-flag cache
internal/backend/kafka/         franz-go wrapper
internal/tui/app.go       root model: home | workspace stack, overlays (help, switcher, confirm)
internal/tui/home/
internal/tui/sqlws/       tables.go  query.go  activity.go  info.go  dataview.go  recordview.go
internal/tui/redisws/     keys.go  valueview.go  console.go  activity.go  info.go  bigkeys.go
internal/tui/kafkaws/     topics.go  messages.go  groups.go  brokers.go  produce.go  reset.go
internal/tui/components/  splitlist (list + side panel), grid, filterbar, statusbar, header, tabs,
                          confirm, form, help, spinner
internal/tui/theme/       colours, env palette, adaptive colours
internal/handoff/         usql, redis-cli, kcat launchers (temp config files, env)
internal/decode/          shared value decoder (JSON / UTF-8 / hex) for Kafka and Redis
internal/cli/             ls, check, config subcommands
```

### Backend interfaces (sketch)

```go
type SQL interface {
    Info(ctx context.Context) (ServerInfo, error)
    Namespaces(ctx context.Context, includeSystem bool) ([]string, error) // pg schemas / mysql databases
    Tables(ctx context.Context, ns string) ([]Table, error)
    Describe(ctx context.Context, ns, table string) (TableDetail, error)
    DDL(ctx context.Context, ns, table string) (string, error)
    Query(ctx context.Context, sql string, limit int) (*ResultSet, error)
    Page(ctx context.Context, ns, table string, after PageCursor, size int) (*ResultSet, PageCursor, error)
    Activity(ctx context.Context, includeIdle bool) ([]Session, error)
    Cancel(ctx context.Context, id string, terminate bool) error
    Close() error
}

type Redis interface {
    Info(ctx context.Context) (RedisInfo, error)                 // parsed INFO + cluster topology
    Scan(ctx context.Context, cur ScanCursor, match string, count int) ([]string, ScanCursor, error) // merges cluster masters
    Meta(ctx context.Context, keys []string) ([]KeyMeta, error)  // TYPE, PTTL, MEMORY USAGE, pipelined
    Value(ctx context.Context, key string, page ValuePage) (Value, ValuePage, error) // type-aware, paged
    Exec(ctx context.Context, args []string) (Reply, error)      // console; caller checks Flags first
    Flags(ctx context.Context, cmd string) (CommandFlags, error) // cached COMMAND INFO
    Subscribe(ctx context.Context, kind SubKind, channels []string) (<-chan PubSubMsg, error)
    Clients(ctx context.Context, node string) ([]Client, error)
    SlowLog(ctx context.Context, node string, n int) ([]SlowEntry, error)
    KillClient(ctx context.Context, node, id string) error
    SetTTL(ctx context.Context, key string, ttl time.Duration) error // ttl 0 = PERSIST
    Delete(ctx context.Context, key string) error                    // UNLINK
    SelectDB(ctx context.Context, db int) error                      // standalone only
    Close() error
}

type Kafka interface {
    Cluster(ctx context.Context) (ClusterInfo, error)
    Topics(ctx context.Context, includeInternal bool) ([]Topic, error)
    TopicDetail(ctx context.Context, name string) (TopicDetail, error)
    Consume(ctx context.Context, spec ConsumeSpec) (<-chan Record, <-chan error) // no group, no commits
    Produce(ctx context.Context, rec ProduceRecord) (Produced, error)
    Groups(ctx context.Context) ([]GroupSummary, error)
    GroupDetail(ctx context.Context, id string) (GroupDetail, error)
    PlanReset(ctx context.Context, group string, spec ResetSpec) ([]OffsetChange, error)
    ApplyReset(ctx context.Context, group string, plan []OffsetChange) error
    Close() error
}
```

### Rules
- All I/O happens in `tea.Cmd`s; `Update` and `View` never block.
- Each request gets a context with `defaults.timeout`; navigating away cancels in-flight requests for that view.
- Auto-refresh via `tea.Tick`; back off (double the interval, max 30 s) when a refresh takes longer than the interval, as witr does.
- Errors go to the status bar (and the side panel when tied to a row); the app never panics on backend errors.
- The UI depends only on the interfaces; backends are testable without the TUI.
- Debug log (`--debug`) to `~/.local/state/lode/debug.log`, secrets redacted.

## 9. Testing

- **Kafka backend unit tests:** `franz-go/pkg/kfake` in-process cluster (topics, produce/consume, groups with lag, offset reset rules).
- **Redis backend unit tests:** `miniredis` for SCAN paging, type-aware value reads, TTL, delete, console flag checks. (miniredis lacks `MEMORY USAGE`, `CLIENT LIST` details and cluster mode — cover those in integration tests.)
- **Integration tests** (build tag `integration`): `testdata/docker-compose.yml` with `mysql:8.4`, `mariadb:11.4`, `postgres:17`, `redis:7.4`, `valkey/valkey:8`, a 3-master Redis cluster, and `apache/kafka` (KRaft, single node); `make seed` creates sample schemas and data, Redis keys of every type (including large ones and a stream with a consumer group), Kafka topics and a lagging consumer group.
- **TUI tests:** `teatest` golden-file tests for home → open → each tab, filter, read-only refusal, and the reset wizard dry run.
- **Minimum supported versions** (verify in CI or document): Postgres 13+, MySQL 8.0+, MariaDB 10.6+, Redis 6.2+ / Valkey 7.2+, Kafka 2.8+.
- `make lint` (`golangci-lint`), `make test`, `make it` (integration), `make build`.

## 10. Milestones

| # | Scope | Done when |
|---|---|---|
| M1 | Config, secrets, `lode ls` / `lode check`, home picker with live status, theme, header, help overlay | Can list and ping all connection types from config |
| M2 | SQL Tables tab + Data view + record view | Browse schemas and preview data on all three engines |
| M3 | Query tab: editor, grid, cancel, history, CSV/JSON export | Run, cancel and export queries |
| M4 | Kafka Topics + Messages (all start positions, follow, filter, decode, export) + produce | Tail and inspect messages without creating a consumer group |
| M5 | Groups tab with lag + reset wizard | Reset offsets of an Empty group with dry run + typed confirmation |
| M6 | Redis: Keys tab (SCAN, tree view, type-aware side panel, value view) + Console (flag checks, pub/sub) | Browse and inspect every key type on standalone and cluster |
| M7 | Activity and Info tabs for SQL and Redis (incl. slowlog, big keys); Brokers tab; `ctrl+o` switcher; usql / redis-cli / kcat hand-off; read-only end-to-end | Full feature set; read-only verified on all engines |
| M8 | goreleaser, Homebrew tap, README with GIF (vhs), man page | `brew install` works on macOS arm64 |

## 11. Acceptance checklist (v1)

- [ ] `lode` opens the picker in < 300 ms; unreachable hosts don't block the UI.
- [ ] Opening a Postgres connection shows Tables / Query / Activity / Info; Redis shows Keys / Console / Activity / Info; Kafka shows Topics / Messages / Groups / Brokers.
- [ ] Browsing 1M Redis keys never issues `KEYS` and never blocks the server (verify with `SLOWLOG` / `INFO commandstats`).
- [ ] On a read-only Redis connection, `SET`, `DEL` and `FLUSHDB` are refused in the Console before reaching the server.
- [ ] Switching between two open connections with `ctrl+o` keeps each workspace's state.
- [ ] A 50-column, 1,000-row result scrolls smoothly; record view shows full values.
- [ ] A long query can be cancelled with `ctrl+c` and the DB shows it cancelled.
- [ ] Message browsing creates no consumer group (`kadm` describe shows nothing new).
- [ ] Timestamp start position `-15m` lands on the right offsets per partition.
- [ ] Offset reset refuses a non-Empty group and shows a correct dry run for an Empty one.
- [ ] On an `env: prod` connection: header red, `READ-ONLY` badge, write SQL rejected by the server, produce/reset/kill/delete unavailable, usql hand-off also read-only.
- [ ] No secret appears in `ps`, logs, history files or screenshots of the UI.
- [ ] Works in macOS Terminal, iTerm2, Ghostty and WezTerm, light and dark themes, ≥ 80×24.

## 12. Notes for the implementing agent

- Work milestone by milestone; keep `main` building and tests green after each one; commit per milestone.
- Where this spec is silent, pick the simplest behaviour consistent with witr's style and note the decision in `docs/decisions.md` rather than stopping to ask.
- Prefer small, composable components (`splitlist`, `grid`) reused across tabs over per-tab custom widgets.
- Keep engine-specific SQL in the dialect files only, with each query in a named constant and a comment saying which versions it was checked against.

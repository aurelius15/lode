# lode

[![CI](https://github.com/aurelius15/lode/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/aurelius15/lode/actions/workflows/ci.yml)

One terminal UI for PostgreSQL, MySQL, MariaDB, Redis/Valkey and Apache Kafka: pick a connection and get a workspace built for its type. Made to be safe with production: `env: prod` connections open read-only under a red header, destructive actions ask first, and passwords never reach argv or logs.

![lode: connection picker, Postgres tables and query, Redis key tree, Kafka messages](docs/demo.gif)

- **SQL** (PostgreSQL, MySQL, MariaDB): browse schemas and tables, preview data ordered by any column (lode warns before an order no index serves), run and cancel queries, export CSV / JSON to a file or the clipboard, watch and cancel sessions.
- **Redis / Valkey** (standalone and cluster): browse keys with `SCAN` (never `KEYS`) as a list or a tree, inspect every type, a console with `redis-cli` quoting and pub/sub, clients, slowlog, memory and big keys.
- **Kafka**: topics and partitions, read messages from newest / oldest / an offset / a time and follow them — without a consumer group — produce, consumer-group lag and safe offset resets, brokers.
- **Safe with production**: on read-only connections the database itself refuses SQL writes and lode refuses Redis write commands before sending them; passwords come from the keychain, the environment or a command ([details](#production-safety)).
- **Coding agents**: `lode mcp` serves the connections you opt in to Claude Code or any MCP client, read-only, without handing it a password ([details](#coding-agents-mcp)).
- One binary, macOS and Linux; `usql`, `redis-cli` and `kcat` one key away when installed.

## Compared to other tools

Each of these focuses on SQL, Redis or Kafka; lode puts all three in one tool, with one config and the same production guardrails. What each tool is, as its own README describes it (December 2026):

| Tool | What it is | Where lode differs |
|---|---|---|
| [lazysql](https://github.com/jorgerojas26/lazysql) | A Go TUI for MySQL, PostgreSQL, SQLite, MSSQL and ClickHouse, with a read-only mode | Also Redis and Kafka; read-only is on by default for `env: prod` connections |
| [Harlequin](https://github.com/tconbeer/harlequin) | A SQL IDE for the terminal, in Python: DuckDB and SQLite built in, dozens of databases through adapter plug-ins | One Go binary with its drivers built in; also Redis and Kafka |
| [pgcli](https://github.com/dbcli/pgcli), [mycli](https://github.com/dbcli/mycli) | REPLs for PostgreSQL and MySQL / MariaDB with auto-completion and syntax highlighting | Full screen: tables, data, sessions and server info around a query editor with completion |
| [iredis](https://github.com/laixintao/iredis) | A `redis-cli` alternative with auto-completion and syntax highlighting that guards against dangerous commands such as `KEYS *` | A key list and tree, values by type, clients, slowlog and big keys around the console |
| [kaskade](https://github.com/sauljabin/kaskade) | A Kafka TUI: topic and consumer-group admin, consuming and producing with JSON / Avro / Protobuf and Schema Registry | lode has no Avro, Protobuf or Schema Registry support yet and does not create, edit or delete topics; its Kafka workspace sits next to SQL and Redis |
| [kcat](https://github.com/edenhill/kcat) | A command-line producer and consumer, "a netcat for Kafka" | Interactive; `k` opens kcat at lode's current topic, partition and start position |

## Install

lode runs on macOS and Linux. **Windows** is not supported yet: there are no Windows builds and CI does not test it. If you need it, say so in an [issue](https://github.com/aurelius15/lode/issues).

**Homebrew** (macOS, Linux) — installs the prebuilt binary and the man page from the tap [aurelius15/homebrew-tap](https://github.com/aurelius15/homebrew-tap):

```sh
brew install aurelius15/tap/lode          # latest release, prebuilt
brew install --HEAD aurelius15/tap/lode   # main, built from source with Go
```

**Installed from the old `aurelius15/lode` tap** (this repository, through v0.5.1)? lode moved to `aurelius15/tap`; if `brew update` does not move your install, run `brew uninstall lode && brew untap aurelius15/lode && brew install aurelius15/tap/lode`.

**Go** 1.27.5+:

```sh
go install github.com/aurelius15/lode/cmd/lode@latest
```

**Release archives**: the [latest release](https://github.com/aurelius15/lode/releases/latest) has `lode_<version>_<os>_<arch>.tar.gz` for darwin / linux × arm64 / amd64 and `checksums.txt` (`shasum -a 256 -c checksums.txt --ignore-missing`); put `lode` on your `PATH` (`manpages/lode.1.gz` goes to a `man1` directory). On macOS, a binary downloaded with a browser is quarantined: `xattr -d com.apple.quarantine lode`.

**From a clone**: `make install` (binary and man page under `PREFIX`, default `/usr/local`; needs Go, `CGO_ENABLED=0`).

`lode --version` prints the version, commit and build date; `man lode` has the full reference.

## Quick start

```sh
lode config edit        # create ~/.config/lode/config.yaml from a template, open $EDITOR
lode ls                 # list connections
lode check              # connect + ping all, exit 1 on any failure
lode                    # connection picker; a adds a connection
lode orders-prod --tab query    # open a connection directly, on a tab
```

To add a connection without writing YAML, press `a` on the picker: pick the type, fill in the fields it needs (URL and an optional username, or brokers / TLS / SASL for Kafka), a password source, the env and read-only, then `ctrl+t` to test the connection and `ctrl+s` to append it to the config file. The rest of the file (comments, order, formatting) is left as it is.

The config path is `--config`, else `$LODE_CONFIG`, else `~/.config/lode/config.yaml`:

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
    env: prod                         # local | dev | stage | prod: header colour; prod is read-only

  - name: billing-dev
    type: mariadb
    url: mariadb://billing@10.0.3.12:3306/billing
    password: env:BILLING_DB_PASSWORD
    env: dev

  - name: cache
    type: redis
    url: rediss://default@cache.example.com:6379/0   # rediss:// = TLS; path = DB
    password: cmd:op read op://dev/cache/password
    mode: cluster                     # standalone (default) | cluster

  - name: events
    type: kafka
    brokers: [kafka-1.example.com:9092]
    tls: true
    sasl:
      mechanism: scram-sha-512        # none | plain | scram-sha-256 | scram-sha-512 | aws-msk-iam
      username: env:KAFKA_USER        # a name or a source, like the password
      password: env:KAFKA_PASSWORD
```

Passwords come from `keychain:<service>/<account>` (macOS keychain), `env:<VAR>` or `cmd:<shell command>` (its standard output); they are resolved on connect and never logged, shown, stored in history or passed in another program's arguments. A plain-text password works but `lode check` and the home screen warn about it. User names take the same sources, or a plain name: `sasl.username` for Kafka, and for SQL and Redis an optional `username:` that replaces the user in the URL (not both). They are resolved on connect too, but they are not secrets: the home screen shows the source, and the resolved name can appear in server errors and in a hand-off tool's arguments. Invalid connections show their problems on the home screen; the others still open.

## Keys

Connection picker: `enter` open, `a` add a connection, `c` check, `e` edit the config in `$EDITOR`, `r` reload.

Everywhere: `↑↓` / `jk` move, `enter` open, `esc` back, `/` filter, `<` `>` `S` sort, `v` side panel, `1`–`4` / `tab` tabs, `y` copy, `r` refresh, `ctrl+o` switch connection (open workspaces keep their state), `h` home, `?` help, `q` quit. Each tab shows its keys in the status bar; `?` lists them all.

| Workspace | Tabs and their main keys |
|---|---|
| SQL | **Tables**: `enter` preview (`n`/`N` page, `o`/`O` order by the column ascending / descending, `enter` record), `d` DDL, `s` schema · **Query**: `i` edit, `ctrl+r` run, `tab` / `ctrl+space` complete keywords, tables and columns, `ctrl+c` cancel, `ctrl+p`/`ctrl+n` history, `e` export (CSV, JSON lines or JSON; `ctrl+y` in the dialog copies instead) · **Activity**: `a` idle sessions, `x` cancel query, `X` terminate · **Info** · `u` usql |
| Redis | **Keys**: `/` MATCH glob, `t` tree, `enter` value, `T` TTL, `x` delete, `D` db, `m` scan more · **Console**: `tab` / `ctrl+space` complete commands, subcommands and keys, `↑↓` history, `SUBSCRIBE` until `esc` · **Activity**: `a` idle clients, `s` slowlog, `L` latency, `n` node, `x` kill · **Info**: `b` big keys · `u` redis-cli |
| Kafka | **Topics**: `enter` messages, `p` produce, `a` internal topics · **Messages**: `/` filter on key, value or a header (`trace-id=9f2c`; `re:` regex), `o` start position, `f` follow / stop, `P` partition, `t` topic, `e` export (`ctrl+y` copies) · **Groups**: `enter` details, `o` reset offsets · **Brokers** · `k` kcat |

## Production safety

- Connections with `env: prod` are **read-only** unless `readonly: false` is set; `readonly: true` makes any connection read-only. The header is red on prod and shows `READ-ONLY`.
- Read-only SQL connections set the session read-only on the server (Postgres `default_transaction_read_only`, MySQL `transaction_read_only`, MariaDB `tx_read_only`), so writes are refused by the database itself — also in `usql`.
- Redis has no read-only session: lode checks each console command's `COMMAND` flags and refuses writes, admin and dangerous commands before sending them. `MONITOR`, `SHUTDOWN`, `DEBUG` and `KEYS` are always blocked.
- Write actions — cancelling / terminating sessions, killing clients, deleting keys, setting TTLs, producing, resetting offsets — are hidden and refused on read-only connections; destructive ones ask first, on prod by typing the target's name. On a prod connection that is not read-only, statements other than `SELECT` ask for confirmation.
- Kafka messages are read with direct partition assignment: browsing never joins a consumer group or commits offsets. Offset resets need an Empty group, a dry run and the group's name typed.

lode's read-only mode is a guardrail. **The real protection is a read-only database user, Redis ACL user or Kafka ACL**, e.g. for Redis:

```
ACL SETUSER lode-ro on >choose-a-password ~* &* +@read +@connection -@write -@dangerous
```

(`+@connection` lets lode read `COMMAND` for the flag checks and completion.)

## Hand-off to usql, redis-cli and kcat

`u` hands the terminal to [usql](https://github.com/xo/usql) on SQL connections and to `redis-cli` (or `valkey-cli`) on Redis connections; `k` opens [kcat](https://github.com/edenhill/kcat) on the Kafka Topics and Messages tabs at the current topic, partition and start position. lode resumes when the tool exits. They are optional (`brew install xo/xo/usql redis kcat`); lode says how to install a missing one. Passwords reach them through a temporary file (0600, removed when the tool exits) or one environment variable (`USQL_DSN`, `REDISCLI_AUTH`), never their arguments. Read-only connections stay read-only in usql; redis-cli cannot be made read-only, so lode warns first.

## Coding agents (MCP)

`lode mcp` runs a [Model Context Protocol](https://modelcontextprotocol.io) server on stdin / stdout, so a coding agent can look at your schemas, rows, keys and messages through lode's connections. Add it to Claude Code once:

```sh
claude mcp add --scope user lode -- lode mcp
```

and mark each connection an agent may use with `mcp: true` (none is served without it):

```yaml
  - name: pg-local
    type: postgres
    url: postgres://app@localhost:5432/app
    mcp: true
```

Then ask, for example, "which orders in pg-local have no items?", "why is this query slow on pg-local?" or "what is the lag of the orders-indexer group?". The agent gets 18 tools: `list_connections` and `check_connection`; `sql_list_schemas`, `sql_list_tables`, `sql_describe_table`, `sql_query` and `sql_explain` (a query's plan, with `analyze` its actual rows and times); `redis_scan`, `redis_get`, `redis_command`, `redis_info` and `redis_slowlog`; `kafka_list_topics`, `kafka_describe_topic`, `kafka_read_messages`, `kafka_list_groups`, `kafka_describe_group` and `kafka_brokers`. `kafka_read_messages` takes the Messages tab's filter, so an agent can search a time range for the messages carrying a header such as `trace-id=9f2c`, and a jq program, as `kcat | jq` would: `jq` selects and reshapes messages (`select(.value.status == "FAILED") | {key, id: .value.order_id}`) and `count_by` counts them by a value (`.value.status`), so only what the agent asked for reaches it.

- **Read-only, always**: every connection is opened read-only whatever its `readonly:` says. SQL statements that may write are refused before they are sent (and the session is read-only too), Redis write, admin and dangerous commands are refused, Kafka is read without a consumer group, and no tool writes.
- **Opt-in per connection**: only connections with `mcp: true` are served, prod ones included; `lode ls` shows them in its `MCP` column. `lode mcp pg-local billing-dev` serves just those two; naming one without `mcp: true` is an error. What the agent reads goes to its model provider, so mark only connections whose data may go there.
- **Bounded results**: 100 rows, 100 keys or 20 messages unless the agent asks for more (up to a cap), values cut at 4 KiB, a result at 32 KiB, with a `truncated` flag; `sql_query` and `sql_explain` stop after 30 s.
- **Passwords** are resolved by lode as in the TUI (a keychain or 1Password prompt comes once per connection) and never reach the agent. Use `--config` in the command for another config file; after editing the config, reconnect the server (`/mcp` in Claude Code).

## Files

| Path | What |
|---|---|
| `~/.config/lode/config.yaml` | Config (or `$LODE_CONFIG`, `--config`) |
| `~/.local/state/lode/history/<conn>.sql`, `<conn>.redis` | Query and console history (0600, without statements that carry secrets) |
| `~/.local/state/lode/debug.log` | Debug log with `--debug` (secrets never logged) |

## Troubleshooting

- **A connection fails**: `lode check <name>` prints the error, server version and latency; the home screen shows config problems next to the connection.
- **Something hangs or looks wrong**: run with `--debug` and read `~/.local/state/lode/debug.log` (connections, requests, timings, errors; no secrets).
- **Timeouts on slow networks**: raise `defaults.timeout` (default 5s).
- **Keychain prompts**: macOS asks when lode reads a `keychain:` source: at each connection check (start, `c`, `r`) and, if not cached yet, when a workspace opens; choose "Always Allow" for `security` to stop the prompts.
- **Fixed a secret while lode runs**: press `c` (or `r`): checks read keychain and `cmd:` sources again, and open workspaces that used the old value reconnect. `env:` values only change when lode restarts.
- **Colours**: lode adapts to light and dark terminals; it needs at least 80×24.
- **`u` / `k` say "not installed"**: install the tool (`brew install xo/xo/usql`, `redis`, `kcat`) or put it on `PATH`.
- **MSK IAM**: `aws-msk-iam` uses the AWS profile in `sasl.profile`; kcat hand-off does not support it.

## Try it locally

With Docker, the compose services in `testdata/` and their sample data:

```sh
make build seed                    # build ./lode, start the services, load sample data
export LODE_TEST_PASSWORD=lode-test
./lode --config example.config.yaml               # every engine, all on localhost
./lode --config example.config.yaml pg-prod-sim   # the same Postgres, labelled prod: read-only
```

## Status

Every engine, tab and safety feature in [SPEC.md](SPEC.md) is built. Changes ship as [releases](https://github.com/aurelius15/lode/releases) (the release notes list them); `brew upgrade lode` (or `brew upgrade aurelius15/tap/lode`) picks them up.

Not supported yet: Windows, SSH tunnels, Schema Registry / Avro / Protobuf, Redis Sentinel and ElastiCache IAM auth, Kafka TLS beyond the system roots (CA file, client certificates), editing rows or values in a form, other backends. Ideas and requests are welcome as [issues](https://github.com/aurelius15/lode/issues).

## Development

```sh
make ci                # tidy, vet, lint, test, race, build, cross-compile, govulncheck, goreleaser dry run
make it                # seed testdata/docker-compose.yml and run the integration tests
make man               # manpages/lode.1.gz, generated from the CLI's own definitions
make release-snapshot  # goreleaser: archives and checksums in dist/ (no publishing)
make demo              # re-record docs/demo.gif with vhs
go test ./internal/tui -run Golden -update   # refresh golden files, then read git diff
```

CI runs the same targets on every pull request; the `ci-ok` check gates merges. Contributing: [CONTRIBUTING.md](CONTRIBUTING.md); workflow, CI jobs and conventions: [docs/development.md](docs/development.md); releasing: [docs/releasing.md](docs/releasing.md). [SPEC.md](SPEC.md) describes lode as it is built, and [docs/decisions.md](docs/decisions.md) why; [docs/history/](docs/history/) is how v1 was built. Report security issues privately, as [SECURITY.md](SECURITY.md) describes, not in a public issue.

## License

[MIT](LICENSE)

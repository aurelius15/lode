# Security policy

lode connects to databases, Redis and Kafka with your credentials, often in
production. Please report anything that could leak a credential, bypass
read-only mode or run a write you did not confirm.

## Reporting a vulnerability

Report it privately through
[GitHub's private vulnerability reporting](https://github.com/aurelius15/lode/security/advisories/new)
(*Security → Report a vulnerability*). Do not open a public issue or pull
request for it.

Include the lode version (`lode --version`), the OS, the engine and its
version, and the steps to reproduce. Leave real hosts and passwords out of
the report.

lode has one maintainer, who aims to reply within a week. Once a fix is
released, the advisory is published with credit to you unless you prefer
otherwise.

## Supported versions

Fixes go into the latest release only.

## In scope

- A password or other secret reaching a log, the history files, the
  screen, the clipboard, an export, another program's arguments or a file
  that outlives the hand-off.
- Read-only mode letting a write through: a SQL statement on a read-only
  session, a Redis command the flag checks should refuse, a Kafka write
  or offset reset.
- A destructive action running without the confirmation lode promises.
- `lode mcp` letting any write through (it is read-only whatever the
  config says), serving a connection without `mcp: true` or exposing
  anything of one (its name, its config problems), or putting a
  credential in a tool result.
- Server data (a key name, a message, a value) or a config field that
  makes lode run a command or write a file it should not. A `cmd:`
  password source runs its command by design.

lode's read-only mode is a guardrail; the real protection is a read-only
database user, Redis ACL user or Kafka ACL (see the README). A server that
accepts writes from a user with write grants is not a lode vulnerability.

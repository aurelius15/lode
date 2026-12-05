# History

How lode got to where it is. Nothing here is maintained: these files
describe plans as they stood at the time, and later work changed some of
them. For lode as it is now, read [SPEC.md](../../SPEC.md); for why it is
that way, [decisions.md](../decisions.md).

## v1: eight milestones

lode v1 was built by a coding agent working through the milestones of the
original spec, one pull request each. Every milestone had a brief written
before the work started: scope, what was left out, the definition of done
and, for M7 and M8, the state of the acceptance checklist.

| # | Brief | Scope | PR |
|---|---|---|---|
| M1 | [M1.md](milestones/M1.md) | Config, secrets, `lode ls` / `lode check`, connection picker | #1 |
| M2 | [M2.md](milestones/M2.md) | SQL Tables tab, Data view, record view | #4 |
| M3 | [M3.md](milestones/M3.md) | SQL Query tab: editor, grid, cancel, history, export | #5 |
| M4 | [M4.md](milestones/M4.md) | Kafka Topics and Messages, produce | #7 |
| M5 | [M5.md](milestones/M5.md) | Kafka Groups with lag, offset reset wizard | #8 |
| M6 | [M6.md](milestones/M6.md) | Redis Keys tab and Console | #9 |
| M7 | [M7.md](milestones/M7.md) | Activity / Info / Brokers tabs, `ctrl+o` switcher, hand-off, read-only end to end | #10 |
| M8 | [M8.md](milestones/M8.md) | goreleaser, Homebrew formula, README with GIF, man page | #11 |

M8 was released as v0.1.0. The spec the milestones were built from is
[SPEC.md as first written](https://github.com/aurelius15/lode/blob/66852f3/SPEC.md);
its last version as a plan, with two small amendments (#18, #20), is
[SPEC.md at v0.4.0](https://github.com/aurelius15/lode/blob/v0.4.0/SPEC.md).
After v0.4.0 it was rewritten to describe lode as built.

## After v1

Changes since v0.1.0 were made one pull request at a time, without
milestones or briefs. Each one that made a choice has a section at the
end of [decisions.md](../decisions.md).

| Release | User-visible changes | PRs |
|---|---|---|
| v0.2.0 | Add a connection from the picker with a form (`a`) | #12 |
| v0.2.1 | Public repository, MIT licence, community files | #14 |
| v0.3.0 | User names from keychain / `env:` / `cmd:` sources | #18 |
| v0.3.1 | Query export dialog with a format choice (CSV, JSON lines, JSON) | #20 |
| v0.4.0 | Order the Data view by a column, with a warning before slow orders | #27 |

CI, release automation and test fixes in between: #2, #3, #6, #13, #15,
#17, #19, #21–#26, #28, #29.

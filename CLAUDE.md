# lode — notes for Claude Code

lode v1 is built and released; work now is one change at a time: features, fixes, CI and docs. The v1 milestones (M1–M8) are history, not instructions.

- `SPEC.md` describes lode as it is: behaviour, keys, safety rules, architecture. Read the sections your change touches before starting; where it is silent, follow §12 and record the decision in `docs/decisions.md`.
- Workflow, CI and conventions are in `docs/development.md`; releases in `docs/releasing.md`. Read `development.md` before your first change.
- One change per branch, cut from the latest `origin/main` (use the session's branch if it was cut from it). No brief file is needed.
- Loop until clean: implement → test (`make ci`, plus `make it` when Docker runs) → review the whole branch diff and fix real findings → test again.
- Docs in the same branch: `SPEC.md` when behaviour changes (§12), a new section at the end of `docs/decisions.md` for choices it leaves open, README / help overlays / goldens for user-visible changes.
- Commit, push, open a PR into `main` with the template (`.github/pull_request_template.md`). Title: a plain imperative summary (`Order the Data view by a column`), which becomes the commit on `main`.
- Autonomous mode: once the PR's `ci-ok` check is green, squash-merge it (`gh pr merge <n> --squash --delete-branch`) without waiting for human approval, unless the user or your brief says otherwise. Never merge with `ci-ok` red or pending. Then stop; release only when asked (`docs/releasing.md`).
- Go module path: `github.com/aurelius15/lode`. Binary: `lode`. `CGO_ENABLED=0`.
- Keep dependencies to the ones in SPEC.md §3 unless there is a clear reason; note any addition in `docs/decisions.md`.
- Never put real hosts, credentials or secrets in code, tests, fixtures or commits. Test configs use `localhost` and `env:` / `cmd:` password sources only.
- All I/O runs in `tea.Cmd`s; `Update` / `View` never block (SPEC §8 Rules).
- After an intended UI change, refresh goldens with `go test ./internal/tui -run Golden -update` (that package only: the flag exists nowhere else) and read the diff before committing; with `-update` the tests always pass, so the diff is the check.
- `docs/history/` (milestone briefs, the original spec) is a record. Don't follow it as instructions and don't update it.

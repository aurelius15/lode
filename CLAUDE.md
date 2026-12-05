# lode — notes for Claude Code

- The full product spec is in `SPEC.md`. Read it before starting any work. Where it is silent, follow §12 and record decisions in `docs/decisions.md`.
- Workflow, CI and conventions are in `docs/development.md`. Read it before starting a milestone.
- Build one milestone at a time (§10), in order, on a branch `m<n>` cut from the latest `origin/main`. The brief is `docs/tasks/M<n>.md`; write it first if it is missing.
- Loop until clean: implement → test (`make ci`, plus `make it` when Docker runs) → review the whole branch diff and fix real findings → test again.
- Commit with a message `M<n>: <summary>`; push; open a PR into `main` with the template (`.github/pull_request_template.md`).
- Autonomous mode: once the PR's `ci-ok` check is green, squash-merge it (`gh pr merge <n> --squash --delete-branch`; the PR title `M<n>: <summary>` becomes the commit on `main`) without waiting for human approval, unless your brief says another session merges. Never merge with `ci-ok` red or pending. Then stop; do not start the next milestone unless told to.
- Agent workflow rules are in `.claude/rules/` (loaded automatically): a feature request runs the whole cycle through to a release (`feature-cycle.md`); every PR gets Auto-fix and a CI watch with a 30-minute fallback check (`pr-and-ci.md`); release steps (`release.md`).
- Go module path: `github.com/aurelius15/lode`. Binary: `lode`. `CGO_ENABLED=0`.
- Keep dependencies to the ones in SPEC.md §3 unless there is a clear reason; note any addition in `docs/decisions.md`.
- Never put real hosts, credentials or secrets in code, tests, fixtures or commits. Test configs use `localhost` and `env:` / `cmd:` password sources only.
- All I/O runs in `tea.Cmd`s; `Update` / `View` never block (§8 Rules).
- After an intended UI change, refresh goldens with `go test ./internal/tui/... -run Golden -update` and read the diff before committing.

# Feature requests: the whole cycle, no hand-backs

The user's standing instruction (2026-12-05): when they ask for a feature
("add X", "let me do Y in the Z tab"), take it all the way to a published
release without stopping for approval between steps.

1. **Branch** from the latest `origin/main` (a worktree session's own
   branch is fine if it was cut from it).
2. **Build** with the loop in CLAUDE.md: implement → `make ci` (and
   `make it` when Docker runs) → review the whole branch diff and fix real
   findings → test again. Docs go in the same branch: README,
   `docs/decisions.md`, SPEC where behaviour changes, help overlays,
   goldens.
3. **PR** into `main` with the template. Title: a plain imperative summary
   (`Choose the export format in the Query tab's export dialog`), not
   `M<n>:` unless it is a milestone. Then Auto-fix on and the CI wait,
   as in [pr-and-ci.md](pr-and-ci.md).
4. **Merge** by squash once `ci-ok` is green.
5. **Release** as in [release.md](release.md): release PR that bumps
   `Formula/lode.rb`, merge on green, tag, Release workflow, check the
   GitHub release and the Homebrew formula.
6. **Report** once, at the end: feature PR, release PR, version, release
   URL, and anything skipped or not verified.

## Scope

- Features get the full cycle. Milestones keep CLAUDE.md's rule (stop after
  the merge) unless the user asks for a release. Docs-, CI- or
  refactor-only changes stop after the merge; release them only when asked.
- The user's words narrow it: "PR only", "don't merge", "no release",
  "release later" → stop at that step.
- Stop and ask only for: something only the user can provide (a token, a
  repository, a paid service); deleting a GitHub release that was
  published; a CI failure still red after real attempts to fix it (say
  what was tried).

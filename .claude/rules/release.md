# Releasing: the agent's run of docs/releasing.md

[docs/releasing.md](../../docs/releasing.md) is the process; this is the
order to run it in without stopping. Release after a feature
([feature-cycle.md](feature-cycle.md)) or when the user asks.

1. **Version.** `git fetch --tags origin`, take the latest `v*` tag.
   Pre-1.0: minor (`v0.4.0`) for a new capability, patch (`v0.3.2`) for
   fixes and small additions to an existing feature. A version the user
   names wins. If a release PR is already open, don't open a second one.
2. **Release PR** from the latest `origin/main`, branch `release-vX.Y.Z`.
   The only change: `tag: "vX.Y.Z"` in `Formula/lode.rb`. Title
   `Release vX.Y.Z: point the Homebrew formula at vX.Y.Z`. Body from the
   PR template: the PRs since the previous tag
   (`git log --oneline vPREV..origin/main`) and why this version. Then
   [pr-and-ci.md](pr-and-ci.md): Auto-fix, watch and fallback,
   squash-merge on green.
3. **Tag** the release PR's merge commit right after the merge (until the
   tag exists, a stable `brew install` fails). Tag the commit itself, not
   a local `main`, which a worktree cannot switch to:

   ```sh
   git fetch origin
   sha=$(gh pr view <n> --json mergeCommit --jq .mergeCommit.oid)
   git show "$sha:Formula/lode.rb" | grep -F 'tag: "vX.Y.Z"'
   git tag -a vX.Y.Z -m "lode X.Y.Z" "$sha"
   git push origin vX.Y.Z
   ```

4. **Release workflow.** Its run:
   `sleep 15 && gh run list --workflow release.yml --branch vX.Y.Z --limit 1 --json databaseId,url`.
   Watch it with `gh run watch <run-id> --exit-status --interval 60`, plus
   the 30-minute fallback (pr-and-ci.md). It runs the whole CI again, then
   goreleaser.
5. **Check the release.**
   - `gh release view vX.Y.Z --json url,assets --jq '.url, .assets[].name'`:
     `lode_X.Y.Z_{darwin,linux}_{amd64,arm64}.tar.gz` and `checksums.txt`.
   - Homebrew: the formula on `main` names the tag since step 2. If this
     Mac has the tap and lode from it
     (`brew list aurelius15/lode/lode` succeeds), upgrade it and check:

     ```sh
     export HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_AUTOREMOVE=1
     brew update && brew upgrade aurelius15/lode/lode
     lode --version   # lode X.Y.Z (<commit>, <date>) …
     ```

     Otherwise skip it and say so; don't tap or install it.
6. **Report**: version, release URL, what is in it, the Homebrew result.

## When it fails

- Before goreleaser (nothing published): fix on `main` through a PR as
  usual, delete the tag (`git push --delete origin vX.Y.Z && git tag -d
  vX.Y.Z`) and tag the fixed `main` commit again; the formula still names
  the tag.
- goreleaser failed half-way (a partial GitHub release exists): ask the
  user before deleting that release.
- A job that never started: `gh run rerun <run-id> --failed`.

# Releasing lode

lode is a **public** repository under the [MIT licence](../LICENSE)
(decided after v0.2.0; it was private through M8). Releasing needs no
second repository, token or secret.

Releases are built by [goreleaser](https://goreleaser.com) (v2) from
[.goreleaser.yaml](../.goreleaser.yaml). A release is published by
merging a PR that bumps the `tag:` in [Formula/lode.rb](../Formula/lode.rb):
the `release` job of [ci.yml](../.github/workflows/ci.yml) tags the
merge commit once its CI passes and publishes it in the same run. A `v*`
tag pushed by a person (a pre-release, or the fallback when that job
cannot run) is published by
[.github/workflows/release.yml](../.github/workflows/release.yml).
Nothing is published from a laptop.

## How people install it

- **Homebrew** (macOS, Linux): the repository is its own tap.
  [Formula/lode.rb](../Formula/lode.rb) fetches the tagged source over
  HTTPS and builds it with Go (a build dependency Homebrew installs if
  needed), together with the man page:

  ```sh
  brew tap aurelius15/lode https://github.com/aurelius15/lode
  brew install aurelius15/lode/lode          # the latest release
  brew install --HEAD aurelius15/lode/lode   # main
  brew upgrade aurelius15/lode/lode          # after a new release (brew update first)
  ```

  The tap needs the URL because the repository is not named
  `homebrew-lode`.
- **Release archives**: from the
  [releases page](https://github.com/aurelius15/lode/releases), or
  `gh release download v0.2.1 --repo aurelius15/lode`.
- **`go install`**: `go install github.com/aurelius15/lode/cmd/lode@latest`
  (through the Go module proxy; no git setup).
- **From a clone**: `make install` (binary and man page under
  `PREFIX`, default `/usr/local`).

## What a release contains

- On the GitHub release: `lode_<version>_<os>_<arch>.tar.gz` for
  darwin / linux × arm64 / amd64 (SPEC §3) with the `lode` binary
  (`CGO_ENABLED=0`, `-trimpath`, version / commit / date stamped like
  `make build`), `README.md`, `LICENSE` and `manpages/lode.1.gz`;
  `checksums.txt` (SHA-256); a changelog from the commits since the
  previous tag.
- The Homebrew formula on the tagged commit itself: its `tag:` names the
  release, so `brew update` picks the release up from `main`.

## How the workflow runs

**The formula's tag is checked on every CI run.** The `cross` job runs
`make formula-tag` ([tools/formulatag](../tools/formulatag/main.go)): the
formula must name exactly one tag, a stable version `vMAJOR.MINOR.PATCH`
(no pre-release or build part), not below the latest stable tag on
GitHub. So a bump to `v0.4` or `v0.4.0-rc.1`, or one below the latest
release, fails its PR's `ci-ok` before it merges. The job hands the tag
to the `release` job. The same job also runs `goreleaser check` and
`goreleaser release --snapshot --clean`, so a broken release config fails
before it reaches a release.

**From a formula bump (the usual path).** On every push to `main`, the
[ci.yml](../.github/workflows/ci.yml) run ends with the `release` job,
after `ci-ok` passed (lint, test, race, cross + goreleaser snapshot,
integration, macOS; any failure skips it):

1. **tag a new release** — if the tag the formula names does not exist,
   the job creates the annotated tag (`lode X.Y.Z`, tagger
   `github-actions[bot]`) on this commit and pushes it. If it exists, the
   job stops there (a normal push: the release is out), unless the job
   itself tagged this commit and the release is missing (a re-run, see
   below).
2. **goreleaser** — only when step 1 pushed the tag or resumes:
   `goreleaser release --clean` with `contents: write` (this job only;
   the workflow is read-only otherwise) creates the GitHub release with
   the archives and checksums. It restores the `cross` job's build cache,
   which built the same four platforms, so the build takes seconds.

It runs in the same workflow run, not through `release.yml`, because a
tag pushed with the workflow's `GITHUB_TOKEN` starts no other workflow.
That is also what keeps the two paths apart: `release.yml` only ever sees
tags people push, and the `release` job publishes only tags it created
itself, so no tag is published twice. If a person pushes the tag before
the job does, the job's push fails, it says `release.yml` publishes it,
and stops.

**From a tag pushed by hand** (`release.yml`, on a pushed tag `v*`):

1. **tag is on main** — the tagged commit must be reachable from `main`.
   A stable tag must equal the `tag:` in `Formula/lode.rb`; a
   pre-release (`v0.4.0-rc.1`) needs no formula change, since the
   formula names stable releases only.
2. **ci** — the whole of ci.yml runs on the tag (its `release` job is
   skipped: it runs only on pushes to `main`). Any failure stops the
   release.
3. **goreleaser** — as above. goreleaser marks a pre-release tag as a
   pre-release on GitHub (`prerelease: auto`), so it never becomes the
   latest release.

## Repository settings

What the public repository is set to; re-apply them if they drift.

```sh
gh repo edit aurelius15/lode \
  --description "Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Kafka" \
  --add-topic tui,terminal,cli,database,postgresql,mysql,mariadb,redis,valkey,kafka,go,bubbletea \
  --enable-squash-merge --enable-merge-commit=false --enable-rebase-merge=false \
  --delete-branch-on-merge
```

In the web UI:

- *Settings → Rules → Rulesets*: a ruleset on the default branch that
  requires a pull request (0 approvals, so autonomous merges keep
  working), requires the status check `ci-ok`, and blocks force pushes
  and deletion. No ruleset covers tags: CI's `release` job creates them
  with the `GITHUB_TOKEN`, which a tag ruleset would have to let
  through.
- *Settings → Advanced Security*: Dependabot alerts and security updates,
  secret scanning with push protection, private vulnerability reporting
  (used by [SECURITY.md](../SECURITY.md)), CodeQL default setup.
- *Settings → Actions → General*: "Require approval for first-time
  contributors" for fork pull requests; workflow token read-only.
- *Settings → General → Social preview*: a frame of [demo.gif](demo.gif).

The repository was private through v0.2.0; tags up to v0.2.0 predate the
licence, so their archives carry none. v0.2.1 is the first public release.

## Cutting a release

1. Open a PR that sets the new tag in [Formula/lode.rb](../Formula/lode.rb)
   (`tag: "v0.4.0"`). Its `ci-ok` also checks the version (stable, not
   below the latest release). Merge it when `ci-ok` is green.
2. Watch the *CI* run of the merge commit on `main`
   (`gh run list --workflow ci.yml --branch main --limit 1`, then
   `gh run watch <run-id>`). After `ci-ok`, its `release` job tags the
   commit `v0.4.0` and publishes the release. When it is green:
   - the release is at `https://github.com/aurelius15/lode/releases/tag/v0.4.0`;
   - `brew update && brew upgrade aurelius15/lode/lode` (or `brew install`)
     builds it; `lode --version` prints `lode 0.4.0 (<commit>, <date>) …`;
     `man lode` opens the page.

Between the merge and the `release` job's tag (the length of a CI run),
`brew install aurelius15/lode/lode` (stable) fails because the tag does
not exist yet. `--HEAD` keeps working.

The tag goes on the first commit of `main` whose CI passes while the
formula names a tag that does not exist: normally the bump's merge
commit. CI runs on `main` queue, and a queued run is replaced by a newer
push's, so if several PRs merge at once the tag can land on a later
commit (whose formula names the same release).

**If something fails** (the `release` job is skipped unless `ci-ok`
passed, so nothing is published from a red run):

- **A CI job failed on the merge commit.** Fix it in a new PR; the
  formula still names the release, so the fix's merge commit is tagged
  once its CI passes. If the failure was a flake or a runner outage,
  re-run the failed jobs instead: `gh run rerun <run-id> --failed`.
- **The `release` job failed before it pushed the tag.** Re-run it
  (`gh run rerun <run-id> --failed`).
- **goreleaser failed after the tag was pushed.** Re-run the failed jobs:
  the job finds the tag it made on this commit with no release and
  publishes it. If goreleaser got as far as creating the release, delete
  that partial release first and keep the tag
  (`gh release delete v0.4.0 --repo aurelius15/lode --yes`), or the
  re-run sees a release and stops.
- **The release should come from another commit.** Delete the release
  and the tag (`gh release delete v0.4.0 --repo aurelius15/lode --yes
  --cleanup-tag`); the next push to `main` whose CI passes is tagged.

**By hand (the fallback)**, when the `release` job cannot run: push the
tag yourself, and [release.yml](../.github/workflows/release.yml) checks
it, runs the whole CI on it and publishes it.

```sh
git switch main && git pull --ff-only
grep 'tag: "v0.4.0"' Formula/lode.rb   # the formula names this release
git tag -a v0.4.0 -m "lode 0.4.0"
git push origin v0.4.0
```

Then watch the *Release* workflow (`gh run watch`). The `release` job of
any later CI run leaves a tag a person pushed alone. If the workflow
fails before the goreleaser job, nothing was published: fix on `main`,
delete the tag (`git push --delete origin v0.4.0 && git tag -d v0.4.0`)
and tag again (or let the next push to `main` tag it). If goreleaser
fails half-way, delete the partial release on GitHub as well before
re-tagging.

**Pre-releases** take the manual path only: the formula is what
`brew install` builds, so it names stable releases. Tag a commit of
`main` and push it (`git tag -a v0.4.0-rc.1 -m "lode 0.4.0-rc.1"`,
`git push origin v0.4.0-rc.1`), with no formula change. GitHub marks the
release as a pre-release; try it with `gh release download v0.4.0-rc.1
--repo aurelius15/lode` or `brew install --HEAD`. The next stable
release's changelog then starts at the pre-release (goreleaser takes the
previous tag).

## Notes

- **Why a source-built formula in this repository.** The release
  archives are not signed or notarized, so macOS quarantines a binary a
  cask downloads and Gatekeeper blocks it. A formula that builds from
  source produces a binary that is not quarantined (about 30 s on an
  M-series Mac). Keeping the formula here avoids a second repository and
  the token goreleaser would need to push to it. See
  [decisions.md](decisions.md#after-v020--public-repository).
- **Later options**, if lode gets users: a separate
  `aurelius15/homebrew-tap` repository so the install is
  `brew install aurelius15/tap/lode` (the formula moves there; the
  release workflow would need a token to bump it); a submission to
  homebrew-core once lode meets its notability rules; Apple Developer ID
  signing and notarization (goreleaser `notarize`) to ship pre-built
  macOS binaries.
- **Downloaded archives** are quarantined when fetched with a browser:
  `xattr -d com.apple.quarantine lode`.
- **Local check of the Homebrew path** without tagging (macOS, Homebrew):

  ```sh
  export HOMEBREW_NO_AUTOREMOVE=1 HOMEBREW_NO_AUTO_UPDATE=1
  brew tap-new --no-git lode-local/test
  TAP="$(brew --repository lode-local/test)"
  sed 's/branch: "main"/branch: "<your branch>"/' Formula/lode.rb > "$TAP/Formula/lode.rb"
  brew install --HEAD lode-local/test/lode
  lode --version && man lode && brew test lode-local/test/lode
  brew uninstall lode-local/test/lode && brew untap lode-local/test
  ```

  `HOMEBREW_NO_AUTOREMOVE=1` keeps `brew uninstall` from also removing
  unrelated orphaned formulae. While the repository is private the
  HTTPS fetch needs git credentials for GitHub.

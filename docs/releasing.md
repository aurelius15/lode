# Releasing lode

lode is a **public** repository under the [MIT licence](../LICENSE)
(decided after v0.2.0; it was private through M8). Publishing a release
needs no token or secret beyond the workflow's own; the Homebrew tap
update after it pushes to a second repository, `aurelius15/homebrew-tap`,
with a deploy key ([Homebrew tap](#homebrew-tap)).

Releases are built by [goreleaser](https://goreleaser.com) (v2) from
[.goreleaser.yaml](../.goreleaser.yaml). A release is published by
merging a PR that bumps the `tag:` in [Formula/lode.rb](../Formula/lode.rb):
the `release` job of [ci.yml](../.github/workflows/ci.yml) tags the
merge commit once its CI passes and publishes it in the same run. A `v*`
tag pushed by a person (a pre-release, or the fallback when that job
cannot run) is published by
[.github/workflows/release.yml](../.github/workflows/release.yml).
Once a stable release is published, the same run writes its formula to
the Homebrew tap ([tap.yml](../.github/workflows/tap.yml)). Nothing is
published from a laptop.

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
- **Homebrew tap, prebuilt**: after each stable release,
  [aurelius15/homebrew-tap](https://github.com/aurelius15/homebrew-tap)
  gets a formula that installs that release's archive (no Go, no build;
  `--HEAD` still builds `main` from source):

  ```sh
  brew install aurelius15/tap/lode
  ```

  v0.5.1, released before the tap existed, is written to it by hand
  ([Homebrew tap](#homebrew-tap)). It runs alongside the source formula
  above, which the README still shows and which still triggers releases
  ([decisions](decisions.md#after-v051--prebuilt-homebrew-formula-in-aurelius15homebrew-tap)).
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
- Written after it is published: `Formula/lode.rb` in
  `aurelius15/homebrew-tap`, with each platform's archive URL and SHA-256
  from `checksums.txt` ([Homebrew tap](#homebrew-tap)). Pre-releases are
  left out.

## How the workflow runs

**The formula's tag is checked on every CI run.** The `cross` job runs
`make formula-tag` ([tools/formulatag](../tools/formulatag/main.go)): the
formula must name exactly one tag, a stable version `vMAJOR.MINOR.PATCH`
(no pre-release or build part), not below the latest stable tag on
GitHub. So a bump to `v0.4` or `v0.4.0-rc.1`, or one below the latest
release, fails its PR's `ci-ok` before it merges. The job hands the tag
to the `release` job. The same job also runs `goreleaser check` and
`goreleaser release --snapshot --clean`, so a broken release config fails
before it reaches a release, and renders the tap's formula from the
snapshot's `checksums.txt` (`make brew-formula`), so a renamed archive or
a missing platform fails too.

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
3. **tap** — only when step 2 published: the `tap` job runs
   [tap.yml](../.github/workflows/tap.yml) with the tag, which writes
   the release's formula to the [Homebrew tap](#homebrew-tap). It is not
   part of `ci-ok`; if it fails, the release is out and only the tap is
   behind.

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
4. **tap** — for a stable tag only, tap.yml as above. A pre-release
   (`vX.Y.Z-…`) never reaches the tap.

Each path calls tap.yml for the releases it publishes itself, so every
stable release is written to the tap once.

## Homebrew tap

[tap.yml](../.github/workflows/tap.yml) writes `Formula/lode.rb` in the
public repository
[aurelius15/homebrew-tap](https://github.com/aurelius15/homebrew-tap)
for a stable release that is already published (`brew install
aurelius15/tap/lode`). One job, `tap`, in the `homebrew-tap` environment:

1. stops if the environment has no deploy key, then downloads the
   release's assets and checks every file `checksums.txt` lists against
   it (`sha256sum --check`);
2. checks the tap out with the environment's deploy key;
3. renders the formula with
   [tools/brewformula](../tools/brewformula/main.go): each platform's
   archive URL and SHA-256 (all four must be in `checksums.txt`),
   `bin.install "lode"` and `man1.install "manpages/lode.1.gz"`, and a
   `--HEAD` build from source like [Formula/lode.rb](../Formula/lode.rb)'s.
   It refuses a pre-release tag and a tag below the release the tap
   names already;
4. commits `lode X.Y.Z` as `github-actions[bot]` and pushes to the tap's
   `main`, only if the formula changed.

The SHA-256 sums come from the published release, so the job runs after
goreleaser, never before. Runs take turns (`concurrency: homebrew-tap`),
and a second run for the same release finds nothing to push.

**Setup** (owner only, once, before the first release that runs it):

- The public repository `aurelius15/homebrew-tap` with a `main` branch
  that has a commit (create it with a README); the workflow adds
  `Formula/lode.rb`.
- A deploy key on it with write access:
  `ssh-keygen -t ed25519 -N '' -C homebrew-tap -f homebrew-tap-key`,
  then the tap's *Settings → Deploy keys → Add deploy key* with
  `homebrew-tap-key.pub` and *Allow write access*. It can push to the
  tap and nothing else.
- In lode, *Settings → Environments → New environment* `homebrew-tap`:
  *Deployment branches and tags* → *Selected branches and tags*: branch
  `main` and tag `v*`; *Environment secrets*: `HOMEBREW_TAP_DEPLOY_KEY`
  with the private key (`homebrew-tap-key`). No required reviewers (they
  would hold up every release). Then delete the local key files. Runs
  for other branches, pull requests included, cannot use the
  environment, so they cannot read the key. Create the environment
  before the first run: GitHub creates a missing one, without rules, when
  a job names it.

**If the `tap` job fails** (the release is out; the tap keeps naming the
previous release, which `brew install aurelius15/tap/lode` keeps
installing):

- re-run it: `gh run rerun <run-id> --failed` on the CI run of the
  release's commit, or on the *Release* run for a tag pushed by hand;
- or run it by hand for any published stable release, from `main`:
  `gh workflow run tap.yml --repo aurelius15/lode -f tag=v0.4.0` (or
  *Actions → Homebrew tap → Run workflow*). A tag the tap names already
  gives "nothing to push"; a tag below it is refused. This also
  backfills a release published before the tap existed (v0.5.1), and
  rewrites the sums if a release's archives were ever replaced.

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
- *Settings → Environments*: `homebrew-tap`, limited to `main` and `v*`
  tags, holding `HOMEBREW_TAP_DEPLOY_KEY` ([Homebrew tap](#homebrew-tap)).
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
3. After `release`, the run's `tap` job writes the release's formula to
   `aurelius15/homebrew-tap` (a commit `lode 0.4.0` there). When it is
   green, `brew update && brew upgrade aurelius15/tap/lode` (or `brew
   install`) installs the prebuilt archive; `lode --version` and `man
   lode` as above.

Between the merge and the `release` job's tag (the length of a CI run),
`brew install aurelius15/lode/lode` (stable) fails because the tag does
not exist yet. `--HEAD` keeps working. The tap has no such gap: it names
the previous release until the `tap` job writes the new one.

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
  If the `tap` job had written it already, the tap's formula cannot
  download until the new release's `tap` job rewrites its sums (the same
  tag is allowed).
- **The `tap` job failed** after the release was published: re-run it,
  or run tap.yml by hand ([Homebrew tap](#homebrew-tap)).

**By hand (the fallback)**, when the `release` job cannot run: push the
tag yourself, and [release.yml](../.github/workflows/release.yml) checks
it, runs the whole CI on it and publishes it.

```sh
git switch main && git pull --ff-only
grep 'tag: "v0.4.0"' Formula/lode.rb   # the formula names this release
git tag -a v0.4.0 -m "lode 0.4.0"
git push origin v0.4.0
```

Then watch the *Release* workflow (`gh run watch`); its last job, `tap`,
updates the Homebrew tap. The `release` job of any later CI run leaves a
tag a person pushed alone. If the workflow
fails before the goreleaser job, nothing was published: fix on `main`,
delete the tag (`git push --delete origin v0.4.0 && git tag -d v0.4.0`)
and tag again (or let the next push to `main` tag it). If goreleaser
fails half-way, delete the partial release on GitHub as well before
re-tagging.

**Pre-releases** take the manual path only: the formula is what
`brew install` builds, so it names stable releases, and the tap is left
alone. Tag a commit of
`main` and push it (`git tag -a v0.4.0-rc.1 -m "lode 0.4.0-rc.1"`,
`git push origin v0.4.0-rc.1`), with no formula change. GitHub marks the
release as a pre-release; try it with `gh release download v0.4.0-rc.1
--repo aurelius15/lode` or `brew install --HEAD`. The next stable
release's changelog then starts at the pre-release (goreleaser takes the
previous tag).

## Notes

- **Why formulae, not a cask.** The release archives are not signed or
  notarized, so macOS quarantines a binary a cask downloads and
  Gatekeeper blocks it. Homebrew does not quarantine what a formula
  installs, whether it builds from source (the formula here, about 30 s
  on an M-series Mac) or installs the release archive (the tap's, in
  seconds). The source formula here came first, when the repository was
  private; the tap's is pushed with a deploy key scoped to the tap. See
  [decisions.md](decisions.md#after-v051--prebuilt-homebrew-formula-in-aurelius15homebrew-tap).
- **Later options**, if lode gets users: a submission to homebrew-core
  once lode meets its notability rules; Apple Developer ID signing and
  notarization (goreleaser `notarize`), after which the tap could ship
  a cask.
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
  unrelated orphaned formulae. The tap's formula the same way, rendered
  from a published release's checksums:

  ```sh
  brew tap-new --no-git lode-local/test
  TAP="$(brew --repository lode-local/test)"
  gh release download v0.5.1 --repo aurelius15/lode -p checksums.txt
  go run ./tools/brewformula -tag v0.5.1 -checksums checksums.txt -o "$TAP/Formula/lode.rb"
  brew install lode-local/test/lode          # the prebuilt archive
  lode --version && man lode && brew test lode-local/test/lode
  brew uninstall lode-local/test/lode && brew untap lode-local/test
  ```

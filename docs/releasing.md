# Releasing lode

lode is a **public** repository under the [MIT licence](../LICENSE)
(decided after v0.2.0; it was private through M8). Releasing needs no
second repository, token or secret.

Releases are built by [goreleaser](https://goreleaser.com) (v2) from
[.goreleaser.yaml](../.goreleaser.yaml) and published by
[.github/workflows/release.yml](../.github/workflows/release.yml) when a
`v*` tag is pushed. Nothing is published from a laptop.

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

On a pushed tag `v*`:

1. **tag is on main** — the tagged commit must be reachable from `main`,
   and the tag must equal the `tag:` in `Formula/lode.rb`.
2. **ci** — the whole of [ci.yml](../.github/workflows/ci.yml) runs on the
   tag (lint, test, race, cross + goreleaser snapshot, integration,
   macOS). Any failure stops the release.
3. **goreleaser** — `goreleaser release --clean` with `contents: write`
   (this job only): builds and creates the GitHub release with the
   archives and checksums. It restores the build cache of CI's `cross`
   job on `main`, which built the same four platforms, so the build takes
   seconds rather than minutes.

Every pull request already runs `goreleaser check` and
`goreleaser release --snapshot --clean` in the CI `cross` job, so a broken
release config fails before it reaches a tag.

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
  and deletion.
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
   (`tag: "v0.2.1"`). Merge it when `ci-ok` is green.
2. Tag that merge commit and push the tag:

   ```sh
   git switch main && git pull --ff-only
   grep 'tag: "v0.2.1"' Formula/lode.rb   # the formula names this release
   git tag -a v0.2.1 -m "lode 0.2.1"
   git push origin v0.2.1
   ```

3. Watch the *Release* workflow (`gh run watch`). When it is green:
   - the release is at `https://github.com/aurelius15/lode/releases/tag/v0.2.1`;
   - `brew update && brew upgrade aurelius15/lode/lode` (or `brew install`)
     builds it; `lode --version` prints `lode 0.2.1 (<commit>, <date>) …`;
     `man lode` opens the page.

Between step 1 and step 2, `brew install aurelius15/lode/lode` (stable)
fails because the tag does not exist yet; tag promptly. `--HEAD` keeps
working.

If the workflow fails before the goreleaser job, nothing was published:
fix on `main`, delete the tag (`git push --delete origin v0.2.1 && git
tag -d v0.2.1`) and tag again. If goreleaser fails half-way, delete the
partial release on GitHub as well before re-tagging. If only a CI job
failed to start (a runner outage), re-run the failed jobs instead:
`gh run rerun <run-id> --failed`.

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

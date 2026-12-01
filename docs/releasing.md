# Releasing lode

lode is a **private** repository (decided after M8). Everything below
works without making anything public: there is no public tap, no token
and no secret to set up.

Releases are built by [goreleaser](https://goreleaser.com) (v2) from
[.goreleaser.yaml](../.goreleaser.yaml) and published by
[.github/workflows/release.yml](../.github/workflows/release.yml) when a
`v*` tag is pushed. Nothing is published from a laptop.

## How people install it

Everyone who installs lode needs read access to `aurelius15/lode` and an
SSH key on their GitHub account.

- **Homebrew** (macOS, Linux): the repository is its own tap.
  [Formula/lode.rb](../Formula/lode.rb) fetches the source over SSH with
  the user's own GitHub access and builds it with Go (a build dependency
  Homebrew installs if needed), together with the man page:

  ```sh
  brew tap aurelius15/lode git@github.com:aurelius15/lode.git
  brew install aurelius15/lode/lode          # the latest release
  brew install --HEAD aurelius15/lode/lode   # main (works before the first release)
  brew upgrade aurelius15/lode/lode          # after a new release (brew update first)
  ```

- **Release archives**: collaborators download them from the private
  GitHub release with `gh release download v0.1.0 --repo aurelius15/lode`.
- **`go install`**: `GOPRIVATE=github.com/aurelius15/* go install
  github.com/aurelius15/lode/cmd/lode@latest` (git must reach GitHub
  with your credentials, e.g. `git config --global
  url."git@github.com:".insteadOf "https://github.com/"`).
- **From a clone**: `make install` (binary and man page under
  `PREFIX`, default `/usr/local`).

## What a release contains

- On the (private) GitHub release: `lode_<version>_<os>_<arch>.tar.gz`
  for darwin / linux × arm64 / amd64 (SPEC §3) with the `lode` binary
  (`CGO_ENABLED=0`, `-trimpath`, version / commit / date stamped like
  `make build`), `README.md`, `LICENSE*` once the repository has one, and
  `manpages/lode.1.gz`; `checksums.txt` (SHA-256); a changelog from the
  commits since the previous tag.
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
   archives and checksums.

Every pull request already runs `goreleaser check` and
`goreleaser release --snapshot --clean` in the CI `cross` job, so a broken
release config fails before it reaches a tag.

## One-time setup (a human)

- **Choose a licence** and add `LICENSE` at the repository root. The
  archives pick it up automatically (`LICENSE*`); until then they ship
  without one, which means "all rights reserved" — fine for a private
  tool.

## Cutting a release

1. Open a PR that sets the new tag in [Formula/lode.rb](../Formula/lode.rb)
   (`tag: "v0.1.0"`). Merge it when `ci-ok` is green.
2. Tag that merge commit and push the tag:

   ```sh
   git switch main && git pull --ff-only
   grep 'tag: "v0.1.0"' Formula/lode.rb   # the formula names this release
   git tag -a v0.1.0 -m "lode 0.1.0"
   git push origin v0.1.0
   ```

3. Watch the *Release* workflow (`gh run watch`). When it is green:
   - the release is at `https://github.com/aurelius15/lode/releases/tag/v0.1.0`;
   - `brew update && brew upgrade aurelius15/lode/lode` (or `brew install`)
     builds it; `lode --version` prints `lode 0.1.0 (<commit>, <date>) …`;
     `man lode` opens the page.

Between step 1 and step 2, `brew install aurelius15/lode/lode` (stable)
fails because the tag does not exist yet; tag promptly. `--HEAD` keeps
working.

If the workflow fails before the goreleaser job, nothing was published:
fix on `main`, delete the tag (`git push --delete origin v0.1.0 && git
tag -d v0.1.0`) and tag again. If goreleaser fails half-way, delete the
partial release on GitHub as well before re-tagging.

## Notes

- **Why a source-built formula in this repository.** Homebrew downloads
  bottles, casks and archive URLs anonymously, so from a private
  repository they answer 404 to everyone, the owner included; a public
  tap would not help. A `git` download over `ssh://` uses the user's own
  SSH key instead, so the formula builds from source (about 30 s on an
  M-series Mac). Keeping the formula in this repository avoids a second
  repository and any token. See
  [decisions.md](decisions.md#m8--goreleaser-homebrew-tap-readme-with-gif-man-page).
- **No quarantine, no signing needed.** A binary Homebrew builds locally
  is not quarantined, so Gatekeeper does not block it. Archives downloaded
  with a browser are: `xattr -d com.apple.quarantine lode`.
- **If the repository ever goes public**, the formula keeps working (it
  could switch to `https://`), and a goreleaser `homebrew_casks` entry
  with a public tap could ship pre-built binaries instead.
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
  unrelated orphaned formulae.

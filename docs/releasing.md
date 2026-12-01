# Releasing lode

Releases are built by [goreleaser](https://goreleaser.com) (v2) from
[.goreleaser.yaml](../.goreleaser.yaml) and published by
[.github/workflows/release.yml](../.github/workflows/release.yml) when a
`v*` tag is pushed. Nothing is published from a laptop.

## What a release contains

- `lode_<version>_<os>_<arch>.tar.gz` for darwin / linux × arm64 / amd64
  (SPEC §3): the `lode` binary (`CGO_ENABLED=0`, `-trimpath`, version /
  commit / date stamped like `make build`), `README.md`, `LICENSE*` once
  the repository has one, and `manpages/lode.1.gz`.
- `checksums.txt` (SHA-256) and a changelog from the commits since the
  previous tag, on the GitHub release.
- `Casks/lode.rb` in [aurelius15/homebrew-tap](https://github.com/aurelius15/homebrew-tap):
  a Homebrew cask (binary + man page) so that
  `brew install aurelius15/tap/lode` works. Pre-releases (`v0.2.0-rc1`)
  do not update the tap.

## How the workflow runs

On a pushed tag `v*`:

1. **tag is on main** — the tagged commit must be reachable from `main`.
2. **ci** — the whole of [ci.yml](../.github/workflows/ci.yml) runs on the
   tag (lint, test, race, cross + goreleaser snapshot, integration,
   macOS). Any failure stops the release.
3. **goreleaser** — `goreleaser release --clean` with `contents: write`
   (this job only): builds, creates the GitHub release with the archives
   and checksums, and pushes the cask to the tap with
   `HOMEBREW_TAP_GITHUB_TOKEN`. **Without that secret the tap step is
   skipped** (`skip_upload`) and the GitHub release still happens.

Every pull request already runs `goreleaser check` and
`goreleaser release --snapshot --clean` in the CI `cross` job, so a broken
release config fails before it reaches a tag.

## One-time setup (a human)

None of this is done yet; lode has never been released.

1. **Decide whether the repository is public.** Homebrew downloads the
   archives anonymously from the release's URLs. From a **private**
   repository they answer 404 to everyone, the owner included, so
   `brew install` cannot work; the GitHub release itself works but only
   collaborators can download it (`gh release download`), and
   `go install` needs `GOPRIVATE` plus git access. Make the repository
   public before the first tag if Homebrew should work. The tap must be
   public in any case (Homebrew clones it without credentials).
2. **Choose a licence** and add `LICENSE` at the repository root. The
   archives pick it up automatically (`LICENSE*`); until then they ship
   without one, which means "all rights reserved".
3. **Create the tap repository** `aurelius15/homebrew-tap`: public, any
   default branch, a README is enough (goreleaser creates `Casks/`).
4. **Create a token for the tap**: GitHub → Settings → Developer settings →
   Fine-grained personal access tokens → *Generate new token*:
   - Resource owner: `aurelius15`; Repository access: **Only select
     repositories** → `aurelius15/homebrew-tap`;
   - Permissions → Repository permissions → **Contents: Read and write**
     (Metadata: read-only is added automatically); nothing else;
   - an expiry you will remember to renew.
5. **Add the secret** to `aurelius15/lode`: Settings → Secrets and
   variables → Actions → *New repository secret*, name
   `HOMEBREW_TAP_GITHUB_TOKEN`, value the token. (Or
   `gh secret set HOMEBREW_TAP_GITHUB_TOKEN --repo aurelius15/lode`.)
   The release job reads it only in the goreleaser step.

## Cutting a release

On an up-to-date `main` whose CI (`ci-ok`) is green:

```sh
git switch main && git pull --ff-only
make ci && make release-snapshot        # optional local dry run into dist/
git tag -a v0.1.0 -m "lode 0.1.0"
git push origin v0.1.0
```

Then watch the *Release* workflow (`gh run watch`). When it is green:

- the release is at `https://github.com/aurelius15/lode/releases/tag/v0.1.0`;
- `brew update && brew install aurelius15/tap/lode` installs it (public
  repository and tap token only); `lode --version` prints
  `lode 0.1.0 (<commit>, <date>) …`; `man lode` opens the page.

If the workflow fails before the goreleaser job, nothing was published:
fix on `main`, delete the tag (`git push --delete origin v0.1.0 && git
tag -d v0.1.0`) and tag again. If goreleaser fails half-way, delete the
draft or partial release on GitHub as well before re-tagging.

## Notes

- **Casks, not formulas.** goreleaser deprecated `brews` (formulas) in
  v2.10 in favour of `homebrew_casks` for pre-built binaries; see
  [decisions.md](decisions.md#m8--goreleaser-homebrew-tap-readme-with-gif-man-page).
  Casks have no `test do` block: the release check is `lode --version`
  after `brew install` (below).
- **Unsigned binary.** lode is not signed or notarised. Homebrew
  quarantines cask downloads; the cask's `postflight` step removes the
  quarantine attribute from the installed binary so Gatekeeper does not
  block it. Signing and notarising (an Apple Developer account) would
  make that step unnecessary.
- **Local check of the Homebrew path** without publishing anything
  (macOS, Homebrew; what M8 ran):

  ```sh
  make release-snapshot
  brew tap-new --no-git lode-local/snapshot
  TAP="$(brew --repository lode-local/snapshot)"
  mkdir -p "$TAP/Casks"
  sed "s|https://github.com/aurelius15/lode/releases/download/[^/]*|file://$PWD/dist|" \
      dist/homebrew/Casks/lode.rb > "$TAP/Casks/lode.rb"
  brew install --cask lode-local/snapshot/lode
  lode --version && man lode
  rm -f "$(brew --cache --cask lode-local/snapshot/lode)"
  HOMEBREW_NO_AUTOREMOVE=1 brew uninstall --cask lode
  brew untap lode-local/snapshot
  ```

  `HOMEBREW_NO_AUTOREMOVE=1` keeps `brew uninstall` from also removing
  unrelated orphaned formula dependencies.

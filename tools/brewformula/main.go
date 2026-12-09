// Command brewformula writes lode's Homebrew formula, in the
// aurelius15/homebrew-tap repository, for a stable release: the release's
// prebuilt archives for darwin / linux × arm64 / amd64, with their SHA-256
// sums from goreleaser's checksums.txt, and a HEAD build of main from
// source with Go. The tap workflow (.github/workflows/tap.yml) runs it
// once a release is published; `make brew-formula` runs it on goreleaser's
// snapshot (CI's cross job), so a renamed archive or a missing platform
// fails the pull request (docs/releasing.md). A summary goes to standard
// error.
//
//	go run ./tools/brewformula -tag v0.5.1 -checksums checksums.txt -current tap/Formula/lode.rb -o tap/Formula/lode.rb
//	go run ./tools/brewformula -snapshot -checksums dist/checksums.txt -o dist/lode.rb
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
)

// repo is where the releases are; the formula downloads their archives.
const repo = "https://github.com/aurelius15/lode"

func main() {
	var o options
	flag.StringVar(&o.tag, "tag", "", "stable release tag (vMAJOR.MINOR.PATCH) whose archives the formula installs")
	flag.StringVar(&o.checksums, "checksums", "checksums.txt", "goreleaser's checksums.txt of that release")
	flag.StringVar(&o.current, "current", "", "the tap's formula this one replaces: a tag below the release it names is refused")
	flag.BoolVar(&o.snapshot, "snapshot", false, "check goreleaser's snapshot (dist/) instead of a release: the version comes from the archive names and may be a pre-release; no -tag or -current")
	flag.StringVar(&o.out, "o", "-", `output file; "-" for standard output`)
	flag.Parse()
	if err := run(o); err != nil {
		fmt.Fprintln(os.Stderr, "brewformula:", err)
		os.Exit(1)
	}
}

type options struct {
	tag, checksums, current, out string
	snapshot                     bool
}

func run(o options) error {
	data, err := os.ReadFile(o.checksums)
	if err != nil {
		return err
	}
	sums, err := parseChecksums(data)
	if err != nil {
		return fmt.Errorf("%s: %w", o.checksums, err)
	}
	tag, was := o.tag, ""
	if o.snapshot {
		if o.tag != "" || o.current != "" {
			return errors.New("-snapshot takes the version from the archive names: no -tag or -current")
		}
		v, err := snapshotVersion(sums)
		if err != nil {
			return fmt.Errorf("%s: %w", o.checksums, err)
		}
		tag = "v" + v
	} else {
		if err := checkTag(tag); err != nil {
			return err
		}
		if o.current != "" {
			src, err := os.ReadFile(o.current)
			if err != nil {
				return err
			}
			if was, err = checkCurrent(tag, src); err != nil {
				return fmt.Errorf("%s: %w", o.current, err)
			}
		}
	}
	f, err := newFormula(tag, sums)
	if err != nil {
		return fmt.Errorf("%s: %w", o.checksums, err)
	}
	src, err := render(f)
	if err != nil {
		return err
	}
	if err := write(o.out, src); err != nil {
		return err
	}
	dest := o.out
	if dest == "-" {
		dest = "formula"
	}
	switch was {
	case "":
		fmt.Fprintf(os.Stderr, "%s: lode %s, prebuilt for darwin / linux × arm64 / amd64\n", dest, f.Version)
	case tag:
		fmt.Fprintf(os.Stderr, "%s: lode %s, prebuilt for darwin / linux × arm64 / amd64 (the release it named already)\n", dest, f.Version)
	default:
		fmt.Fprintf(os.Stderr, "%s: lode %s, prebuilt for darwin / linux × arm64 / amd64 (was %s)\n", dest, f.Version, was)
	}
	return nil
}

func write(out string, src []byte) error {
	if out == "-" {
		_, err := os.Stdout.Write(src)
		return err
	}
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	return os.WriteFile(out, src, 0o644)
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// parseChecksums reads goreleaser's checksums.txt (`sha256sum` output:
// "<sum>  <file>" per line) into file name → SHA-256.
func parseChecksums(data []byte) (map[string]string, error) {
	sums := map[string]string{}
	n := 0
	for line := range strings.Lines(string(data)) {
		n++
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || !sha256RE.MatchString(fields[0]) {
			return nil, fmt.Errorf("line %d: want \"<sha256>  <file>\", found %q", n, strings.TrimSpace(line))
		}
		name := strings.TrimPrefix(fields[1], "*") // sha256sum's binary mode
		if _, dup := sums[name]; dup {
			return nil, fmt.Errorf("line %d: %s is listed twice", n, name)
		}
		sums[name] = fields[0]
	}
	return sums, nil
}

// checkTag accepts a stable release tag only: the tap's formula is what
// `brew install` gives everyone, so a pre-release never goes there.
func checkTag(tag string) error {
	if _, ok := parseStable(tag); ok {
		return nil
	}
	if v, ok := strings.CutPrefix(tag, "v"); ok && versionRE.MatchString(v) {
		return fmt.Errorf("-tag %q: the tap names stable releases only (vMAJOR.MINOR.PATCH), not pre-releases", tag)
	}
	return fmt.Errorf("-tag %q is not a release tag vMAJOR.MINOR.PATCH", tag)
}

// releaseRE finds the tag in the formula's archive URLs.
var releaseRE = regexp.MustCompile(`/releases/download/([^/"]+)/`)

// checkCurrent returns the release the tap's formula names and refuses a
// tag below it: the tap only moves forward. The same tag again is fine
// (a re-run).
func checkCurrent(tag string, src []byte) (string, error) {
	m := releaseRE.FindAllSubmatch(src, -1)
	if len(m) == 0 {
		return "", errors.New("names no release archive (…/releases/download/<tag>/…)")
	}
	cur := string(m[0][1])
	for _, s := range m[1:] {
		if string(s[1]) != cur {
			return "", fmt.Errorf("names two releases, %s and %s", cur, s[1])
		}
	}
	cv, ok := parseStable(cur)
	if !ok {
		return "", fmt.Errorf("names %q, not a stable release tag", cur)
	}
	v, _ := parseStable(tag)
	if v.compare(cv) < 0 {
		return "", fmt.Errorf("names %s: %s is below it, and the tap only moves forward", cur, tag)
	}
	return cur, nil
}

// versionRE is what may go into the formula as a version: goreleaser's
// {{ .Version }} of a stable tag or of a snapshot (0.5.2-snapshot-abc1234).
var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)

// snapshotVersion is the version in the snapshot's archive names.
func snapshotVersion(sums map[string]string) (string, error) {
	var found []string
	for name := range sums {
		if v, ok := strings.CutPrefix(name, "lode_"); ok {
			if v, ok := strings.CutSuffix(v, "_darwin_arm64.tar.gz"); ok {
				found = append(found, v)
			}
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("want one lode_<version>_darwin_arm64.tar.gz, found %d (archives.name_template in .goreleaser.yaml)", len(found))
	}
	if !versionRE.MatchString(found[0]) {
		return "", fmt.Errorf("archive version %q is not MAJOR.MINOR.PATCH[-pre-release]", found[0])
	}
	return found[0], nil
}

// Archive is one platform's release archive.
type Archive struct {
	URL, SHA256 string
}

// Formula is what the template needs.
type Formula struct {
	Version                string // the archives' version, the tag without its "v"
	DarwinARM, DarwinIntel Archive
	LinuxARM, LinuxIntel   Archive
}

// newFormula takes the four archives goreleaser builds
// (lode_<version>_<os>_<arch>.tar.gz, archives.name_template in
// .goreleaser.yaml) from the release's checksums; each one must be there.
func newFormula(tag string, sums map[string]string) (Formula, error) {
	f := Formula{Version: strings.TrimPrefix(tag, "v")}
	if !strings.HasPrefix(tag, "v") || !versionRE.MatchString(f.Version) {
		return Formula{}, fmt.Errorf("tag %q is not vMAJOR.MINOR.PATCH[-pre-release]", tag)
	}
	platforms := []struct {
		os, arch string
		archive  *Archive
	}{
		{"darwin", "arm64", &f.DarwinARM},
		{"darwin", "amd64", &f.DarwinIntel},
		{"linux", "arm64", &f.LinuxARM},
		{"linux", "amd64", &f.LinuxIntel},
	}
	var missing []string
	for _, p := range platforms {
		name := fmt.Sprintf("lode_%s_%s_%s.tar.gz", f.Version, p.os, p.arch)
		sum, ok := sums[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		*p.archive = Archive{URL: fmt.Sprintf("%s/releases/download/%s/%s", repo, tag, name), SHA256: sum}
	}
	if len(missing) > 0 {
		return Formula{}, fmt.Errorf("no %s (archives.name_template in .goreleaser.yaml)", strings.Join(missing, ", "))
	}
	return f, nil
}

// The tap's formula; this template and its golden file are its only
// definition. The stable build installs the archive's binary and man page
// (goreleaser's archives.files); HEAD builds main with Go as a release
// does (CGO_ENABLED=0, the Makefile's version ldflags with the commit and
// its date) and generates the man page with tools/genman. The `version`
// line is explicit: Homebrew before 6.0.14 cannot read it from these URLs
// (it would take `64` from `…_arm64`), and a wrong version breaks `test
// do` and upgrades, while a redundant one only draws a `brew audit
// --strict` note. Every value in it is checked above (a version, hex
// sums, URLs made of both), so nothing needs quoting.
var formulaTemplate = template.Must(template.New("lode.rb").Parse(`# Homebrew formula for lode (https://github.com/aurelius15/lode):
#
#   brew install aurelius15/tap/lode          # the release below, prebuilt
#   brew install --HEAD aurelius15/tap/lode   # main, built from source with Go
#
# Written by lode's release workflow (tools/brewformula, from the release's
# checksums.txt) after each stable release; edits here are overwritten.
class Lode < Formula
  desc "Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Kafka"
  homepage "https://github.com/aurelius15/lode"
  version "{{.Version}}"
  license "MIT"

  head do
    url "https://github.com/aurelius15/lode.git", branch: "main"
    depends_on "go" => :build
  end

  on_macos do
    on_arm do
      url "{{ .DarwinARM.URL }}"
      sha256 "{{ .DarwinARM.SHA256 }}"
    end
    on_intel do
      url "{{ .DarwinIntel.URL }}"
      sha256 "{{ .DarwinIntel.SHA256 }}"
    end
  end

  on_linux do
    on_arm do
      url "{{ .LinuxARM.URL }}"
      sha256 "{{ .LinuxARM.SHA256 }}"
    end
    on_intel do
      url "{{ .LinuxIntel.URL }}"
      sha256 "{{ .LinuxIntel.SHA256 }}"
    end
  end

  def install
    if build.head?
      ENV["CGO_ENABLED"] = "0"
      commit = Utils.safe_popen_read("git", "rev-parse", "--short", "HEAD").chomp
      date = Utils.safe_popen_read("git", "show", "-s", "--format=%cs", "HEAD").chomp
      ldflags = "-s -w -X main.version=#{version} -X main.commit=#{commit} -X main.date=#{date}"
      system "go", "build", *std_go_args(ldflags: ldflags), "./cmd/lode"
      system "go", "run", "./tools/genman", "-o", "lode.1", "-version", version.to_s, "-date", date
      man1.install "lode.1"
    else
      bin.install "lode"
      man1.install "manpages/lode.1.gz"
    end
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/lode --version")
  end
end
`))

func render(f Formula) ([]byte, error) {
	var buf bytes.Buffer
	if err := formulaTemplate.Execute(&buf, f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// The stable version rules of tools/releasetag (a copy: both are
// commands): no leading zeros, no pre-release or build part.

type version [3]uint64

var stableRE = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)

func parseStable(tag string) (version, bool) {
	m := stableRE.FindStringSubmatch(tag)
	if m == nil {
		return version{}, false
	}
	var v version
	for i := range v {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return version{}, false
		}
		v[i] = n
	}
	return v, true
}

func (v version) compare(w version) int {
	for i := range v {
		switch {
		case v[i] < w[i]:
			return -1
		case v[i] > w[i]:
			return 1
		}
	}
	return 0
}

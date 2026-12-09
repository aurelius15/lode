package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The golden file is the formula for v0.5.1, from that release's own
// checksums.txt. After an intended change to the template, regenerate it
// with the command itself and read the diff (tools have no -update flag):
//
//	go run ./tools/brewformula -tag v0.5.1 -checksums tools/brewformula/testdata/checksums.txt -o tools/brewformula/testdata/lode.rb.golden
//	git diff tools/brewformula/testdata
const golden = "testdata/lode.rb.golden"

func readSums(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("testdata/checksums.txt")
	if err != nil {
		t.Fatal(err)
	}
	sums, err := parseChecksums(data)
	if err != nil {
		t.Fatal(err)
	}
	return sums
}

func TestGolden(t *testing.T) {
	f, err := newFormula("v0.5.1", readSums(t))
	if err != nil {
		t.Fatal(err)
	}
	got, err := render(f)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("the formula differs from %s; if the change is intended, regenerate it (see the comment above) and read the diff. Got:\n%s", golden, got)
	}
}

// The formula is Ruby (checked where ruby is installed, as on CI's
// runners); Homebrew's own audit needs a Homebrew installation.
func TestGoldenIsRuby(t *testing.T) {
	ruby, err := exec.LookPath("ruby")
	if err != nil {
		t.Skip("ruby not installed")
	}
	out, err := exec.Command(ruby, "-c", golden).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "Syntax OK") {
		t.Fatalf("ruby -c %s: %v\n%s", golden, err, out)
	}
}

// A HEAD install builds exactly as Formula/lode.rb's install does (the
// source formula in this repository), and so does its test.
func TestHeadBuildMatchesRepositoryFormula(t *testing.T) {
	src, err := os.ReadFile("../../Formula/lode.rb")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	_, head, ok := strings.Cut(string(want), "    if build.head?\n")
	if !ok {
		t.Fatal("the formula has no `if build.head?`")
	}
	head, _, _ = strings.Cut(head, "    else\n")
	install, ok := block(string(src), "  def install\n")
	if !ok {
		t.Fatal("Formula/lode.rb has no def install")
	}
	if got := trimLines(head); got != trimLines(install) {
		t.Errorf("HEAD install:\n%s\nFormula/lode.rb's install:\n%s", got, trimLines(install))
	}
	test, ok := block(string(src), "  test do\n")
	if !ok {
		t.Fatal("Formula/lode.rb has no test do")
	}
	if got, _ := block(string(want), "  test do\n"); got != test {
		t.Errorf("test do:\n%s\nFormula/lode.rb's:\n%s", got, test)
	}
	// Formula/lode.rb's `head "<url>", branch: "main"` and its Go build
	// dependency are the head block's.
	headBlock, ok := block(string(want), "  head do\n")
	if !ok {
		t.Fatal("the formula has no head do")
	}
	_, srcHead, ok := strings.Cut(string(src), "\n  head ")
	srcHead, _, _ = strings.Cut(srcHead, "\n")
	if !ok || !strings.Contains(headBlock, "url "+srcHead+"\n") {
		t.Errorf("head block:\n%s\nFormula/lode.rb's head: %s", headBlock, srcHead)
	}
	if dep := `depends_on "go" => :build`; !strings.Contains(string(src), dep) || !strings.Contains(headBlock, dep) {
		t.Errorf("head block:\n%s\nwant %s, as in Formula/lode.rb", headBlock, dep)
	}
}

// block returns the lines after start up to the `end` at start's indent.
func block(src, start string) (string, bool) {
	_, rest, ok := strings.Cut(src, start)
	if !ok {
		return "", false
	}
	indent := start[:len(start)-len(strings.TrimLeft(start, " "))]
	body, _, ok := strings.Cut(rest, "\n"+indent+"end\n")
	return body, ok
}

func trimLines(s string) string {
	var lines []string
	for line := range strings.Lines(s) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

func TestParseChecksums(t *testing.T) {
	sum := strings.Repeat("ab", 32)
	tests := []struct {
		name, src, errHas string
		want              map[string]string
	}{
		{name: "goreleaser", src: sum + "  lode_1.2.3_linux_amd64.tar.gz\n\n", want: map[string]string{"lode_1.2.3_linux_amd64.tar.gz": sum}},
		{name: "binary mode", src: sum + " *lode.tar.gz\n", want: map[string]string{"lode.tar.gz": sum}},
		{name: "empty", src: "", want: map[string]string{}},
		{name: "short sum", src: "abc  lode.tar.gz\n", errHas: "line 1"},
		{name: "upper case", src: strings.ToUpper(sum) + "  lode.tar.gz\n", errHas: "line 1"},
		{name: "no file", src: sum + "\n", errHas: "line 1"},
		{name: "space in name", src: "\n" + sum + "  lode 1.tar.gz\n", errHas: "line 2"},
		{name: "twice", src: sum + "  a.tar.gz\n" + sum + "  a.tar.gz\n", errHas: "listed twice"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseChecksums([]byte(tt.src))
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || len(got) != len(tt.want) {
				t.Fatalf("parseChecksums = %v, %v; want %v", got, err, tt.want)
			}
			for k, v := range tt.want {
				if got[k] != v {
					t.Fatalf("parseChecksums = %v; want %v", got, tt.want)
				}
			}
		})
	}
}

func TestCheckTag(t *testing.T) {
	for tag, errHas := range map[string]string{
		"v0.5.1":                    "",
		"v10.0.0":                   "",
		"v0.6.0-rc.1":               "stable releases only",
		"v0.6.0-snapshot-abc1234":   "stable releases only",
		"0.5.1":                     "not a release tag",
		"v0.5":                      "not a release tag",
		"v0.05.1":                   "not a release tag",
		"v0.5.1+1":                  "not a release tag",
		"":                          "not a release tag",
		`v0.5.1"; system "rm -rf /`: "not a release tag",
	} {
		err := checkTag(tag)
		if errHas == "" && err != nil || errHas != "" && (err == nil || !strings.Contains(err.Error(), errHas)) {
			t.Errorf("checkTag(%q) = %v, want %q", tag, err, errHas)
		}
	}
}

func TestNewFormula(t *testing.T) {
	sums := readSums(t)
	without := func(name string) map[string]string {
		m := map[string]string{}
		for k, v := range sums {
			if k != name {
				m[k] = v
			}
		}
		return m
	}
	renamed := map[string]string{}
	for k, v := range sums {
		renamed[strings.ReplaceAll(k, "_", "-")] = v
	}
	tests := []struct {
		name   string
		tag    string
		sums   map[string]string
		errHas string
	}{
		{name: "all four", tag: "v0.5.1", sums: sums},
		{name: "a platform missing", tag: "v0.5.1", sums: without("lode_0.5.1_linux_arm64.tar.gz"), errHas: "no lode_0.5.1_linux_arm64.tar.gz ("},
		{name: "renamed archives", tag: "v0.5.1", sums: renamed, errHas: "no lode_0.5.1_darwin_arm64.tar.gz, lode_0.5.1_darwin_amd64.tar.gz, lode_0.5.1_linux_arm64.tar.gz, lode_0.5.1_linux_amd64.tar.gz"},
		{name: "another release's checksums", tag: "v0.5.2", sums: sums, errHas: "no lode_0.5.2_darwin_arm64.tar.gz"},
		{name: "no v", tag: "0.5.1", sums: sums, errHas: "is not vMAJOR"},
		{name: "quote", tag: `v0.5.1"`, sums: sums, errHas: "is not vMAJOR"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, err := newFormula(tt.tag, tt.sums)
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := Archive{
				URL:    "https://github.com/aurelius15/lode/releases/download/v0.5.1/lode_0.5.1_darwin_arm64.tar.gz",
				SHA256: "10e1ccb3c66036d35f066675222062898992cf69a3ad98f55007ad1ef243d608",
			}
			if f.Version != "0.5.1" || f.DarwinARM != want {
				t.Fatalf("newFormula = %+v", f)
			}
		})
	}
}

func TestCheckCurrent(t *testing.T) {
	current, err := os.ReadFile(golden) // names v0.5.1
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, tag, src, want, errHas string
	}{
		{name: "next patch", tag: "v0.5.2", src: string(current), want: "v0.5.1"},
		{name: "next minor", tag: "v0.6.0", src: string(current), want: "v0.5.1"},
		{name: "numeric not lexical", tag: "v0.10.0", src: strings.ReplaceAll(string(current), "0.5.1", "0.9.0"), want: "v0.9.0"},
		{name: "same release (a re-run)", tag: "v0.5.1", src: string(current), want: "v0.5.1"},
		{name: "below", tag: "v0.5.0", src: string(current), errHas: "v0.5.0 is below it"},
		{name: "no archive", tag: "v0.5.1", src: `url "https://github.com/aurelius15/lode.git", tag: "v0.5.1"`, errHas: "names no release archive"},
		{name: "two releases", tag: "v0.5.2", src: strings.Replace(string(current), "download/v0.5.1/", "download/v0.5.0/", 1), errHas: "names two releases"},
		{name: "pre-release", tag: "v0.6.0", src: strings.ReplaceAll(string(current), "v0.5.1", "v0.6.0-rc.1"), errHas: "not a stable release"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := checkCurrent(tt.tag, []byte(tt.src))
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("checkCurrent = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestSnapshotVersion(t *testing.T) {
	sum := strings.Repeat("0", 64)
	sums := func(names ...string) map[string]string {
		m := map[string]string{}
		for _, n := range names {
			m[n] = sum
		}
		return m
	}
	tests := []struct {
		name   string
		sums   map[string]string
		want   string
		errHas string
	}{
		{name: "snapshot", sums: sums("lode_0.5.2-snapshot-2f463f3_darwin_arm64.tar.gz", "lode_0.5.2-snapshot-2f463f3_linux_amd64.tar.gz"), want: "0.5.2-snapshot-2f463f3"},
		{name: "release", sums: sums("lode_0.5.1_darwin_arm64.tar.gz"), want: "0.5.1"},
		{name: "renamed", sums: sums("lode-0.5.2-darwin-arm64.tar.gz"), errHas: "found 0"},
		{name: "two versions", sums: sums("lode_0.5.1_darwin_arm64.tar.gz", "lode_0.5.2_darwin_arm64.tar.gz"), errHas: "found 2"},
		{name: "not a version", sums: sums(`lode_0.5.2"#{x}_darwin_arm64.tar.gz`), errHas: "is not MAJOR.MINOR.PATCH"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := snapshotVersion(tt.sums)
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("snapshotVersion = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

// run end to end: the files the tap workflow and `make brew-formula` pass.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "Formula", "lode.rb")

	// The first release in the tap: no -current.
	if err := run(options{tag: "v0.5.1", checksums: "testdata/checksums.txt", out: out}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); !bytes.Equal(got, want) {
		t.Fatalf("%s differs from %s:\n%s", out, golden, got)
	}
	// A re-run over it, and an older tag that must not replace it.
	if err := run(options{tag: "v0.5.1", checksums: "testdata/checksums.txt", current: out, out: out}); err != nil {
		t.Fatal(err)
	}
	if err := run(options{tag: "v0.5.0", checksums: "testdata/checksums.txt", current: out, out: out}); err == nil || !strings.Contains(err.Error(), "below") {
		t.Fatalf("v0.5.0 over v0.5.1: err = %v", err)
	}
	if err := run(options{tag: "v0.5.1", checksums: "testdata/checksums.txt", current: filepath.Join(dir, "none.rb"), out: out}); err == nil {
		t.Fatal("a missing -current file: no error")
	}

	// A snapshot: the version from the archive names.
	sums, err := os.ReadFile("testdata/checksums.txt")
	if err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(dir, "checksums.txt")
	if err := os.WriteFile(snap, bytes.ReplaceAll(sums, []byte("0.5.1"), []byte("0.5.2-snapshot-2f463f3")), 0o644); err != nil {
		t.Fatal(err)
	}
	snapOut := filepath.Join(dir, "snapshot.rb")
	if err := run(options{snapshot: true, checksums: snap, out: snapOut}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(snapOut); !bytes.Contains(got, []byte("/releases/download/v0.5.2-snapshot-2f463f3/lode_0.5.2-snapshot-2f463f3_linux_arm64.tar.gz")) {
		t.Fatalf("snapshot formula:\n%s", got)
	}
	if err := run(options{snapshot: true, tag: "v0.5.1", checksums: snap, out: snapOut}); err == nil {
		t.Fatal("-snapshot with -tag: no error")
	}
	// A pre-release is not a release for the tap.
	if err := run(options{tag: "v0.5.2-snapshot-2f463f3", checksums: snap, out: snapOut}); err == nil || !strings.Contains(err.Error(), "stable releases only") {
		t.Fatalf("pre-release tag: err = %v", err)
	}
}

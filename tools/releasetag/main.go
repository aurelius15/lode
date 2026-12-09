// Command releasetag prints the release tag the RELEASE file names, after
// checking it: one line, a stable version (vMAJOR.MINOR.PATCH, no
// pre-release or build part) not below the latest stable tag of the
// remote. CI's cross job runs it (`make release-tag`), so a bad bump fails
// its pull request, and the release job tags and publishes the tag once
// it reaches main (docs/releasing.md). The output is for $GITHUB_OUTPUT; a
// summary goes to standard error.
//
//	go run ./tools/releasetag                  # tag=v0.5.2, new=true
//	go run ./tools/releasetag -file RELEASE -remote origin
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

func main() {
	file := flag.String("file", "RELEASE", "file whose one line is the release tag")
	remote := flag.String("remote", "origin", "git remote whose tags are the releases")
	flag.Parse()
	if err := run(*file, *remote); err != nil {
		fmt.Fprintln(os.Stderr, "releasetag:", err)
		os.Exit(1)
	}
}

func run(file, remote string) error {
	src, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	tag, err := releaseTag(src)
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	out, err := exec.Command("git", "ls-remote", "--tags", "--refs", remote).Output()
	if err != nil {
		if exit, ok := errors.AsType[*exec.ExitError](err); ok {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exit.Stderr)))
		}
		return fmt.Errorf("git ls-remote --tags %s: %w", remote, err)
	}
	p, err := plan(tag, remoteTags(string(out)))
	if err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	switch {
	case !p.New:
		fmt.Fprintf(os.Stderr, "%s names %s, which is tagged already\n", file, p.Tag)
	case p.Latest == "":
		fmt.Fprintf(os.Stderr, "%s names %s, the first release\n", file, p.Tag)
	default:
		fmt.Fprintf(os.Stderr, "%s names %s, a new release after %s\n", file, p.Tag, p.Latest)
	}
	fmt.Printf("tag=%s\nnew=%t\n", p.Tag, p.New)
	return nil
}

// releaseTag returns the tag RELEASE names: its one line, with or without
// a final newline, and nothing else (no spaces, no carriage return), so
// release.yml's comparison with a pushed tag agrees with this one.
func releaseTag(src []byte) (string, error) {
	tag := strings.TrimSuffix(string(src), "\n")
	if tag == "" || strings.ContainsAny(tag, " \t\r\n") {
		return "", fmt.Errorf("want one line with the release tag (v1.2.3), found %q", src)
	}
	return tag, nil
}

// remoteTags returns the tag names in `git ls-remote --tags` output.
func remoteTags(lsRemote string) []string {
	var tags []string
	for line := range strings.Lines(lsRemote) {
		_, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if name, isTag := strings.CutPrefix(ref, "refs/tags/"); ok && isTag && !strings.HasSuffix(name, "^{}") {
			tags = append(tags, name)
		}
	}
	return tags
}

// Plan is what the release job does with the tag RELEASE names.
type Plan struct {
	Tag    string // the tag RELEASE names
	New    bool   // no such tag yet: the release job creates and publishes it
	Latest string // the highest stable tag of the remote ("" if none)
}

// plan checks RELEASE's tag against the remote's tags: it must be a stable
// version, and not below the latest stable one (the tap's formula, which
// `brew install` gives everyone, follows it, so it only moves forward).
// Tags that are not stable versions (pre-releases, anything else) are
// ignored.
func plan(tag string, tags []string) (Plan, error) {
	v, ok := parseStable(tag)
	if !ok {
		if strings.Contains(tag, "-") {
			return Plan{}, fmt.Errorf("names %q: it names stable releases only (vMAJOR.MINOR.PATCH); push a pre-release tag by hand", tag)
		}
		return Plan{}, fmt.Errorf("names %q, not a release tag vMAJOR.MINOR.PATCH", tag)
	}
	p := Plan{Tag: tag, New: true}
	var latest version
	for _, t := range tags {
		if t == tag {
			p.New = false
		}
		if tv, ok := parseStable(t); ok && (p.Latest == "" || tv.compare(latest) > 0) {
			latest, p.Latest = tv, t
		}
	}
	if p.Latest != "" && v.compare(latest) < 0 {
		return Plan{}, fmt.Errorf("names %s, below the latest release %s: it only moves forward", tag, p.Latest)
	}
	return p, nil
}

type version [3]uint64

// stableRE is a stable semantic version tag: no leading zeros, no
// pre-release or build part.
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

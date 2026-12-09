package main

import (
	"os"
	"strings"
	"testing"
)

// RELEASE in the repository names one stable tag (the remote's tags, and
// so the downgrade check, are CI's: `make release-tag`).
func TestRepositoryRelease(t *testing.T) {
	src, err := os.ReadFile("../../RELEASE")
	if err != nil {
		t.Fatal(err)
	}
	tag, err := releaseTag(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan(tag, nil); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseTag(t *testing.T) {
	tests := []struct {
		name, src, want, err string
	}{
		{name: "one line", src: "v0.5.2\n", want: "v0.5.2"},
		{name: "no final newline", src: "v0.5.2", want: "v0.5.2"},
		// The version itself is plan's to check.
		{name: "any word", src: "0.5\n", want: "0.5"},
		{name: "empty", src: "", err: "want one line"},
		{name: "newline only", src: "\n", err: "want one line"},
		{name: "two lines", src: "v0.5.1\nv0.5.2\n", err: "want one line"},
		{name: "blank line after", src: "v0.5.2\n\n", err: "want one line"},
		{name: "trailing space", src: "v0.5.2 \n", err: "want one line"},
		{name: "leading space", src: " v0.5.2\n", err: "want one line"},
		{name: "CRLF", src: "v0.5.2\r\n", err: "want one line"},
		{name: "formula line", src: `url "x", tag: "v0.5.2"`, err: "want one line"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := releaseTag([]byte(tt.src))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("releaseTag = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestRemoteTags(t *testing.T) {
	out := "c3420e1\trefs/tags/v0.3.0\n" +
		"f0750cf\trefs/tags/v0.3.0^{}\n" +
		"35a92ae\trefs/tags/v0.3.1\n" +
		"6ad8f50\trefs/heads/main\n" +
		"\n"
	got := strings.Join(remoteTags(out), " ")
	if want := "v0.3.0 v0.3.1"; got != want {
		t.Fatalf("remoteTags = %q, want %q", got, want)
	}
}

func TestPlan(t *testing.T) {
	released := []string{"v0.1.0", "v0.2.0", "v0.2.1", "v0.3.0", "v0.3.1", "v0.10.0-rc.1", "nightly"}
	tests := []struct {
		name   string
		tag    string
		tags   []string
		want   Plan
		errHas string
	}{
		{name: "already released", tag: "v0.3.1", tags: released, want: Plan{Tag: "v0.3.1", New: false, Latest: "v0.3.1"}},
		{name: "patch bump", tag: "v0.3.2", tags: released, want: Plan{Tag: "v0.3.2", New: true, Latest: "v0.3.1"}},
		{name: "minor bump", tag: "v0.4.0", tags: released, want: Plan{Tag: "v0.4.0", New: true, Latest: "v0.3.1"}},
		{name: "numeric not lexical", tag: "v0.10.0", tags: []string{"v0.9.9"}, want: Plan{Tag: "v0.10.0", New: true, Latest: "v0.9.9"}},
		{name: "first release", tag: "v0.1.0", tags: nil, want: Plan{Tag: "v0.1.0", New: true}},
		{name: "pre-release tags ignored", tag: "v0.3.2", tags: []string{"v0.3.1", "v0.4.0-rc.1"}, want: Plan{Tag: "v0.3.2", New: true, Latest: "v0.3.1"}},
		{name: "downgrade to a new tag", tag: "v0.2.9", tags: released, errHas: "below the latest release v0.3.1"},
		{name: "back to an old release", tag: "v0.3.0", tags: released, errHas: "below the latest release v0.3.1"},
		{name: "pre-release", tag: "v0.4.0-rc.1", tags: released, errHas: "stable releases only"},
		{name: "no v", tag: "0.4.0", tags: released, errHas: "not a release tag"},
		{name: "two parts", tag: "v0.4", tags: released, errHas: "not a release tag"},
		{name: "leading zero", tag: "v0.04.0", tags: released, errHas: "not a release tag"},
		{name: "build metadata", tag: "v0.4.0+1", tags: released, errHas: "not a release tag"},
		{name: "overflow", tag: "v99999999999999999999.0.0", tags: released, errHas: "not a release tag"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := plan(tt.tag, tt.tags)
			if tt.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errHas) {
					t.Fatalf("err = %v, want %q", err, tt.errHas)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("plan = %+v, %v; want %+v", got, err, tt.want)
			}
		})
	}
}

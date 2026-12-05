package main

import (
	"os"
	"strings"
	"testing"
)

// The formula in the repository names one stable tag (the remote's tags,
// and so the downgrade check, are CI's: `make formula-tag`).
func TestRepositoryFormula(t *testing.T) {
	src, err := os.ReadFile("../../Formula/lode.rb")
	if err != nil {
		t.Fatal(err)
	}
	tag, err := formulaTag(src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan(tag, nil); err != nil {
		t.Fatal(err)
	}
}

func TestFormulaTag(t *testing.T) {
	tests := []struct {
		name, src, want, err string
	}{
		{name: "url line", src: "  url \"https://github.com/aurelius15/lode.git\", tag: \"v0.3.1\"\n", want: "v0.3.1"},
		{name: "spacing", src: `url "x", tag:"v1.2.3"`, want: "v1.2.3"},
		{name: "comment mentions the tag", src: "# bump the tag below\nurl \"x\", tag: \"v0.4.0\"\n", want: "v0.4.0"},
		{name: "none", src: `url "x"`, err: "found 0"},
		{name: "two", src: "url \"x\", tag: \"v1.0.0\"\nurl \"y\", tag: \"v1.0.1\"\n", err: "found 2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := formulaTag([]byte(tt.src))
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) {
					t.Fatalf("err = %v, want %q", err, tt.err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("formulaTag = %q, %v; want %q", got, err, tt.want)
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

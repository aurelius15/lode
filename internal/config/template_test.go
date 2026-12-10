package config

import (
	"strings"
	"testing"
)

// `lode config edit` writes the template, so every defaults key it contains
// must say what the key does (SPEC §4).
func TestTemplateCommentsEveryDefault(t *testing.T) {
	for _, k := range DefaultsKeys {
		found := false
		for _, line := range strings.Split(Template, "\n") {
			if !strings.HasPrefix(line, "  "+k+":") {
				continue
			}
			found = true
			if !strings.Contains(line, "#") {
				t.Errorf("template line for %q has no comment: %q", k, line)
			}
		}
		if !found {
			t.Errorf("template misses defaults key %q", k)
		}
	}
}

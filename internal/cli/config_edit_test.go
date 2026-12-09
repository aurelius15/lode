package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/aurelius15/lode/internal/config"
)

func writeEditorScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func newFakeEditor(t *testing.T) (script, outFile string) {
	t.Helper()
	dir := t.TempDir()
	outFile = filepath.Join(dir, "args.txt")
	t.Setenv("LODE_TEST_EDITOR_OUT", outFile)
	script = writeEditorScript(t, dir, "editor.sh", `printf '%s\n' "$@" > "$LODE_TEST_EDITOR_OUT"`)
	return script, outFile
}

func readRecordedArgs(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read recorded editor args: %v", err)
	}
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestEditorCommandPathNotInterpreted(t *testing.T) {
	editor, out := newFakeEditor(t)
	t.Setenv("VISUAL", editor)
	t.Setenv("EDITOR", "")

	workDir := t.TempDir()
	path := filepath.Join(workDir, "dir with space; ' $(touch pwned)", "config.yaml")

	cmd := EditorCommand(path)
	cmd.Dir = workDir
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("EditorCommand(%q): %v\n%s", path, err, combined)
	}

	got := readRecordedArgs(t, out)
	if want := []string{path}; !reflect.DeepEqual(got, want) {
		t.Fatalf("editor args = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(workDir, "pwned")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("shell command in path was executed (stat pwned: %v)", err)
	}
}

func TestEditorCommandWithArgs(t *testing.T) {
	editor, out := newFakeEditor(t)
	t.Setenv("VISUAL", editor+" --wait")
	t.Setenv("EDITOR", "")

	path := filepath.Join(t.TempDir(), "config.yaml")
	cmd := EditorCommand(path)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("EditorCommand(%q): %v\n%s", path, err, combined)
	}

	got := readRecordedArgs(t, out)
	if want := []string{"--wait", path}; !reflect.DeepEqual(got, want) {
		t.Fatalf("editor args = %q, want %q", got, want)
	}
}

func TestEditorCommandPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")

	t.Run("visual_wins_over_editor", func(t *testing.T) {
		editor, out := newFakeEditor(t)
		t.Setenv("VISUAL", editor)
		t.Setenv("EDITOR", "false")

		cmd := EditorCommand(path)
		if combined, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("EditorCommand(%q): %v\n%s", path, err, combined)
		}
		got := readRecordedArgs(t, out)
		if want := []string{path}; !reflect.DeepEqual(got, want) {
			t.Fatalf("editor args = %q, want %q", got, want)
		}
	})

	t.Run("editor_used_when_visual_empty", func(t *testing.T) {
		editor, out := newFakeEditor(t)
		t.Setenv("VISUAL", "")
		t.Setenv("EDITOR", editor)

		cmd := EditorCommand(path)
		if combined, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("EditorCommand(%q): %v\n%s", path, err, combined)
		}
		got := readRecordedArgs(t, out)
		if want := []string{path}; !reflect.DeepEqual(got, want) {
			t.Fatalf("editor args = %q, want %q", got, want)
		}
	})
}

func TestConfigEditCreatesTemplate(t *testing.T) {
	editor, editorOut := newFakeEditor(t)
	t.Setenv("VISUAL", editor)
	t.Setenv("EDITOR", "")

	path := filepath.Join(t.TempDir(), "lode", "config.yaml")
	var out, errOut bytes.Buffer
	if code := ConfigEdit(&out, &errOut, path); code != ExitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, ExitOK, errOut.String())
	}
	if want := fmt.Sprintf("created %s\n", path); out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read created config: %v", err)
	}
	if string(data) != config.Template {
		t.Fatalf("created file does not match config.Template")
	}
	if got := readRecordedArgs(t, editorOut); !reflect.DeepEqual(got, []string{path}) {
		t.Fatalf("editor args = %q, want %q", got, []string{path})
	}
	if !strings.Contains(errOut.String(), "warning: no connections defined") {
		t.Fatalf("stderr = %q, want warning about no connections defined", errOut.String())
	}
}

func TestConfigEditExistingFile(t *testing.T) {
	editor, editorOut := newFakeEditor(t)
	t.Setenv("VISUAL", editor)
	t.Setenv("EDITOR", "")

	path := filepath.Join(t.TempDir(), "config.yaml")
	existing := "connections:\n  - name: local\n    type: redis\n    url: redis://localhost:6379\n"
	if err := os.WriteFile(path, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errOut bytes.Buffer
	if code := ConfigEdit(&out, &errOut, path); code != ExitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, ExitOK, errOut.String())
	}
	if strings.Contains(out.String(), "created") {
		t.Fatalf("stdout = %q, want no created line", out.String())
	}
	if got := readRecordedArgs(t, editorOut); !reflect.DeepEqual(got, []string{path}) {
		t.Fatalf("editor args = %q, want %q", got, []string{path})
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if string(data) != existing {
		t.Fatalf("existing file was modified: got %q, want %q", string(data), existing)
	}
}

func TestConfigEditEditorFailure(t *testing.T) {
	t.Setenv("VISUAL", "false")
	t.Setenv("EDITOR", "")

	path := filepath.Join(t.TempDir(), "config.yaml")
	var out, errOut bytes.Buffer
	if code := ConfigEdit(&out, &errOut, path); code != ExitFailure {
		t.Fatalf("exit = %d, want %d", code, ExitFailure)
	}
	if !strings.Contains(errOut.String(), "error: editor:") {
		t.Fatalf("stderr = %q, want %q", errOut.String(), "error: editor:")
	}
}

func TestConfigEditProblemsAfterEditing(t *testing.T) {
	editor := writeEditorScript(t, t.TempDir(), "write_unknown_key.sh", `cat > "$1" <<'EOF'
unknown_top_key: true
connections:
  - name: local
    type: redis
    url: redis://localhost:6379
EOF`)
	t.Setenv("VISUAL", editor)
	t.Setenv("EDITOR", "")

	path := filepath.Join(t.TempDir(), "config.yaml")
	var out, errOut bytes.Buffer
	if code := ConfigEdit(&out, &errOut, path); code != ExitOK {
		t.Fatalf("exit = %d, want %d; stderr = %q", code, ExitOK, errOut.String())
	}
	if !strings.Contains(errOut.String(), `warning: unknown key "unknown_top_key"`) {
		t.Fatalf("stderr = %q, want warning about unknown key", errOut.String())
	}
}

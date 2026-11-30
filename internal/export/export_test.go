package export

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "dir")
	path := filepath.Join(dir, "out.jsonl")
	if err := WriteFile(path, func(w io.Writer) error { _, err := io.WriteString(w, "a\n"); return err }); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v %v", fi, err)
	}
	if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", di.Mode())
	}
	// Never overwrites.
	if err := WriteFile(path, func(io.Writer) error { return nil }); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("overwrite: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "a\n" {
		t.Fatalf("file changed: %q", data)
	}
	// A failed write leaves no file behind.
	bad := filepath.Join(dir, "bad.jsonl")
	if err := WriteFile(bad, func(io.Writer) error { return errors.New("boom") }); err == nil {
		t.Fatal("write error swallowed")
	}
	if _, err := os.Stat(bad); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("partial file kept: %v", err)
	}
}

func TestHomePaths(t *testing.T) {
	if got := ExpandHome("~/Downloads/x.csv", "/home/u"); got != "/home/u/Downloads/x.csv" {
		t.Errorf("expand: %s", got)
	}
	if got := ExpandHome("~other/x", "/home/u"); got != "~other/x" {
		t.Errorf("~user is not expanded: %s", got)
	}
	if got := ShortenHome("/home/u/Downloads/x.csv", "/home/u"); got != "~/Downloads/x.csv" {
		t.Errorf("shorten: %s", got)
	}
	if got := ShortenHome("/home/user2/x", "/home/u"); got != "/home/user2/x" {
		t.Errorf("shorten other: %s", got)
	}
	now := time.Date(2026, 11, 30, 18, 24, 51, 0, time.UTC)
	if got := DefaultPath("/home/u/Downloads", "kafka-local-orders", "jsonl", now, "/home/u"); got != "~/Downloads/kafka-local-orders-20261130-182451.jsonl" {
		t.Errorf("default path: %s", got)
	}
}

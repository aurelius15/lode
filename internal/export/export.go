// Package export writes exported data (SQL results, Kafka messages) to new
// files: never overwriting, private to the user, directories created as
// needed. It also handles the ~ in path prompts.
package export

import (
	"bufio"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// File modes: exports may hold sensitive data.
const (
	FileMode fs.FileMode = 0o600
	DirMode  fs.FileMode = 0o700
)

// WriteFile creates path (0600) and fills it with write. It never
// overwrites: an existing file is an error (fs.ErrExist). Missing
// directories are created (0700). A failed write removes the file.
func WriteFile(path string, write func(w io.Writer) error) (err error) {
	if err := os.MkdirAll(filepath.Dir(path), DirMode); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, FileMode)
	if err != nil {
		return err // fs.ErrExist when the file exists
	}
	defer func() {
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	w := bufio.NewWriter(file)
	if err := write(w); err != nil {
		return err
	}
	return w.Flush()
}

// DefaultPath is dir/<name>-<YYYYMMDD-HHMMSS>.<ext>, shown with ~ for the
// home directory.
func DefaultPath(dir, name, ext string, now time.Time, home string) string {
	file := fmt.Sprintf("%s-%s.%s", name, now.Format("20060102-150405"), ext)
	return ShortenHome(filepath.Join(dir, file), home)
}

// ExpandHome turns a leading ~ into the home directory.
func ExpandHome(path, home string) string {
	if home == "" {
		return path
	}
	if path == "~" {
		return home
	}
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		return filepath.Join(home, rest)
	}
	return path
}

// ShortenHome shows paths under the home directory as ~/….
func ShortenHome(path, home string) string {
	if home == "" {
		return path
	}
	if rest, ok := strings.CutPrefix(path, home+string(filepath.Separator)); ok {
		return "~/" + rest
	}
	return path
}

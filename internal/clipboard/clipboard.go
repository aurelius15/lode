// Package clipboard copies text to the system clipboard.
//
// It writes an OSC 52 escape sequence to the terminal (works over SSH and in
// most modern terminals) and, on macOS, also pipes the text to pbcopy as a
// fallback for terminals without OSC 52 support (e.g. Terminal.app).
package clipboard

import (
	"encoding/base64"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/charmbracelet/x/term"
)

// Copy copies s to the clipboard.
func Copy(s string) error {
	var errs []error
	// stderr is the terminal while the TUI runs (Bubble Tea owns stdout);
	// skip OSC 52 when it is redirected.
	if term.IsTerminal(os.Stderr.Fd()) {
		if err := WriteOSC52(os.Stderr, s); err != nil {
			errs = append(errs, err)
		}
	}
	if runtime.GOOS == "darwin" {
		if err := pbcopy(s); err != nil {
			errs = append(errs, err)
		} else {
			return nil
		}
	}
	return errors.Join(errs...)
}

// OSC52 returns the escape sequence that sets the clipboard to s.
func OSC52(s string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(s)) + "\a"
}

// WriteOSC52 writes the OSC 52 sequence for s to w.
func WriteOSC52(w io.Writer, s string) error {
	_, err := io.WriteString(w, OSC52(s))
	return err
}

func pbcopy(s string) error {
	path, err := exec.LookPath("pbcopy")
	if err != nil {
		return err
	}
	cmd := exec.Command(path)
	cmd.Stdin = strings.NewReader(s)
	return cmd.Run()
}

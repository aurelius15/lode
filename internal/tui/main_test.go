package tui

import (
	"os"
	"testing"

	"github.com/charmbracelet/bubbles/cursor"

	"github.com/aurelius15/lode/internal/tui/components"
)

func TestMain(m *testing.M) {
	// Static cursors: drive drops cursor blinks, so a blinking cursor
	// renders as a static one there anyway, and only made runCmd wait out
	// a 530 ms blink timer after every focus and keystroke (most of this
	// package's test time, before; see components.CursorMode).
	components.CursorMode = cursor.CursorStatic
	os.Exit(m.Run())
}

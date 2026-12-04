package components

import (
	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
)

// CursorMode is the cursor mode of every text input and text area made by
// NewTextInput and NewTextArea: blinking. Tests that drive the models
// synchronously set cursor.CursorStatic, so that focusing or typing does
// not start a 530 ms blink timer they would have to wait out; they never
// deliver the blink messages, so the cursor renders the same either way.
var CursorMode = cursor.CursorBlink

// NewTextInput returns textinput.New() with its cursor in CursorMode.
// Every text input in the TUI is made with it.
func NewTextInput() textinput.Model {
	ti := textinput.New() //nolint:forbidigo // the one place it is allowed
	_ = ti.Cursor.SetMode(CursorMode)
	return ti
}

// NewTextArea returns textarea.New() with its cursor in CursorMode.
// Every text area in the TUI is made with it.
func NewTextArea() textarea.Model {
	ta := textarea.New() //nolint:forbidigo // the one place it is allowed
	_ = ta.Cursor.SetMode(CursorMode)
	return ta
}

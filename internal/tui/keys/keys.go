// Package keys defines the key bindings shared by all screens (SPEC §6.2).
package keys

import "github.com/charmbracelet/bubbles/key"

// Global bindings.
var (
	Up       = key.NewBinding(key.WithKeys("up", "k"), key.WithHelp("↑/k", "move up"))
	Down     = key.NewBinding(key.WithKeys("down", "j"), key.WithHelp("↓/j", "move down"))
	PageUp   = key.NewBinding(key.WithKeys("pgup", "ctrl+u"), key.WithHelp("pgup", "page up"))
	PageDown = key.NewBinding(key.WithKeys("pgdown", "ctrl+d"), key.WithHelp("pgdn", "page down"))
	Top      = key.NewBinding(key.WithKeys("g", "home"), key.WithHelp("g", "top"))
	Bottom   = key.NewBinding(key.WithKeys("G", "end"), key.WithHelp("G", "bottom"))
	Enter    = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "open"))
	Esc      = key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "back / clear filter"))
	Filter   = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	Refresh  = key.NewBinding(key.WithKeys("r"), key.WithHelp("r", "refresh"))
	Copy     = key.NewBinding(key.WithKeys("y"), key.WithHelp("y", "copy name"))
	Home     = key.NewBinding(key.WithKeys("h"), key.WithHelp("h", "home"))
	Help     = key.NewBinding(key.WithKeys("?"), key.WithHelp("?", "help"))
	Cancel   = key.NewBinding(key.WithKeys("ctrl+c"), key.WithHelp("ctrl+c", "cancel / quit"))
	Quit     = key.NewBinding(key.WithKeys("q"), key.WithHelp("q", "quit"))
	Side     = key.NewBinding(key.WithKeys("v"), key.WithHelp("v", "toggle side panel"))
	NextTab  = key.NewBinding(key.WithKeys("tab"), key.WithHelp("tab", "next tab"))
	PrevTab  = key.NewBinding(key.WithKeys("shift+tab"), key.WithHelp("shift+tab", "previous tab"))
	Tab1     = key.NewBinding(key.WithKeys("1"))
	Tab2     = key.NewBinding(key.WithKeys("2"))
	Tab3     = key.NewBinding(key.WithKeys("3"))
	Tab4     = key.NewBinding(key.WithKeys("4"))
	// Switch opens the quick-switch overlay (SPEC §6.2).
	Switch = key.NewBinding(key.WithKeys("ctrl+o"), key.WithHelp("ctrl+o", "switch connection"))
	// Handoff opens usql / redis-cli on the connection (SPEC §6.7).
	Handoff = key.NewBinding(key.WithKeys("u"), key.WithHelp("u", "usql / redis-cli"))
	// Kcat opens kcat on the Kafka Topics and Messages tabs (SPEC §6.7);
	// there it takes precedence over k for "up".
	Kcat = key.NewBinding(key.WithKeys("k"), key.WithHelp("k", "kcat"))
	// CopyExport, in an export dialog, copies what would be exported to
	// the clipboard instead of writing the file (SPEC §6.4, §6.6).
	CopyExport = key.NewBinding(key.WithKeys("ctrl+y"), key.WithHelp("ctrl+y", "copy"))
)

// List and grid bindings (SPEC §6.1).
var (
	SortPrev = key.NewBinding(key.WithKeys("<"), key.WithHelp("<", "previous sort column"))
	SortNext = key.NewBinding(key.WithKeys(">"), key.WithHelp(">", "next sort column"))
	SortDir  = key.NewBinding(key.WithKeys("S"), key.WithHelp("S", "sort direction"))
	Left     = key.NewBinding(key.WithKeys("left"), key.WithHelp("←", "column left"))
	Right    = key.NewBinding(key.WithKeys("right"), key.WithHelp("→", "column right"))
)

// Home screen bindings.
var (
	Check      = key.NewBinding(key.WithKeys("c"), key.WithHelp("c", "check connection"))
	EditConfig = key.NewBinding(key.WithKeys("e"), key.WithHelp("e", "edit config"))
	// Add opens the add-connection form.
	Add = key.NewBinding(key.WithKeys("a"), key.WithHelp("a", "add connection"))
)

// TabIndex returns the 0-based tab for a 1–4 key, or -1.
func TabIndex(k string) int {
	switch k {
	case "1", "2", "3", "4":
		return int(k[0] - '1')
	}
	return -1
}

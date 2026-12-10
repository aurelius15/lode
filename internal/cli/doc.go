package cli

import (
	"fmt"
	"strings"
)

// Doc describes a command or a flag. The usage text (Usage) and the man
// page (ManPage) are both generated from Commands and Flags, so they cannot
// drift apart.
type Doc struct {
	// Synopsis is the usage form, e.g. "lode check [name...]" or
	// "--config <path>"; <x> is a placeholder.
	Synopsis string
	// Summary is the one-line description of the usage text.
	Summary string
	// Detail is the man page paragraph (plain text).
	Detail string
}

// Title is the one-line description of lode.
const Title = "terminal UI for MySQL, MariaDB, PostgreSQL, Redis and Kafka"

// Commands are lode's subcommands, in usage order (SPEC §5).
var Commands = []Doc{
	{
		Synopsis: "lode",
		Summary:  "open the connection picker",
		Detail: "Opens the connection picker: every connection from the config with its type, " +
			"environment and a live status. enter opens a connection's workspace; c checks the " +
			"selected connection again; a adds a connection through a form (ctrl+t tests it, " +
			"ctrl+s appends it to the config file); e edits the config.",
	},
	{
		Synopsis: "lode <name> [--tab <tab>]",
		Summary:  "open a connection directly",
		Detail: "Opens the workspace of connection name, on tab when --tab is given (the tab's " +
			"name or number, e.g. query or 2).",
	},
	{
		Synopsis: "lode ls",
		Summary:  "list connections",
		Detail: "Prints every connection: name, type, env, whether it is read-only and whether " +
			"lode mcp serves it (yes, named: only when named, no: mcp: false). Config problems " +
			"go to standard error.",
	},
	{
		Synopsis: "lode check [<name>...]",
		Summary:  "connect and ping, exit 1 on any failure",
		Detail: "Connects to and pings the named connections (all when none is named) in " +
			"parallel and prints their status, server version and latency. Exits 1 when any " +
			"check fails or a name is unknown.",
	},
	{
		Synopsis: "lode mcp [<name>...]",
		Summary:  "serve connections to coding agents over MCP, read-only",
		Detail: "Runs a Model Context Protocol server on standard input and output for coding " +
			"agents such as Claude Code (claude mcp add lode -- lode mcp). Its tools list schemas " +
			"and tables, run read-only SQL, scan and read Redis keys, run Redis commands that " +
			"cannot write, and read Kafka topics, messages, groups and brokers. It serves the " +
			"named connections, or every connection except env: prod ones without mcp: true " +
			"when none is named, and never one with mcp: false. Every connection is read-only " +
			"here whatever its readonly: says; see AGENTS.",
	},
	{
		Synopsis: "lode config path | edit",
		Summary:  "print the config path / open it in $EDITOR",
		Detail: "path prints the config file's path. edit creates the file from a commented " +
			"template if it does not exist, opens it in $VISUAL or $EDITOR (default vi) and " +
			"reports config problems afterwards.",
	},
	{
		Synopsis: "lode version",
		Summary:  "print the version",
		Detail:   "Prints the version, commit, build date, Go version and platform.",
	},
	{
		Synopsis: "lode help",
		Summary:  "show this help",
		Detail:   "Prints the usage summary; also -h and --help.",
	},
}

// Flags are lode's flags; they may appear anywhere on the command line.
var Flags = []Doc{
	{
		Synopsis: "--config <path>",
		Summary:  "config file (default $LODE_CONFIG, then ~/.config/lode/config.yaml)",
		Detail:   "Reads the config from path instead of $LODE_CONFIG or ~/.config/lode/config.yaml.",
	},
	{
		Synopsis: "--debug",
		Summary:  "write a debug log to ~/.local/state/lode/debug.log",
		Detail: "Appends a debug log to ~/.local/state/lode/debug.log (mode 0600): connections, " +
			"requests, timings and errors. Secrets are never logged.",
	},
	{
		Synopsis: "--tab <tab>",
		Summary:  "tab to open with lode <name> (name or number)",
		Detail:   "The workspace tab to open with lode name: its name (tables, keys, groups, ...) or number (1-4).",
	},
	{
		Synopsis: "--version",
		Summary:  "print the version",
		Detail:   "Same as lode version.",
	},
	{
		Synopsis: "-h, --help",
		Summary:  "show this help",
		Detail:   "Prints the usage summary.",
	},
}

// Usage is printed by `lode help` and on argument errors.
var Usage = usage()

func usage() string {
	var b strings.Builder
	b.WriteString("lode — " + Title + "\n\nUsage:\n")
	writeDocs(&b, Commands)
	b.WriteString("\nFlags:\n")
	writeDocs(&b, Flags)
	return b.String()
}

func writeDocs(b *strings.Builder, docs []Doc) {
	w := 0
	for _, d := range docs {
		w = max(w, len(d.Synopsis))
	}
	for _, d := range docs {
		fmt.Fprintf(b, "  %-*s   %s\n", w, d.Synopsis, d.Summary)
	}
}

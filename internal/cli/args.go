// Package cli implements lode's command-line interface: argument parsing and
// the ls, check, config and version subcommands.
package cli

import (
	"errors"
	"fmt"
	"strings"
)

// Command is the subcommand to run.
type Command int

// Commands.
const (
	CmdTUI Command = iota
	CmdLs
	CmdCheck
	CmdConfigPath
	CmdConfigEdit
	CmdVersion
	CmdHelp
)

// Invocation is the parsed command line.
type Invocation struct {
	Command    Command
	ConfigFlag string
	Debug      bool
	// Open is the connection to open directly (`lode <name>`).
	Open string
	// Tab is the tab to open with --tab.
	Tab string
	// Names are the connections given to `lode check`.
	Names []string
}

// Usage is printed by `lode help` and on argument errors.
const Usage = `lode — terminal UI for MySQL, MariaDB, PostgreSQL, Redis and Kafka

Usage:
  lode                         open the connection picker
  lode <name> [--tab <tab>]    open a connection directly
  lode ls                      list connections
  lode check [name...]         connect and ping, exit 1 on any failure
  lode config path | edit      print the config path / open it in $EDITOR
  lode version                 print the version

Flags:
  --config <path>   config file (default $LODE_CONFIG, then ~/.config/lode/config.yaml)
  --debug           write a debug log to ~/.local/state/lode/debug.log
  --tab <tab>       tab to open with lode <name> (name or number)
  -h, --help        show this help
`

// ErrUsage wraps argument errors.
var ErrUsage = errors.New("usage")

// Parse parses os.Args[1:]. Flags may appear anywhere. Subcommand names take
// precedence over connection names.
func Parse(args []string) (Invocation, error) {
	var inv Invocation
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(a, "-") || a == "-" {
			pos = append(pos, a)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		takeValue := func() (string, error) {
			if hasVal {
				return val, nil
			}
			if i+1 >= len(args) {
				return "", fmt.Errorf("%w: %s needs a value", ErrUsage, a)
			}
			i++
			return args[i], nil
		}
		var err error
		switch name {
		case "config":
			inv.ConfigFlag, err = takeValue()
		case "tab":
			inv.Tab, err = takeValue()
		case "debug":
			inv.Debug = true
		case "h", "help":
			inv.Command = CmdHelp
			return inv, nil
		case "version":
			inv.Command = CmdVersion
			return inv, nil
		default:
			return inv, fmt.Errorf("%w: unknown flag %s", ErrUsage, a)
		}
		if err != nil {
			return inv, err
		}
	}

	if len(pos) == 0 {
		if inv.Tab != "" {
			return inv, fmt.Errorf("%w: --tab needs a connection name", ErrUsage)
		}
		return inv, nil
	}
	switch pos[0] {
	case "ls":
		inv.Command = CmdLs
		if len(pos) > 1 {
			return inv, fmt.Errorf("%w: ls takes no arguments", ErrUsage)
		}
	case "check":
		inv.Command = CmdCheck
		if len(pos) > 1 {
			inv.Names = pos[1:]
		}
	case "config":
		if len(pos) != 2 {
			return inv, fmt.Errorf("%w: config needs path or edit", ErrUsage)
		}
		switch pos[1] {
		case "path":
			inv.Command = CmdConfigPath
		case "edit":
			inv.Command = CmdConfigEdit
		default:
			return inv, fmt.Errorf("%w: unknown config subcommand %q", ErrUsage, pos[1])
		}
	case "version":
		inv.Command = CmdVersion
	case "help":
		inv.Command = CmdHelp
	default:
		if len(pos) > 1 {
			return inv, fmt.Errorf("%w: unexpected argument %q", ErrUsage, pos[1])
		}
		inv.Command = CmdTUI
		inv.Open = pos[0]
	}
	if inv.Tab != "" && inv.Open == "" {
		return inv, fmt.Errorf("%w: --tab needs a connection name", ErrUsage)
	}
	return inv, nil
}

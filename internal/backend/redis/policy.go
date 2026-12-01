package redis

import (
	"errors"
	"strconv"
	"strings"
)

// SplitArgs splits a console line into arguments the way redis-cli does
// (sdssplitargs): white space separates arguments; "double quotes" support
// \n \r \t \b \a \\ \" and \xHH escapes; 'single quotes' only \'; a
// closing quote must be followed by white space or the end.
func SplitArgs(line string) ([]string, error) {
	var args []string
	i, n := 0, len(line)
	for {
		for i < n && isSpace(line[i]) {
			i++
		}
		if i >= n {
			return args, nil
		}
		var cur []byte
		inDouble, inSingle, done := false, false, false
		for !done {
			if i >= n {
				if inDouble || inSingle {
					return nil, errors.New("unbalanced quotes")
				}
				break
			}
			c := line[i]
			switch {
			case inDouble:
				switch {
				case c == '\\' && i+3 < n && line[i+1] == 'x' && isHex(line[i+2]) && isHex(line[i+3]):
					b, _ := strconv.ParseUint(line[i+2:i+4], 16, 8)
					cur = append(cur, byte(b))
					i += 3
				case c == '\\' && i+1 < n:
					i++
					switch line[i] {
					case 'n':
						cur = append(cur, '\n')
					case 'r':
						cur = append(cur, '\r')
					case 't':
						cur = append(cur, '\t')
					case 'b':
						cur = append(cur, '\b')
					case 'a':
						cur = append(cur, '\a')
					default:
						cur = append(cur, line[i])
					}
				case c == '"':
					if i+1 < n && !isSpace(line[i+1]) {
						return nil, errors.New("closing quote must be followed by a space")
					}
					done = true
				default:
					cur = append(cur, c)
				}
			case inSingle:
				switch {
				case c == '\\' && i+1 < n && line[i+1] == '\'':
					i++
					cur = append(cur, '\'')
				case c == '\'':
					if i+1 < n && !isSpace(line[i+1]) {
						return nil, errors.New("closing quote must be followed by a space")
					}
					done = true
				default:
					cur = append(cur, c)
				}
			default:
				switch {
				case isSpace(c):
					done = true
				case c == '"':
					inDouble = true
				case c == '\'':
					inSingle = true
				default:
					cur = append(cur, c)
				}
			}
			i++
		}
		args = append(args, string(cur))
	}
}

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

// CommandName returns the command as shown in messages: upper case, with
// the subcommand of container commands ("CONFIG SET"). Arguments are never
// included, so it is safe to log.
func CommandName(args []string) string {
	if len(args) == 0 {
		return ""
	}
	name := strings.ToUpper(args[0])
	if containers[strings.ToLower(args[0])] && len(args) > 1 {
		name += " " + strings.ToUpper(args[1])
	}
	return name
}

// containers are commands whose first argument is a subcommand.
var containers = map[string]bool{
	"acl": true, "client": true, "cluster": true, "command": true, "config": true,
	"function": true, "latency": true, "memory": true, "module": true, "object": true,
	"pubsub": true, "script": true, "slowlog": true, "xgroup": true, "xinfo": true,
}

// Sensitive reports whether a command carries a secret and must never be
// written to the history file or the debug log (SPEC §7.3): AUTH,
// HELLO … AUTH, CONFIG SET of a password, MIGRATE … AUTH / AUTH2 and
// ACL SETUSER (its rules may hold >password or #hash).
func Sensitive(args []string) bool {
	if len(args) == 0 {
		return false
	}
	cmd := strings.ToLower(args[0])
	sub := ""
	if len(args) > 1 {
		sub = strings.ToLower(args[1])
	}
	switch cmd {
	case "auth":
		return true
	case "hello", "migrate":
		for _, a := range args[1:] {
			if a := strings.ToLower(a); a == "auth" || a == "auth2" {
				return true
			}
		}
	case "config":
		if sub == "set" {
			for i := 2; i < len(args); i += 2 {
				p := strings.ToLower(args[i])
				if strings.Contains(p, "pass") || strings.Contains(p, "auth") {
					return true
				}
			}
		}
	case "acl":
		return sub == "setuser"
	}
	return false
}

// blocked are never sent, whatever the connection (SPEC §6.5), with the
// explanation shown instead.
var blocked = map[string]string{
	"monitor":  "MONITOR is blocked: it streams every command and is too heavy for production (use redis-cli if you really need it)",
	"shutdown": "SHUTDOWN is blocked in lode",
	"debug":    "DEBUG is blocked in lode: it can crash or stall the server",
	"keys":     "KEYS is blocked: it blocks the server while it walks every key — the Keys tab browses with SCAN",
	"sync":     "SYNC is blocked: it starts a replication stream",
	"psync":    "PSYNC is blocked: it starts a replication stream",
}

// connectionState commands change the state of one pooled connection,
// which the console does not keep between commands.
var connectionState = map[string]string{
	"multi":        "transactions",
	"exec":         "transactions",
	"discard":      "transactions",
	"watch":        "transactions",
	"unwatch":      "transactions",
	"auth":         "authentication (set the user and password in the config)",
	"hello":        "protocol negotiation",
	"reset":        "connection resets",
	"quit":         "closing the connection",
	"readonly":     "replica reads",
	"readwrite":    "replica reads",
	"asking":       "cluster redirects",
	"unsubscribe":  "unsubscribing (esc leaves a subscription)",
	"punsubscribe": "unsubscribing (esc leaves a subscription)",
	"sunsubscribe": "unsubscribing (esc leaves a subscription)",
}

// clientState are CLIENT subcommands that change the connection's state.
var clientState = map[string]bool{"reply": true, "tracking": true, "caching": true, "no-evict": true, "no-touch": true}

// confirmFirst are destructive commands that need a confirmation (typed
// connection name on env: prod; SPEC §6.5).
var confirmFirst = map[string]bool{
	"FLUSHDB": true, "FLUSHALL": true, "CONFIG SET": true, "CLIENT KILL": true,
	"SCRIPT FLUSH": true, "FUNCTION FLUSH": true,
}

// NeedsConfirm reports whether a command needs a confirmation first.
func NeedsConfirm(args []string) bool { return confirmFirst[CommandName(args)] }

// blockedReason returns why args are never sent, or "".
func blockedReason(args []string, cluster bool) string {
	cmd := strings.ToLower(args[0])
	if r, ok := blocked[cmd]; ok {
		return r
	}
	if what, ok := connectionState[cmd]; ok {
		return CommandName(args) + " is not supported in the console: it runs each command on a pooled connection, which rules out " + what + " — use redis-cli"
	}
	if cmd == "client" && len(args) > 1 && clientState[strings.ToLower(args[1])] {
		return CommandName(args) + " is not supported in the console: it changes a pooled connection's state — use redis-cli"
	}
	if cmd == "select" && cluster {
		return "SELECT is not available in cluster mode: it has only DB 0"
	}
	return ""
}

// scripts may write whatever their flags say; only their _RO variants
// are allowed on read-only connections.
var scripts = map[string]string{"eval": "EVAL_RO", "evalsha": "EVALSHA_RO", "fcall": "FCALL_RO"}

// writeMarks are the flags and ACL categories refused on read-only
// connections (SPEC §6.5): writes, administration and dangerous commands.
// Scripts, which may write whatever their flags say, are refused through
// scripts.
var writeMarks = []string{"write", "admin", "@write", "@admin", "@dangerous"}

// readOnlyReason returns why f must not run on a read-only connection, or
// "".
func readOnlyReason(args []string, f CommandFlags) string {
	name := CommandName(args)
	const suffix = ": refused on a read-only connection (set readonly: false to allow it)"
	if ro, ok := scripts[strings.ToLower(args[0])]; ok {
		return name + " may write" + suffix + "; use " + ro
	}
	if confirmFirst[name] {
		return name + " is destructive" + suffix
	}
	for _, m := range writeMarks {
		if f.Has(m) {
			return name + " is flagged " + m + suffix
		}
	}
	return ""
}

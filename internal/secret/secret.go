// Package secret resolves credential sources from the config file:
// passwords, and user names (which are not secret, but may be kept with
// the password in a keychain, a password manager or the environment).
//
// Supported sources:
//
//	keychain:<service>/<account>  macOS keychain via /usr/bin/security
//	env:<VAR>                     environment variable
//	cmd:<shell command>           stdout of `sh -c <command>`, trimmed
//	anything else                 the value itself (for a password: plain
//	                              text, discouraged)
//
// Resolved values are wrapped in Value, which never prints its content.
package secret

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Source kinds.
const (
	KindNone     = ""
	KindKeychain = "keychain"
	KindEnv      = "env"
	KindCmd      = "cmd"
	KindPlain    = "plain"
)

// SecurityPath is the macOS keychain CLI.
const SecurityPath = "/usr/bin/security"

// DefaultTimeout bounds how long resolving one source may take. It is
// generous because keychain and password-manager CLIs may wait for the user
// to approve access.
const DefaultTimeout = 30 * time.Second

// Kind returns the kind of a password source.
func Kind(src string) string {
	switch {
	case src == "":
		return KindNone
	case strings.HasPrefix(src, "keychain:"):
		return KindKeychain
	case strings.HasPrefix(src, "env:"):
		return KindEnv
	case strings.HasPrefix(src, "cmd:"):
		return KindCmd
	default:
		return KindPlain
	}
}

// IsPlain reports whether src is a plain-text password.
func IsPlain(src string) bool { return Kind(src) == KindPlain }

// Describe returns a display-safe description of a source: the source itself
// for keychain/env/cmd, a placeholder for plain text and "none" when empty.
func Describe(src string) string {
	switch Kind(src) {
	case KindNone:
		return "none"
	case KindPlain:
		return "plain text (hidden)"
	default:
		return src
	}
}

// Validate checks the syntax of a source without resolving it.
func Validate(src string) error {
	switch Kind(src) {
	case KindKeychain:
		_, _, err := parseKeychain(src)
		return err
	case KindEnv:
		if strings.TrimSpace(strings.TrimPrefix(src, "env:")) == "" {
			return errors.New("env: needs a variable name")
		}
	case KindCmd:
		if strings.TrimSpace(strings.TrimPrefix(src, "cmd:")) == "" {
			return errors.New("cmd: needs a command")
		}
	}
	return nil
}

func parseKeychain(src string) (service, account string, err error) {
	rest := strings.TrimPrefix(src, "keychain:")
	service, account, ok := strings.Cut(rest, "/")
	if !ok || service == "" || account == "" {
		return "", "", errors.New("keychain: source must be keychain:<service>/<account>")
	}
	return service, account, nil
}

// Value is a resolved secret. Its String, GoString and Format methods
// redact the content so it cannot leak through logging or %v.
type Value struct{ v string }

// New wraps s in a Value.
func New(s string) Value { return Value{v: s} }

// Reveal returns the secret. Call it only where the secret is handed to a
// driver.
func (v Value) Reveal() string { return v.v }

// IsEmpty reports whether the secret is empty.
func (v Value) IsEmpty() bool { return v.v == "" }

// String implements fmt.Stringer and never returns the secret.
func (v Value) String() string {
	if v.v == "" {
		return ""
	}
	return "[redacted]"
}

// GoString implements fmt.GoStringer.
func (v Value) GoString() string { return "secret.Value{[redacted]}" }

// Format implements fmt.Formatter so every verb is redacted.
func (v Value) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(v.String())) }

// MarshalText implements encoding.TextMarshaler, keeping secrets out of
// JSON / YAML encodings.
func (v Value) MarshalText() ([]byte, error) { return []byte(v.String()), nil }

// Runner runs an external command and returns its stdout.
type Runner func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)

// Resolver turns sources into values. The zero value is not usable; use
// NewResolver.
type Resolver struct {
	// Run executes commands (keychain lookups and cmd: sources).
	Run Runner
	// LookupEnv reads environment variables.
	LookupEnv func(string) (string, bool)
	// GOOS is the operating system, used to reject keychain: off macOS.
	GOOS string
	// Timeout bounds each resolution.
	Timeout time.Duration

	cache bool
	mu    sync.Mutex
	vals  map[string]Value
}

// NewResolver returns a resolver using the real environment. When cache is
// true, resolved values are kept in memory for the life of the process so
// that keychain or password-manager prompts appear only once; Reread
// replaces a cached value.
func NewResolver(cache bool) *Resolver {
	return &Resolver{
		Run:       runCommand,
		LookupEnv: os.LookupEnv,
		GOOS:      runtime.GOOS,
		Timeout:   DefaultTimeout,
		cache:     cache,
		vals:      map[string]Value{},
	}
}

// Resolve returns the secret for src. An empty src resolves to an empty
// Value. Errors never contain the secret.
func (r *Resolver) Resolve(ctx context.Context, src string) (Value, error) {
	if src == "" {
		return Value{}, nil
	}
	if r.cache {
		r.mu.Lock()
		v, ok := r.vals[src]
		r.mu.Unlock()
		if ok {
			return v, nil
		}
	}
	v, err := r.resolve(ctx, src)
	if err != nil {
		return Value{}, err
	}
	if r.cache {
		r.mu.Lock()
		r.vals[src] = v
		r.mu.Unlock()
	}
	return v, nil
}

// Reread resolves src again, ignoring the cache, and caches the new value.
// changed reports that a value was cached for src before and differs from
// the new one, so whatever was opened with the old value holds a stale
// secret. On error the cached value is kept: a denied or timed-out prompt
// does not take away a value that worked. An empty src resolves to an
// empty Value. Errors never contain the secret.
func (r *Resolver) Reread(ctx context.Context, src string) (v Value, changed bool, err error) {
	if src == "" {
		return Value{}, false, nil
	}
	v, err = r.resolve(ctx, src)
	if err != nil {
		return Value{}, false, err
	}
	if r.cache {
		r.mu.Lock()
		old, ok := r.vals[src]
		r.vals[src] = v
		r.mu.Unlock()
		changed = ok && old.v != v.v
	}
	return v, changed, nil
}

func (r *Resolver) resolve(ctx context.Context, src string) (Value, error) {
	if r.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.Timeout)
		defer cancel()
	}
	switch Kind(src) {
	case KindKeychain:
		service, account, err := parseKeychain(src)
		if err != nil {
			return Value{}, err
		}
		if r.GOOS != "darwin" {
			return Value{}, fmt.Errorf("%s: keychain is only supported on macOS", src)
		}
		out, err := r.Run(ctx, nil, SecurityPath, "find-generic-password", "-s", service, "-a", account, "-w")
		if err != nil {
			return Value{}, fmt.Errorf("%s: %w", src, keychainError(err))
		}
		return New(trimNewline(string(out))), nil
	case KindEnv:
		name := strings.TrimSpace(strings.TrimPrefix(src, "env:"))
		if name == "" {
			return Value{}, errors.New("env: needs a variable name")
		}
		val, ok := r.LookupEnv(name)
		if !ok {
			return Value{}, fmt.Errorf("%s: environment variable %s is not set", src, name)
		}
		return New(val), nil
	case KindCmd:
		command := strings.TrimSpace(strings.TrimPrefix(src, "cmd:"))
		if command == "" {
			return Value{}, errors.New("cmd: needs a command")
		}
		out, err := r.Run(ctx, nil, "/bin/sh", "-c", command)
		if err != nil {
			return Value{}, fmt.Errorf("%s: %w", src, err)
		}
		return New(strings.TrimSpace(string(out))), nil
	default:
		return New(src), nil
	}
}

// trimNewline removes the single trailing newline `security -w` prints,
// keeping any other whitespace that may be part of the password.
func trimNewline(s string) string {
	s = strings.TrimSuffix(s, "\n")
	return strings.TrimSuffix(s, "\r")
}

// ExitError is returned by the default runner when a command exits non-zero.
// Stderr holds the first line of the command's stderr (truncated); stdout is
// never included because it may hold the secret.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("exit status %d: %s", e.Code, e.Stderr)
	}
	return fmt.Sprintf("exit status %d", e.Code)
}

// keychainNotFound is the exit code of `security find-generic-password` when
// no item matches.
const keychainNotFound = 44

func keychainError(err error) error {
	var ee *ExitError
	if errors.As(err, &ee) && ee.Code == keychainNotFound {
		return errors.New("keychain item not found")
	}
	return err
}

func runCommand(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Stdin = nil
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("timed out: %w", ctx.Err())
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &ExitError{Code: exitErr.ExitCode(), Stderr: firstLine(stderr.String(), 200)}
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// RunCommand is the default Runner, exported for other packages that shell
// out for credentials (e.g. the AWS CLI for MSK IAM).
var RunCommand Runner = runCommand

func firstLine(s string, limit int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > limit {
		s = s[:limit] + "…"
	}
	return s
}

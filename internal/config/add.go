package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/aurelius15/lode/internal/secret"
)

// Entry is a connection to add to the config file (the home screen's add
// form). It has the keys of Connection; empty values are left out of the
// file.
type Entry struct {
	Name     string     `yaml:"name"`
	Type     Type       `yaml:"type"`
	URL      string     `yaml:"url,omitempty"`
	Username string     `yaml:"username,omitempty"`
	Password string     `yaml:"password,omitempty"`
	Mode     string     `yaml:"mode,omitempty"`
	Brokers  []string   `yaml:"brokers,omitempty,flow"`
	TLS      bool       `yaml:"tls,omitempty"`
	SASL     *EntrySASL `yaml:"sasl,omitempty"`
	Env      Env        `yaml:"env,omitempty"`
	ReadOnly *bool      `yaml:"readonly,omitempty"`
}

// EntrySASL is the sasl block of a Kafka Entry.
type EntrySASL struct {
	Mechanism string `yaml:"mechanism"`
	Username  string `yaml:"username,omitempty"`
	Password  string `yaml:"password,omitempty"`
	Region    string `yaml:"region,omitempty"`
	Profile   string `yaml:"profile,omitempty"`
}

// YAML renders the entry as one item of the connections list ("- name: …"),
// not indented, ending with a newline.
func (e Entry) YAML() (string, error) {
	b, err := yaml.Marshal([]Entry{e})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// Check validates the entry the way Load validates a connection, plus the
// add form's stricter rules: passwords must come from a password source
// (env:, cmd:, keychain:), never plain text in the file or in the URL. It
// returns the connection as Load would read it back, and its problems.
func (e Entry) Check() (Connection, []Problem) {
	item, err := e.YAML()
	if err != nil {
		return Connection{Name: e.Name}, []Problem{{Severity: SeverityError, Conn: e.Name, Msg: err.Error()}}
	}
	cfg := Parse("", []byte("connections:\n"+indent(item, "  ")))
	var conn Connection
	if len(cfg.Connections) == 1 {
		conn = cfg.Connections[0]
	} else {
		conn.Name = e.Name
	}
	var probs []Problem
	for _, p := range cfg.Problems {
		// Plain-text warnings become the errors below.
		if !strings.Contains(p.Msg, "plain-text") {
			probs = append(probs, p)
		}
	}
	strict := func(msg string) {
		probs = append(probs, Problem{Severity: SeverityError, Conn: conn.Name, Msg: msg})
		conn.Valid = false
	}
	if conn.URLHasPassword() {
		strict("url must not contain a password; put a password source in password")
	}
	if slices.ContainsFunc([]string{e.Password, e.saslPassword()}, secret.IsPlain) {
		strict("password must be env:VAR, cmd:<command> or keychain:<service>/<account>, not the password itself")
	}
	// Errors first: the form shows the first problem.
	var errs, warns []Problem
	for _, p := range probs {
		if p.Severity == SeverityError {
			errs = append(errs, p)
		} else {
			warns = append(warns, p)
		}
	}
	return conn, append(errs, warns...)
}

func (e Entry) saslPassword() string {
	if e.SASL == nil {
		return ""
	}
	return e.SASL.Password
}

// Add appends e to the connections list of the config file at path,
// creating the file from Template if it does not exist. The rest of the
// file — comments, order, anchors, formatting — is kept as it is: the
// entry is inserted as text after the last item of the list. Before the
// file is replaced, the result is parsed again and must hold every
// existing connection and setting unchanged plus the new entry; otherwise
// nothing is written. A symlinked config is written through the link.
func Add(path string, e Entry) error {
	conn, probs := e.Check()
	for _, p := range probs {
		if p.Severity == SeverityError {
			return errors.New(p.Msg)
		}
	}
	if _, err := EnsureFile(path); err != nil {
		return fmt.Errorf("create config: %w", err)
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return err
	}
	info, err := os.Stat(real)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(real)
	if err != nil {
		return err
	}
	old := Parse(path, data)
	if _, dup := old.Lookup(conn.Name); dup {
		return fmt.Errorf("a connection named %q already exists", conn.Name)
	}
	item, err := e.YAML()
	if err != nil {
		return err
	}
	out, err := insertConnection(data, item)
	if err != nil {
		return err
	}
	if err := verifyAdded(old, Parse(path, out), conn); err != nil {
		return err
	}
	return writeFileAtomic(real, out, info.Mode().Perm())
}

// errManual ends every "cannot add automatically" error.
const errManual = "add the connection with e (edit config) instead"

// insertConnection returns data with item (an unindented "- name: …"
// block) added to the top-level connections list.
func insertConnection(data []byte, item string) ([]byte, error) {
	f, err := parser.ParseBytes(data, 0)
	if err != nil {
		return nil, fmt.Errorf("the config file is not valid YAML; %s", errManual)
	}
	nl := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		nl = "\r\n"
	}
	appendEnd := func(text string) []byte {
		out := bytes.Clone(data)
		if len(out) > 0 && !bytes.HasSuffix(out, []byte("\n")) {
			out = append(out, nl...)
		}
		return append(out, strings.ReplaceAll(text, "\n", nl)...)
	}
	var body ast.Node
	switch len(f.Docs) {
	case 0:
	case 1:
		body = f.Docs[0].Body
	default:
		return nil, fmt.Errorf("the config file has several YAML documents; %s", errManual)
	}

	var keys []*ast.MappingValueNode
	switch v := unwrap(body).(type) {
	case nil:
		// Empty or comments only.
		return appendEnd("connections:\n" + indent(item, "  ")), nil
	case *ast.MappingNode:
		keys = v.Values
	case *ast.MappingValueNode:
		keys = []*ast.MappingValueNode{v}
	default:
		return nil, fmt.Errorf("the config file is not a mapping; %s", errManual)
	}
	at := -1
	for i, mv := range keys {
		if mv.Key != nil && mv.Key.String() == "connections" {
			at = i
		}
	}
	if at < 0 {
		return appendEnd("\nconnections:\n" + indent(item, "  ")), nil
	}
	mv := keys[at]
	keyLine := mv.Key.GetToken().Position.Line
	prefix := strings.Repeat(" ", mv.Key.GetToken().Position.Column-1+2)
	blank := false
	switch v := unwrap(mv.Value).(type) {
	case *ast.NullNode, nil:
	case *ast.SequenceNode:
		if v.IsFlowStyle {
			return nil, fmt.Errorf("connections is written as a [ … ] list; %s", errManual)
		}
		prefix = strings.Repeat(" ", v.Start.Position.Column-1)
		// Keep blank lines between items if the list has them.
		if n := len(v.Values); n > 1 {
			if tk := v.Values[n-1].GetToken(); tk != nil && tk.Position != nil {
				blank = isBlank(lineAt(data, tk.Position.Line-1))
			}
		}
	case *ast.AliasNode:
		return nil, fmt.Errorf("connections is an alias; %s", errManual)
	default:
		return nil, fmt.Errorf("connections is not a list; %s", errManual)
	}

	// The list ends before the next top-level key (or at the end of the
	// file); insert after its last line that is not blank or a comment, so
	// comments about the next key stay with it.
	end := lineCount(data) + 1
	if at+1 < len(keys) && keys[at+1].Key != nil {
		end = keys[at+1].Key.GetToken().Position.Line
	}
	last := keyLine
	for l := keyLine + 1; l < end; l++ {
		if s := strings.TrimSpace(lineAt(data, l)); s != "" && !strings.HasPrefix(s, "#") {
			last = l
		}
	}
	text := indent(item, prefix)
	if blank {
		text = "\n" + text
	}
	off := lineEnd(data, last)
	out := make([]byte, 0, len(data)+len(text)+2)
	out = append(out, data[:off]...)
	if off == len(data) && off > 0 && data[off-1] != '\n' {
		out = append(out, nl...)
	}
	out = append(out, strings.ReplaceAll(text, "\n", nl)...)
	return append(out, data[off:]...), nil
}

// verifyAdded checks that after holds before's connections and defaults
// unchanged plus added at the end.
func verifyAdded(before, after *Config, added Connection) error {
	fail := fmt.Errorf("adding the connection would change other parts of the config file; %s", errManual)
	if len(after.Connections) != len(before.Connections)+1 || after.Defaults != before.Defaults {
		return fail
	}
	for i := range before.Connections {
		if !sameEntry(before.Connections[i], after.Connections[i]) {
			return fail
		}
	}
	got := after.Connections[len(after.Connections)-1]
	added.Index = got.Index
	if !sameEntry(got, added) {
		return fail
	}
	return nil
}

// sameEntry compares two connections as Load reads them, ignoring the
// line they start on.
func sameEntry(a, b Connection) bool {
	a.Line, b.Line = 0, 0
	return reflect.DeepEqual(a, b)
}

// writeFileAtomic replaces path with data through a temporary file in the
// same directory, so a crash cannot leave a half-written config.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }() // no-op after the rename
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// indent prefixes every non-empty line of s.
func indent(s, prefix string) string {
	lines := strings.SplitAfter(s, "\n")
	var b strings.Builder
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			b.WriteString(prefix)
		}
		b.WriteString(l)
	}
	return b.String()
}

// lineCount returns the number of lines in data (a final line without a
// newline counts).
func lineCount(data []byte) int {
	n := bytes.Count(data, []byte("\n"))
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// lineAt returns line n (1-based) without its line break; "" when out of
// range.
func lineAt(data []byte, n int) string {
	if n < 1 {
		return ""
	}
	start := 0
	for i := 1; i < n; i++ {
		j := bytes.IndexByte(data[start:], '\n')
		if j < 0 {
			return ""
		}
		start += j + 1
	}
	rest := data[start:]
	if j := bytes.IndexByte(rest, '\n'); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimRight(string(rest), "\r")
}

// lineEnd returns the offset just after line n's line break (or the end
// of data).
func lineEnd(data []byte, n int) int {
	off := 0
	for range n {
		j := bytes.IndexByte(data[off:], '\n')
		if j < 0 {
			return len(data)
		}
		off += j + 1
	}
	return off
}

func isBlank(s string) bool { return strings.TrimSpace(s) == "" }

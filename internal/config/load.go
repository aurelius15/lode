package config

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"

	"github.com/aurelius15/lode/internal/secret"
)

// EnvVar is the environment variable that overrides the config path.
const EnvVar = "LODE_CONFIG"

// Path returns the config path: flag (if non-empty), then $LODE_CONFIG, then
// ~/.config/lode/config.yaml.
func Path(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	if p := os.Getenv(EnvVar); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot find home directory: %w", err)
	}
	return filepath.Join(home, ".config", "lode", "config.yaml"), nil
}

// Load reads and validates the config at path. It always returns a Config;
// read, parse and validation problems are recorded in Config.Problems.
func Load(path string) *Config {
	cfg := &Config{Path: path, Defaults: defaultDefaults()}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			cfg.addFile(SeverityError, "config file not found: %s (create it with `lode config edit`)", path)
		} else {
			cfg.addFile(SeverityError, "cannot read config: %v", err)
		}
		return cfg
	}
	cfg.parse(data)
	return cfg
}

// Parse validates config data; path is used only for messages.
func Parse(path string, data []byte) *Config {
	cfg := &Config{Path: path, Defaults: defaultDefaults()}
	cfg.parse(data)
	return cfg
}

func defaultDefaults() Defaults {
	return Defaults{
		QueryRowLimit: DefaultQueryRowLimit,
		Timeout:       DefaultTimeout,
		Refresh:       DefaultRefresh,
		KafkaBuffer:   DefaultKafkaBuffer,

		RedisScanLimit: DefaultRedisScanLimit,
		RedisSeparator: DefaultRedisSeparator,
	}
}

func (c *Config) addFile(sev Severity, format string, args ...any) {
	c.Problems = append(c.Problems, Problem{Severity: sev, Msg: fmt.Sprintf(format, args...), Index: -1})
}

var knownTopLevel = []string{"defaults", "connections"}

// DefaultsKeys lists every key of the defaults mapping (SPEC §4), in the
// order the template and the man page use.
var DefaultsKeys = []string{"query_row_limit", "timeout", "refresh", "kafka_buffer", "redis_scan_limit", "redis_separator"}

var knownConnection = []string{"name", "type", "url", "username", "password", "env", "readonly", "mode", "brokers", "tls", "sasl", "mcp"}

var knownSASL = []string{"mechanism", "username", "password", "region", "profile"}

func (c *Config) parse(data []byte) {
	if strings.TrimSpace(string(data)) == "" {
		c.addFile(SeverityWarning, "config file is empty")
		return
	}
	var top map[string]any
	if err := yaml.Unmarshal(data, &top); err != nil {
		c.addFile(SeverityError, "invalid YAML %s", yamlError(err, true))
		return
	}
	if top == nil {
		c.addFile(SeverityWarning, "config file is empty")
		return
	}
	for _, k := range unknownKeys(top, knownTopLevel) {
		c.addFile(SeverityWarning, "%s", unknownKeyMsg(k, knownTopLevel))
	}
	c.parseDefaults(top["defaults"])

	raw, ok := top["connections"]
	if !ok || raw == nil {
		c.addFile(SeverityWarning, "no connections defined")
		return
	}
	items, ok := raw.([]any)
	if !ok {
		c.addFile(SeverityError, "connections must be a list")
		return
	}
	lines := connectionLines(data)
	seen := map[string]bool{}
	for i, item := range items {
		line := 0
		if i < len(lines) {
			line = lines[i]
		}
		conn := c.parseConnection(i, line, item)
		if conn.Valid && seen[conn.Name] {
			c.Problems = append(c.Problems, Problem{Severity: SeverityError, Conn: conn.Name, Line: line,
				Msg: "duplicate connection name", Index: i})
			conn.Valid = false
			// Keep both entries listed but distinguishable.
			conn.Name = fmt.Sprintf("%s#%d", conn.Name, i+1)
		}
		seen[conn.Name] = true
		c.Connections = append(c.Connections, conn)
	}
}

func (c *Config) parseDefaults(raw any) {
	if raw == nil {
		return
	}
	m, ok := raw.(map[string]any)
	if !ok {
		c.addFile(SeverityError, "defaults must be a mapping")
		return
	}
	for _, k := range unknownKeys(m, DefaultsKeys) {
		c.addFile(SeverityWarning, "defaults: %s", unknownKeyMsg(k, DefaultsKeys))
	}
	var d Defaults
	if err := remarshal(m, &d); err != nil {
		c.addFile(SeverityError, "defaults: %s", yamlError(err, false))
		return
	}
	if _, set := m["query_row_limit"]; set {
		if d.QueryRowLimit <= 0 {
			c.addFile(SeverityError, "defaults: query_row_limit must be positive")
		} else {
			c.Defaults.QueryRowLimit = d.QueryRowLimit
		}
	}
	if _, set := m["kafka_buffer"]; set {
		if d.KafkaBuffer <= 0 || d.KafkaBuffer > MaxKafkaBuffer {
			c.addFile(SeverityError, "defaults: kafka_buffer must be between 1 and %d", MaxKafkaBuffer)
		} else {
			c.Defaults.KafkaBuffer = d.KafkaBuffer
		}
	}
	if _, set := m["redis_scan_limit"]; set {
		if d.RedisScanLimit <= 0 || d.RedisScanLimit > MaxRedisScanLimit {
			c.addFile(SeverityError, "defaults: redis_scan_limit must be between 1 and %d", MaxRedisScanLimit)
		} else {
			c.Defaults.RedisScanLimit = d.RedisScanLimit
		}
	}
	if _, set := m["redis_separator"]; set {
		if d.RedisSeparator == "" || utf8.RuneCountInString(d.RedisSeparator) > MaxRedisSeparator {
			c.addFile(SeverityError, "defaults: redis_separator must be 1 to %d characters", MaxRedisSeparator)
		} else {
			c.Defaults.RedisSeparator = d.RedisSeparator
		}
	}
	setDuration := func(key string, v time.Duration, dst *time.Duration) {
		if _, set := m[key]; !set {
			return
		}
		if v <= 0 {
			c.addFile(SeverityError, "defaults: %s must be a positive duration such as 5s", key)
			return
		}
		*dst = v
	}
	setDuration("timeout", d.Timeout, &c.Defaults.Timeout)
	setDuration("refresh", d.Refresh, &c.Defaults.Refresh)
}

var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (c *Config) parseConnection(idx, line int, raw any) Connection {
	conn := Connection{Index: idx, Line: line, Valid: true}
	label := fmt.Sprintf("connections[%d]", idx)
	add := func(sev Severity, format string, args ...any) {
		name := conn.Name
		if name == "" {
			name = label
		}
		c.Problems = append(c.Problems, Problem{Severity: sev, Conn: name, Line: line, Msg: fmt.Sprintf(format, args...), Index: idx})
		if sev == SeverityError {
			conn.Valid = false
		}
	}

	m, ok := raw.(map[string]any)
	if !ok {
		conn.Name = label
		add(SeverityError, "must be a mapping with name, type, …")
		return conn
	}
	// Pick up the name first so later messages can use it.
	if n, ok := m["name"].(string); ok {
		conn.Name = strings.TrimSpace(n)
	}
	// mcp: first, so it holds also when another key fails to decode.
	var mcpOK bool
	if conn.MCP, mcpOK = mcpValue(m); !mcpOK {
		add(SeverityWarning, "mcp must be true or false; the connection is not served to coding agents")
	}
	if err := remarshal(m, &conn); err != nil {
		if conn.Name == "" {
			conn.Name = label
		}
		add(SeverityError, "%s", yamlError(err, false))
		return conn
	}
	conn.Name = strings.TrimSpace(conn.Name)

	switch {
	case conn.Name == "":
		conn.Name = label
		add(SeverityError, "name is required")
	case !nameRE.MatchString(conn.Name):
		add(SeverityError, "name may only contain letters, digits, '.', '_' and '-'")
	}
	for _, k := range unknownKeys(m, knownConnection) {
		add(SeverityWarning, "%s", unknownKeyMsg(k, knownConnection))
	}
	if s, ok := m["sasl"].(map[string]any); ok {
		for _, k := range unknownKeys(s, knownSASL) {
			add(SeverityWarning, "sasl: %s", unknownKeyMsg(k, knownSASL))
		}
	}

	if conn.Env != EnvNone && !slices.Contains(Envs, conn.Env) {
		add(SeverityError, "env %q is not one of local, dev, stage, prod", string(conn.Env))
	}

	switch {
	case conn.Type == "":
		add(SeverityError, "type is required (postgres, mysql, mariadb, redis or kafka)")
	case conn.Type.IsSQL():
		validateSQL(&conn, m, add)
	case conn.Type == TypeRedis:
		validateRedis(&conn, m, add)
	case conn.Type == TypeKafka:
		validateKafka(&conn, m, add)
	default:
		add(SeverityError, "unknown type %q (postgres, mysql, mariadb, redis or kafka)", string(conn.Type))
	}
	return conn
}

type addFunc func(Severity, string, ...any)

// mcpValue reads `mcp:` from a raw entry: false when absent. A value
// that is not a boolean (empty, or `mcp: yes`, which YAML 1.2 reads as a
// string) is false too, reported by ok = false.
func mcpValue(m map[string]any) (v, ok bool) {
	raw, set := m["mcp"]
	if !set {
		return false, true
	}
	v, ok = raw.(bool)
	return v, ok
}

// sqlSchemes maps accepted URL schemes to the types they may be used with.
var sqlSchemes = map[string][]Type{
	"postgres":   {TypePostgres},
	"postgresql": {TypePostgres},
	"pg":         {TypePostgres},
	"mysql":      {TypeMySQL, TypeMariaDB},
	"mariadb":    {TypeMySQL, TypeMariaDB},
	"maria":      {TypeMySQL, TypeMariaDB},
}

func validateSQL(conn *Connection, m map[string]any, add addFunc) {
	notFor(conn, m, add, "mode", "brokers", "tls", "sasl")
	validateUser(conn, add)
	u := requireURL(conn, add)
	if u == nil {
		return
	}
	types, ok := sqlSchemes[strings.ToLower(u.Scheme)]
	if !ok || !slices.Contains(types, conn.Type) {
		add(SeverityError, "url scheme %q does not match type %s", u.Scheme, conn.Type)
	}
	if u.Hostname() == "" {
		add(SeverityError, "url has no host")
	}
	if p := u.Port(); p != "" {
		if _, err := strconv.Atoi(p); err != nil {
			add(SeverityError, "url port %q is not a number", p)
		}
	}
	validatePassword(conn, conn.Password, "password", add)
}

// validateUser checks `username:` of a SQL or Redis connection: a valid
// source, and not a second user next to the url's.
func validateUser(conn *Connection, add addFunc) {
	if conn.Username == "" {
		return
	}
	if err := secret.Validate(conn.Username); err != nil {
		add(SeverityError, "username: %v", err)
	}
	if conn.URLUser() != "" {
		add(SeverityError, "username is set both in the url and in username:")
	}
}

func validateRedis(conn *Connection, m map[string]any, add addFunc) {
	notFor(conn, m, add, "brokers", "tls", "sasl")
	validateUser(conn, add)
	switch conn.Mode {
	case "":
		conn.Mode = ModeStandalone
	case ModeStandalone, ModeCluster:
	default:
		add(SeverityError, "mode %q is not standalone or cluster", conn.Mode)
	}
	u := requireURL(conn, add)
	if u == nil {
		return
	}
	switch strings.ToLower(u.Scheme) {
	case "redis", "rediss":
	default:
		add(SeverityError, "url scheme %q must be redis:// or rediss://", u.Scheme)
	}
	if u.Hostname() == "" {
		add(SeverityError, "url has no host")
	}
	if db := strings.Trim(u.Path, "/"); db != "" {
		n, err := strconv.Atoi(db)
		switch {
		case err != nil || n < 0:
			add(SeverityError, "url path %q must be a DB number", db)
		case n != 0 && conn.Mode == ModeCluster:
			add(SeverityWarning, "cluster mode always uses DB 0; DB %d in the url is ignored", n)
		}
	}
	validatePassword(conn, conn.Password, "password", add)
}

func validateKafka(conn *Connection, m map[string]any, add addFunc) {
	notFor(conn, m, add, "url", "username", "password", "mode")
	if len(conn.Brokers) == 0 {
		add(SeverityError, "brokers is required (list of host:port)")
	}
	for _, b := range conn.Brokers {
		host, port, ok := strings.Cut(b, ":")
		if !ok || host == "" || port == "" {
			add(SeverityError, "broker %q must be host:port", b)
			continue
		}
		if _, err := strconv.Atoi(port); err != nil {
			add(SeverityError, "broker %q has a non-numeric port", b)
		}
	}
	if conn.SASL == nil {
		return
	}
	s := conn.SASL
	if s.Mechanism == "" {
		s.Mechanism = SASLNone
	}
	s.Mechanism = strings.ToLower(s.Mechanism)
	switch s.Mechanism {
	case SASLNone:
	case SASLPlain, SASLScramSHA256, SASLScramSHA512:
		if s.Username == "" {
			add(SeverityError, "sasl: %s needs a username", s.Mechanism)
		} else if err := secret.Validate(s.Username); err != nil {
			add(SeverityError, "sasl.username: %v", err)
		}
		if s.Password == "" {
			add(SeverityError, "sasl: %s needs a password", s.Mechanism)
		}
		validatePassword(conn, s.Password, "sasl.password", add)
		if s.Mechanism == SASLPlain && !conn.TLS {
			add(SeverityWarning, "sasl plain without tls sends the password unencrypted")
		}
	case SASLAWSMSKIAM:
		if !conn.TLS {
			add(SeverityWarning, "aws-msk-iam requires tls: true on MSK")
		}
		if s.Username != "" || s.Password != "" {
			add(SeverityWarning, "sasl: aws-msk-iam ignores username and password")
		}
	default:
		add(SeverityError, "sasl: mechanism %q is not one of %s", s.Mechanism, strings.Join(SASLMechanisms, ", "))
	}
}

func requireURL(conn *Connection, add addFunc) *url.URL {
	if conn.URL == "" {
		add(SeverityError, "url is required")
		return nil
	}
	u, err := url.Parse(conn.URL)
	if err != nil {
		// url.Parse errors quote the input, which may hold a password.
		add(SeverityError, "url does not parse")
		return nil
	}
	if conn.URLHasPassword() {
		if conn.Password != "" {
			add(SeverityError, "password is set both in the url and in password:")
		} else {
			add(SeverityWarning, "plain-text password in url; use password: with keychain:, env: or cmd:")
		}
	}
	return u
}

func validatePassword(_ *Connection, src, key string, add addFunc) {
	if err := secret.Validate(src); err != nil {
		add(SeverityError, "%s: %v", key, err)
		return
	}
	if secret.IsPlain(src) {
		add(SeverityWarning, "plain-text %s; use keychain:, env: or cmd:", key)
	}
}

// notFor warns about keys that have no effect for the connection's type.
func notFor(conn *Connection, m map[string]any, add addFunc, keys ...string) {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			add(SeverityWarning, "%s is not used by type %s", k, conn.Type)
		}
	}
}

// unknownKeyMsg describes an unknown key, naming the closest known key when
// the two are close enough that key is most likely a typo.
func unknownKeyMsg(key string, known []string) string {
	if s := suggestKey(key, known); s != "" {
		return fmt.Sprintf("unknown key %q; did you mean %q?", key, s)
	}
	return fmt.Sprintf("unknown key %q", key)
}

// suggestKey returns the known key closest to key, or "" when none is close
// enough to be worth offering. Keys are compared in lower case, so a
// capitalised typo still matches, and a key counts as a likely typo within one
// edit when it has at most four characters, or two edits when it is longer.
// Ties keep the first candidate in known, which is a fixed order, so the
// message is stable.
func suggestKey(key string, known []string) string {
	lower := strings.ToLower(key)
	n := len([]rune(lower))
	maxDist := 2
	if n <= 4 {
		maxDist = 1
	}
	best, bestDist := "", 0
	for _, k := range known {
		cand := strings.ToLower(k)
		// A difference in length already costs that many edits on its own, so
		// a candidate that is far longer or shorter needs no measuring. This
		// keeps the check cheap however long the unknown key is.
		if gap := n - len([]rune(cand)); gap > maxDist || -gap > maxDist {
			continue
		}
		d := editDistance(lower, cand)
		if d > maxDist {
			continue
		}
		if best == "" || d < bestDist {
			best, bestDist = k, d
		}
	}
	return best
}

// editDistance is the optimal string alignment distance between a and b:
// Levenshtein, plus swapping two neighbouring characters as a single edit, so
// that "passowrd" is one edit from "password" rather than two. Runes are
// counted so that non-ASCII keys are not over-penalised.
func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	// Three rows: a transposition reads the row before last.
	prev2 := make([]int, len(br)+1)
	prev := make([]int, len(br)+1)
	curr := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		curr[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && ar[i-1] == br[j-2] && ar[i-2] == br[j-1] {
				curr[j] = min(curr[j], prev2[j-2]+1)
			}
		}
		prev2, prev, curr = prev, curr, prev2
	}
	return prev[len(br)]
}

func unknownKeys(m map[string]any, known []string) []string {
	var out []string
	for k := range m {
		if !slices.Contains(known, k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// remarshal decodes a generic YAML value into a typed struct.
func remarshal(in any, out any) error {
	b, err := yaml.Marshal(in)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(b, out)
}

var posPrefix = regexp.MustCompile(`^\[\d+:\d+\]\s*`)

// yamlError returns a one-line message for a goccy/go-yaml error. The
// [line:col] prefix is kept only when it refers to the original file
// (withPos); errors from re-decoding a fragment have meaningless positions.
func yamlError(err error, withPos bool) string {
	msg := strings.TrimSpace(yaml.FormatError(err, false, false))
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	if m := posPrefix.FindString(msg); m != "" {
		rest := msg[len(m):]
		if !withPos {
			return rest
		}
		return "at " + strings.Trim(strings.TrimSpace(m), "[]") + ": " + rest
	}
	return msg
}

// connectionLines returns the line of each item of the top-level
// `connections` sequence, best effort.
func connectionLines(data []byte) []int {
	f, err := parser.ParseBytes(data, 0)
	if err != nil || len(f.Docs) == 0 || f.Docs[0] == nil {
		return nil
	}
	var seq *ast.SequenceNode
	visitMapping(f.Docs[0].Body, func(mv *ast.MappingValueNode) {
		if mv.Key != nil && mv.Key.String() == "connections" {
			if s, ok := unwrap(mv.Value).(*ast.SequenceNode); ok {
				seq = s
			}
		}
	})
	if seq == nil {
		return nil
	}
	lines := make([]int, len(seq.Values))
	for i, v := range seq.Values {
		if v == nil {
			continue
		}
		if tk := v.GetToken(); tk != nil && tk.Position != nil {
			lines[i] = tk.Position.Line
		}
	}
	return lines
}

func visitMapping(n ast.Node, fn func(*ast.MappingValueNode)) {
	switch v := unwrap(n).(type) {
	case *ast.MappingNode:
		for _, mv := range v.Values {
			fn(mv)
		}
	case *ast.MappingValueNode:
		fn(v)
	}
}

func unwrap(n ast.Node) ast.Node {
	for {
		switch v := n.(type) {
		case *ast.AnchorNode:
			n = v.Value
		case *ast.TagNode:
			n = v.Value
		default:
			return n
		}
	}
}

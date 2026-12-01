// Package history keeps per-connection command history: an in-memory ring
// the user walks with ctrl+p / ctrl+n, persisted to
// ~/.local/state/lode/history/<conn>.<ext> (directory 0700, file 0600).
//
// Files hold entries that may span lines, each introduced by a marker line:
//
//	-- lode:entry
//	select *
//	from orders;
//
// Only what the user ran is stored; connection details never are (SPEC
// §7.3). Entries that look like they carry a password (PASSWORD,
// IDENTIFIED BY) are kept in memory for the session but not written.
package history

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// DefaultMax is how many entries a history keeps (SPEC §6.4).
const DefaultMax = 500

// marker introduces each entry in a history file.
const marker = "-- lode:entry"

// File and directory modes (SPEC §7.3).
const (
	DirMode  fs.FileMode = 0o700
	FileMode fs.FileMode = 0o600
)

// secretPattern matches statements that may carry a password: PASSWORD
// anywhere in a word (MASTER_PASSWORD, SOURCE_PASSWORD, ENCRYPTED
// PASSWORD), IDENTIFIED BY / WITH.
var secretPattern = regexp.MustCompile(`(?i)(password|identified\s+(by|with)\b)`)

// Sensitive reports whether an entry looks like it carries a password and
// must not be written to disk.
func Sensitive(entry string) bool { return secretPattern.MatchString(entry) }

// Ring is the history of one connection, newest last, plus the position of
// a walk through it. It is not safe for concurrent use; the UI owns it.
type Ring struct {
	max     int
	entries []string
	// pos is the entry shown while walking; len(entries) means "not
	// walking" (the draft).
	pos   int
	draft string
	// memoryOnly marks entries (by value) that are not persisted.
	memoryOnly map[string]bool
	// version counts changes, to order saves (Store.Save).
	version int
}

// Version changes whenever entries are added or loaded.
func (r *Ring) Version() int { return r.version }

// NewRing returns an empty ring keeping max entries (DefaultMax if <= 0).
func NewRing(max int) *Ring {
	if max <= 0 {
		max = DefaultMax
	}
	return &Ring{max: max, memoryOnly: map[string]bool{}}
}

// Len returns the number of entries.
func (r *Ring) Len() int { return len(r.entries) }

// Entries returns the entries, oldest first.
func (r *Ring) Entries() []string { return append([]string(nil), r.entries...) }

// Persisted returns the entries that may be written to disk, oldest first.
func (r *Ring) Persisted() []string {
	out := make([]string, 0, len(r.entries))
	for _, e := range r.entries {
		if !r.memoryOnly[e] {
			out = append(out, e)
		}
	}
	return out
}

// Load puts entries read from disk before the ones added this session
// (which win when the ring is full) and ends any walk.
func (r *Ring) Load(entries []string) {
	r.entries = append(append([]string(nil), entries...), r.entries...)
	r.trim()
	r.version++
	r.pos, r.draft = len(r.entries), ""
}

// Add appends an entry (trimmed; blanks and repeats of the newest entry
// are skipped) and ends any walk. It reports whether the entry is kept in
// memory only (see Sensitive).
func (r *Ring) Add(entry string) (memoryOnly bool) {
	return r.AddEntry(entry, false)
}

// AddEntry is Add for callers that know more about secrets than the
// generic check: secret (for example a Redis AUTH) keeps the entry in
// memory only, as Sensitive does.
func (r *Ring) AddEntry(entry string, secret bool) (memoryOnly bool) {
	entry = strings.TrimSpace(entry)
	defer func() { r.pos, r.draft = len(r.entries), "" }()
	if entry == "" {
		return false
	}
	sensitive := secret || Sensitive(entry)
	if sensitive {
		r.memoryOnly[entry] = true
	}
	if n := len(r.entries); n > 0 && r.entries[n-1] == entry {
		return sensitive
	}
	r.entries = append(r.entries, entry)
	r.trim()
	r.version++
	return sensitive
}

func (r *Ring) trim() {
	if over := len(r.entries) - r.max; over > 0 {
		r.entries = append([]string(nil), r.entries[over:]...)
	}
}

// Prev returns the entry before the current position. current is the text
// being edited; it is kept as the draft when a walk starts. ok is false at
// the oldest entry.
func (r *Ring) Prev(current string) (string, bool) {
	if r.pos > len(r.entries) {
		r.pos = len(r.entries)
	}
	if r.pos == 0 {
		return "", false
	}
	if r.pos == len(r.entries) {
		r.draft = current
	}
	r.pos--
	return r.entries[r.pos], true
}

// Next returns the entry after the current position, or the draft after
// the newest entry. ok is false when not walking.
func (r *Ring) Next() (string, bool) {
	if r.pos >= len(r.entries) {
		return "", false
	}
	r.pos++
	if r.pos == len(r.entries) {
		return r.draft, true
	}
	return r.entries[r.pos], true
}

// Walking reports whether the user is walking the history.
func (r *Ring) Walking() bool { return r.pos < len(r.entries) }

// Store reads and writes history files in a directory. It is safe for
// concurrent use.
type Store struct {
	dir string
	ext string

	mu    sync.Mutex
	saved map[string]int // newest version written per connection
}

// NewStore returns a store for files <dir>/<conn>.<ext>. An empty dir
// disables persistence (Load returns nothing, Save does nothing).
func NewStore(dir, ext string) *Store { return &Store{dir: dir, ext: ext, saved: map[string]int{}} }

// Path returns the file of a connection ("" when persistence is off).
// Connection names are validated by the config ([A-Za-z0-9._-]); anything
// else is refused so a name can never escape the directory.
func (s *Store) Path(conn string) string {
	if s == nil || s.dir == "" || !validName(conn) {
		return ""
	}
	return filepath.Join(s.dir, conn+"."+s.ext)
}

func validName(s string) bool {
	if s == "" || s[0] == '.' {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

// Load reads a connection's history, oldest first. A missing file is an
// empty history.
func (s *Store) Load(conn string) ([]string, error) {
	path := s.Path(conn)
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var (
		out []string
		cur []string
		in  bool
	)
	flush := func() {
		if in {
			if e := strings.TrimSpace(strings.Join(cur, "\n")); e != "" {
				out = append(out, e)
			}
		}
		cur, in = cur[:0], true
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSuffix(sc.Text(), "\r")
		if line == marker {
			flush()
			continue
		}
		if in {
			cur = append(cur, line)
		}
	}
	flush()
	return out, sc.Err()
}

// Save replaces a connection's history file with entries (the newest
// DefaultMax at most). version orders saves: a save older than one already
// written is skipped, so saves running concurrently cannot go back in
// time. The directory is created with mode 0700 and the file written with
// mode 0600 through a temporary file, so a crash cannot leave a
// half-written history.
func (s *Store) Save(conn string, version int, entries []string) error {
	path := s.Path(conn)
	if path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if version < s.saved[conn] {
		return nil
	}
	s.saved[conn] = version
	if err := os.MkdirAll(s.dir, DirMode); err != nil {
		return err
	}
	if err := os.Chmod(s.dir, DirMode); err != nil {
		return err
	}
	if over := len(entries) - DefaultMax; over > 0 {
		entries = entries[over:]
	}
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(marker)
		b.WriteByte('\n')
		b.WriteString(e)
		b.WriteByte('\n')
	}
	tmp, err := os.CreateTemp(s.dir, "."+conn+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(FileMode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(b.String()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

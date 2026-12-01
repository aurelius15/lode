// Package redisws is the Redis workspace (SPEC §6.5): the Keys tab (SCAN
// browsing, tree view, type-aware side panel and value view), the Console
// (redis-cli-like, with flag checks and pub/sub), Activity (clients,
// slowlog, latency, kill) and Info (INFO, cluster topology, big keys). The
// tabs share one lazily opened backend and depend only on the redis.Redis
// interface. Browsing never sends KEYS.
package redisws

import (
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/aurelius15/lode/internal/backend/redis"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/decode"
	"github.com/aurelius15/lode/internal/tui/session"
	"github.com/aurelius15/lode/internal/tui/theme"
	"github.com/aurelius15/lode/internal/tui/workspace"
)

// OpenFunc opens a Redis backend for a connection, resolving its
// password; timeout bounds requests. It runs inside a tea.Cmd.
type OpenFunc = session.OpenFunc[redis.Redis]

// Session holds a Redis workspace's lazily opened backend.
type Session = session.Session[redis.Redis]

// Debounces while the selection moves. Tests that run commands
// synchronously set them to 0.
var (
	// DetailDelay debounces side-panel value reads.
	DetailDelay = 120 * time.Millisecond
	// MetaDelay debounces TYPE / PTTL / MEMORY USAGE of the rows on
	// screen.
	MetaDelay = 60 * time.Millisecond
)

// BatchWindow is how long a subscription collects messages after the
// first one before handing them to the UI. 0 hands over what is there
// (tests).
var BatchWindow = 100 * time.Millisecond

// ScanBudget bounds one scan request: a sparse MATCH may need many SCAN
// steps; the tab asks again while it needs rows.
var ScanBudget = time.Second

// scanCount is the COUNT hint of each SCAN step (SPEC §6.5).
const scanCount = 500

// Options configures the Redis workspace.
type Options struct {
	Theme *theme.Theme
	Conn  config.Connection
	// Open opens the backend (resolving the password); called lazily.
	Open OpenFunc
	// Timeout bounds every request (defaults.timeout).
	Timeout time.Duration
	// ScanLimit caps the keys one search loads (defaults.redis_scan_limit).
	ScanLimit int
	// Separator groups keys in the tree view (defaults.redis_separator).
	Separator string
	// HistoryDir holds console history (<dir>/<conn>.redis); "" keeps it
	// in memory.
	HistoryDir string
	// Log receives debug events: console command names, activity refresh
	// failures, client kills and big keys runs — never arguments, key or
	// client names. Nil discards them.
	Log *slog.Logger
	// Now is the clock (subscription message times); time.Now when nil.
	Now func() time.Time
	// Refresh is the Activity tab's auto-refresh interval
	// (defaults.refresh).
	Refresh time.Duration
}

// shared is the workspace state both tabs see: the selected database.
type shared struct {
	cluster bool
	db      int
	// gen counts DB switches, so a tab notices one made elsewhere.
	gen int
}

func (s *shared) label() string {
	if s.cluster {
		return "cluster"
	}
	return "db" + strconv.Itoa(s.db)
}

func (s *shared) setDB(db int) {
	if db != s.db {
		s.db = db
		s.gen++
	}
}

// New returns the Redis workspace tabs — Keys, Console, Activity and Info
// — and the closer of the shared backend.
func New(o Options) ([]workspace.Tab, workspace.Closer) {
	if o.ScanLimit <= 0 {
		o.ScanLimit = config.DefaultRedisScanLimit
	}
	if o.Separator == "" {
		o.Separator = config.DefaultRedisSeparator
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Refresh <= 0 {
		o.Refresh = config.DefaultRefresh
	}
	sess := session.New(o.Conn, o.Open, o.Timeout)
	sh := &shared{cluster: o.Conn.IsCluster(), db: o.Conn.RedisDB()}
	if sh.cluster {
		sh.db = 0
	}
	return []workspace.Tab{
		NewKeys(o, sess, sh),
		NewConsole(o, sess, sh),
		NewActivity(o, sess),
		NewInfo(o, sess, sh),
	}, sess.Close
}

// errText is the one-line form of an error for the status bar.
func errText(err error) string {
	s, _, _ := strings.Cut(err.Error(), "\n")
	return decode.SingleLine(s)
}

// errCancelled marks loads the user cancelled.
var errCancelled = errors.New("cancelled — r retries")

func copyCmd(s string) tea.Cmd {
	return func() tea.Msg { return workspace.CopyMsg{Text: s} }
}

// readOnlyNote explains why key changes are refused (SPEC §7.1).
func readOnlyNote(what string) string {
	return "read-only connection: " + what + " is disabled (set readonly: false to allow it)"
}

// commas formats n with thousands separators.
func commas(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// ttlText formats a TTL in its largest unit: 45s, 23m, 5h, 3d; "–" for
// keys without expiry.
func ttlText(d time.Duration) string {
	switch {
	case d < 0:
		return "–"
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}

// typeText is the type column: TYPE's reply, ReJSON-RL as json.
func typeText(t string) string {
	if t == redis.TypeJSON {
		return "json"
	}
	return t
}

// plural returns "1 field" / "3 fields".
func plural(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(n) + " " + many
}

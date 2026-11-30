package sqlws

import (
	"context"
	"time"

	"github.com/aurelius15/lode/internal/backend/sqldb"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/tui/session"
)

// OpenFunc opens a SQL backend for a connection, resolving its password;
// timeout bounds connecting. It runs inside a tea.Cmd and may wait for a
// keychain prompt.
type OpenFunc = session.OpenFunc[sqldb.SQL]

// Session holds a SQL workspace's lazily opened backend.
type Session = session.Session[sqldb.SQL]

// NewSession returns a session for c. Requests get timeout (the config's
// defaults.timeout).
func NewSession(c config.Connection, open func(ctx context.Context, c config.Connection, timeout time.Duration) (sqldb.SQL, error), timeout time.Duration) *Session {
	return session.New[sqldb.SQL](c, open, timeout)
}

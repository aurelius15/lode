package mcpserver

import "context"

type noArgs struct{}

type connectionOut struct {
	Name string `json:"name"`
	// Type is postgres, mysql, mariadb, redis or kafka.
	Type string `json:"type"`
	Env  string `json:"env,omitempty" jsonschema:"local, dev, stage or prod; empty when not set"`
	// Valid is false when the config entry has errors.
	Valid    bool     `json:"valid" jsonschema:"false when the entry has config errors: it cannot be used"`
	Problems []string `json:"problems,omitempty" jsonschema:"config errors and warnings of the entry"`
}

type listConnectionsOut struct {
	Connections []connectionOut `json:"connections"`
	Note        string          `json:"note,omitempty" jsonschema:"why the list is empty, when it is"`
}

// noConnections tells the agent how the user serves a connection.
const noConnections = "No connection is served: the user lets coding agents use a connection by adding " +
	"mcp: true to it in lode's config, then reconnects this server."

type checkOut struct {
	OK        bool     `json:"ok"`
	Version   string   `json:"version,omitempty" jsonschema:"server version"`
	LatencyMs *float64 `json:"latency_ms,omitempty" jsonschema:"round trip of one ping"`
	Error     string   `json:"error,omitempty"`
}

func (s *Server) addConnectionTools() {
	addTool(s, "list_connections",
		"List the connections this server serves: name, type (postgres, mysql, mariadb, redis, kafka), "+
			"environment and config problems. Every connection is read-only here. Call this first: every "+
			"other tool takes a connection name.",
		func(_ context.Context, _ noArgs) (listConnectionsOut, error) {
			out := listConnectionsOut{Connections: []connectionOut{}}
			for _, c := range s.conns {
				co := connectionOut{Name: c.Name, Type: string(c.Type), Env: string(c.Env), Valid: c.Valid}
				for _, p := range s.opts.Config.ProblemsOf(c) {
					co.Problems = append(co.Problems, p.Severity.String()+": "+p.Msg)
				}
				out.Connections = append(out.Connections, co)
			}
			if len(out.Connections) == 0 {
				out.Note = noConnections
			}
			return out, nil
		})

	addTool(s, "check_connection",
		"Connect to a connection and ping it: reports whether it works, the server version and the "+
			"latency. Credentials are read again, so a password fixed since the last call takes effect.",
		func(ctx context.Context, in connArg) (checkOut, error) {
			c, ok := s.byName[in.Connection]
			if !ok {
				return checkOut{}, errUnknown(in.Connection)
			}
			rc := readOnly(c)
			r := s.opts.Check(ctx, &rc)
			if len(r.SecretsChanged) > 0 {
				// Backends opened with the old secret would keep failing.
				s.forget(c.Name)
			}
			if !r.OK {
				return checkOut{Error: errText(r.Err)}, nil
			}
			lat := millis(r.Latency)
			return checkOut{OK: true, Version: r.Version, LatencyMs: &lat}, nil
		})
}

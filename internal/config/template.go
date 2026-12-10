package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Template is written by `lode config edit` when no config file exists.
const Template = `# lode configuration — see https://github.com/aurelius15/lode
#
# Password sources, also for user names (never commit real passwords):
#   keychain:<service>/<account>   macOS keychain
#   env:<VAR>                      environment variable
#   cmd:<shell command>            stdout of a command, e.g. cmd:op read op://vault/item/password

defaults:
  query_row_limit: 1000           # rows a Query result keeps
  timeout: 5s                     # connecting and every request (not Query statements)
  refresh: 3s                     # Activity / Groups / Brokers auto-refresh
  kafka_buffer: 5000              # messages kept by the Kafka Messages tab (max 100,000)
  redis_scan_limit: 10000         # keys one Redis Keys search loads before asking (max 1,000,000)
  redis_separator: ":"            # groups Redis keys in the tree view (up to 8 characters)

connections:
  # - name: local-postgres
  #   type: postgres                # postgres | mysql | mariadb | redis | kafka
  #   url: postgres://postgres@localhost:5432/postgres?sslmode=disable
  #   password: env:PGPASSWORD
  #   env: local                    # local | dev | stage | prod (prod is read-only by default)
  #   mcp: true                     # coding agents may read it through lode mcp; default false
  #
  # - name: local-redis
  #   type: redis
  #   url: redis://localhost:6379/0
  #   env: local
  #
  # - name: local-kafka
  #   type: kafka
  #   brokers: [localhost:9092]
  #   env: local
`

// EnsureFile creates path with Template if it does not exist. It reports
// whether the file was created.
func EnsureFile(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return false, fmt.Errorf("create config directory: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	if _, err := f.WriteString(Template); err != nil {
		_ = f.Close()
		return false, err
	}
	return true, f.Close()
}

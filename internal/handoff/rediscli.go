package handoff

import (
	"errors"
	"net"
	"net/url"
	"strconv"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// Homebrew formulas of the Redis command line tools.
const (
	RedisFormula  = "redis"
	ValkeyFormula = "valkey"
)

// Password variables of the Redis command line tools: redis-cli and
// valkey-cli up to 8.1 read REDISCLI_AUTH; valkey-cli 9.0+ reads
// VALKEYCLI_AUTH first and falls back to REDISCLI_AUTH.
const (
	envRedisAuth  = "REDISCLI_AUTH"
	envValkeyAuth = "VALKEYCLI_AUTH"
)

const redisDefaultPort = "6379"

// RedisCLI prepares redis-cli, or valkey-cli when only that is installed,
// on a Redis connection (SPEC §6.7): -h / -p from the URL; --user when the
// URL names a user (as go-redis, lode's client, sends AUTH with it);
// --tls and --sni <host> for rediss:// (no --sni for an IP address;
// --insecure for skip_verify=true, as go-redis reads it); -c in cluster
// mode, else -n db. The password (resolved, or the one in the URL) goes
// only into REDISCLI_AUTH (and VALKEYCLI_AUTH for valkey-cli); without
// one, those variables are removed so a stale value is not sent. The
// tools cannot be made read-only: on read-only connections Warning says
// so (SPEC §7.1).
func RedisCLI(e Env, c *config.Connection, password secret.Value, db int) (*Launch, error) {
	if c == nil || c.Type != config.TypeRedis {
		return nil, errors.New("redis-cli: not a Redis connection")
	}
	u, err := url.Parse(c.URL)
	if err != nil {
		return nil, errors.New("redis-cli: the connection url does not parse")
	}
	if db < 0 {
		return nil, errors.New("redis-cli: the database number is negative")
	}
	tool, formula := ToolRedisCLI, RedisFormula
	path, err := e.find(tool, formula)
	if err != nil {
		path, err = e.find(ToolValkeyCLI, ValkeyFormula)
		if err != nil {
			// Suggest the tool SPEC §6.7 names.
			return nil, &NotInstalledError{Tool: ToolRedisCLI, Formula: RedisFormula}
		}
		tool = ToolValkeyCLI
	}

	host, port := u.Hostname(), u.Port()
	if port == "" {
		port = redisDefaultPort
	}
	args := []string{"-h", host, "-p", port}
	if u.User != nil && u.User.Username() != "" {
		args = append(args, "--user", u.User.Username())
	}
	if u.Scheme == "rediss" {
		args = append(args, "--tls")
		if net.ParseIP(host) == nil {
			args = append(args, "--sni", host)
		}
		if ok, _ := strconv.ParseBool(u.Query().Get("skip_verify")); ok {
			args = append(args, "--insecure")
		}
	}
	if c.IsCluster() {
		args = append(args, "-c")
	} else {
		args = append(args, "-n", strconv.Itoa(db))
	}

	pw := password.Reveal()
	if pw == "" {
		pw = c.URLPassword()
	}
	vars := []string{envRedisAuth}
	if tool == ToolValkeyCLI {
		vars = append(vars, envValkeyAuth)
	}
	l := newLaunch(e, tool, path, args, envRedisAuth, envValkeyAuth)
	if pw != "" {
		for _, v := range vars {
			l.setVar(v, pw)
		}
	}
	if c.IsReadOnly() {
		l.Warning = tool + " is not read-only — use a read-only ACL user"
	}
	return l, nil
}

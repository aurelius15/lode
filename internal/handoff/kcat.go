package handoff

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/aurelius15/lode/internal/backend/kafka"
	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// KcatFormula installs kcat.
const KcatFormula = "kcat"

// KcatClientID identifies kcat sessions started by lode to the brokers.
const KcatClientID = "lode-kcat"

// kcatLineMax is the longest config line kcat reads (a 512-byte fgets
// buffer, newline included).
const kcatLineMax = 510

// KcatSpec is what kcat reads: the Messages tab's topic, partition and
// start position.
type KcatSpec struct {
	Topic string
	// Partition is one partition or kafka.AllPartitions.
	Partition int32
	Start     kafka.Start
}

// Kcat prepares `kcat -F <tmp>/kcat.conf -C -t <topic> [-p <partition>]
// -o <offset>` on a Kafka connection (SPEC §6.7). The config file (0600 in
// a 0700 directory) holds bootstrap.servers, client.id, security.protocol
// and the SASL settings, password included; argv never names a broker or
// a password, and -F stops kcat from reading the user's own config file.
// The start position maps to -o: newest → end, newest − N → -N (from the
// end of each partition), oldest → beginning, an offset → the offset (it
// needs a partition), a timestamp → s@<unix ms>. kcat cannot authenticate
// with aws-msk-iam.
func Kcat(e Env, c *config.Connection, password secret.Value, s KcatSpec) (*Launch, error) {
	if c == nil || c.Type != config.TypeKafka {
		return nil, errors.New("kcat: not a Kafka connection")
	}
	if s.Topic == "" {
		return nil, errors.New("kcat: no topic")
	}
	if len(c.Brokers) == 0 {
		return nil, errors.New("kcat: the connection has no brokers")
	}
	offset, err := kcatOffset(s)
	if err != nil {
		return nil, err
	}
	conf, err := kcatConfig(c, password)
	if err != nil {
		return nil, err
	}
	path, err := e.find(ToolKcat, KcatFormula)
	if err != nil {
		return nil, err
	}

	l := newLaunch(e, ToolKcat, path, nil)
	if err := l.mkdir(e); err != nil {
		return nil, err
	}
	file, err := l.file("kcat.conf", []byte(conf))
	if err != nil {
		_ = l.Cleanup()
		return nil, err
	}
	args := []string{"-F", file, "-C", "-t", s.Topic}
	if s.Partition != kafka.AllPartitions {
		args = append(args, "-p", strconv.Itoa(int(s.Partition)))
	}
	l.Cmd.Args = append(append(l.Cmd.Args, args...), "-o", offset)
	return l, nil
}

// kcatOffset maps a start position to kcat's -o.
func kcatOffset(s KcatSpec) (string, error) {
	if s.Partition < 0 && s.Partition != kafka.AllPartitions {
		return "", fmt.Errorf("kcat: invalid partition %d", s.Partition)
	}
	switch s.Start.Kind {
	case kafka.StartNewest:
		return "end", nil
	case kafka.StartNewestMinus:
		if s.Start.N < 1 {
			return "", errors.New("kcat: newest − N needs N of at least 1")
		}
		return "-" + strconv.FormatInt(s.Start.N, 10), nil
	case kafka.StartOldest:
		return "beginning", nil
	case kafka.StartOffset:
		if s.Partition == kafka.AllPartitions {
			return "", errors.New("kcat: an exact offset needs a partition")
		}
		if s.Start.N < 0 {
			return "", errors.New("kcat: the offset is negative")
		}
		return strconv.FormatInt(s.Start.N, 10), nil
	case kafka.StartTimestamp:
		if s.Start.Time.IsZero() {
			return "", errors.New("kcat: the timestamp is missing")
		}
		return "s@" + strconv.FormatInt(s.Start.Time.UnixMilli(), 10), nil
	}
	return "", fmt.Errorf("kcat: unknown start position %d", s.Start.Kind)
}

// kcatMechanisms maps lode's SASL mechanisms to librdkafka's.
var kcatMechanisms = map[string]string{
	config.SASLPlain:       "PLAIN",
	config.SASLScramSHA256: "SCRAM-SHA-256",
	config.SASLScramSHA512: "SCRAM-SHA-512",
}

// kcatConfig is the kcat.conf of a connection.
func kcatConfig(c *config.Connection, password secret.Value) (string, error) {
	mech := c.SASLMechanism()
	protocol := "PLAINTEXT"
	switch {
	case mech == config.SASLNone && c.TLS:
		protocol = "SSL"
	case mech == config.SASLNone:
	case mech == config.SASLAWSMSKIAM:
		return "", errors.New("kcat cannot authenticate with aws-msk-iam (MSK IAM): use the Messages tab")
	case kcatMechanisms[mech] == "":
		return "", fmt.Errorf("kcat: unsupported sasl mechanism %q", mech)
	case c.TLS:
		protocol = "SASL_SSL"
	default:
		protocol = "SASL_PLAINTEXT"
	}

	var b strings.Builder
	add := func(name, value, what string) error {
		if !kcatSafe(name, value) {
			return fmt.Errorf("kcat: the %s cannot be written to a kcat config file "+
				`(it ends with white space, holds a line break, \: or \=, or is too long)`, what)
		}
		b.WriteString(name + "=" + value + "\n")
		return nil
	}
	if err := add("bootstrap.servers", bootstrap(c.Brokers), "broker list"); err != nil {
		return "", err
	}
	_ = add("client.id", KcatClientID, "client id")
	_ = add("security.protocol", protocol, "security protocol")
	if mech != config.SASLNone {
		_ = add("sasl.mechanisms", kcatMechanisms[mech], "sasl mechanism")
		if err := add("sasl.username", c.SASL.Username, "SASL username"); err != nil {
			return "", err
		}
		if pw := password.Reveal(); pw != "" {
			if err := add("sasl.password", pw, "SASL password"); err != nil {
				return "", err
			}
		}
	}
	return b.String(), nil
}

// bootstrap joins as many brokers as fit one kcat config line (any one of
// them is enough to find the others).
func bootstrap(brokers []string) string {
	out := brokers[0]
	for _, br := range brokers[1:] {
		if len("bootstrap.servers=")+len(out)+1+len(br) > kcatLineMax {
			break
		}
		out += "," + br
	}
	return out
}

// kcatSafe reports whether name=value reads back as written: kcat trims
// lines, turns \: and \= into : and =, and reads at most kcatLineMax
// bytes per line.
func kcatSafe(name, value string) bool {
	return len(name)+1+len(value) <= kcatLineMax &&
		!strings.ContainsAny(value, "\r\n\x00") &&
		!strings.Contains(value, `\:`) && !strings.Contains(value, `\=`) &&
		strings.TrimRightFunc(value, unicode.IsSpace) == value
}

// Package kafka is the Apache Kafka backend (franz-go).
package kafka

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sasl"
	"github.com/twmb/franz-go/pkg/sasl/aws"
	"github.com/twmb/franz-go/pkg/sasl/plain"
	"github.com/twmb/franz-go/pkg/sasl/scram"

	"github.com/aurelius15/lode/internal/config"
	"github.com/aurelius15/lode/internal/secret"
)

// ClientID identifies lode to the brokers.
const ClientID = "lode"

// Options configures Open.
type Options struct {
	// Timeout bounds dialing and requests.
	Timeout time.Duration
	// Password is the resolved SASL password (plain / scram).
	Password secret.Value
	// AWS returns credentials for aws-msk-iam. Defaults to the AWS CLI.
	AWS CredentialsFunc
	// TLSConfig overrides the TLS settings (tests).
	TLSConfig *tls.Config
}

// Client wraps a franz-go client and its admin client.
type Client struct {
	cl  *kgo.Client
	adm *kadm.Client
}

// Open creates a client for c. It does not connect; the first request does.
func Open(c *config.Connection, o Options) (*Client, error) {
	kopts := []kgo.Opt{
		kgo.SeedBrokers(c.Brokers...),
		kgo.ClientID(ClientID),
		kgo.DialTimeout(o.Timeout),
		kgo.RequestRetries(1),
		kgo.RetryTimeout(o.Timeout),
	}
	if c.TLS || o.TLSConfig != nil {
		tc := o.TLSConfig
		if tc == nil {
			// franz-go fills in ServerName from the broker host.
			tc = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		kopts = append(kopts, kgo.DialTLSConfig(tc))
	}
	mech, err := mechanism(c, o)
	if err != nil {
		return nil, err
	}
	if mech != nil {
		kopts = append(kopts, kgo.SASL(mech))
	}
	cl, err := kgo.NewClient(kopts...)
	if err != nil {
		return nil, err
	}
	return &Client{cl: cl, adm: kadm.NewClient(cl)}, nil
}

func mechanism(c *config.Connection, o Options) (sasl.Mechanism, error) {
	if c.SASL == nil {
		return nil, nil
	}
	user, pass := c.SASL.Username, o.Password.Reveal()
	switch c.SASLMechanism() {
	case config.SASLNone:
		return nil, nil
	case config.SASLPlain:
		return plain.Auth{User: user, Pass: pass}.AsMechanism(), nil
	case config.SASLScramSHA256:
		return scram.Auth{User: user, Pass: pass}.AsSha256Mechanism(), nil
	case config.SASLScramSHA512:
		return scram.Auth{User: user, Pass: pass}.AsSha512Mechanism(), nil
	case config.SASLAWSMSKIAM:
		fn := o.AWS
		if fn == nil {
			fn = AWSCLICredentials(secret.RunCommand)
		}
		cache := &credCache{fn: fn, profile: c.SASL.Profile, region: c.SASL.Region}
		return aws.ManagedStreamingIAM(cache.get), nil
	default:
		return nil, fmt.Errorf("kafka: unsupported sasl mechanism %q", c.SASL.Mechanism)
	}
}

// Ping checks that at least one broker answers.
func (c *Client) Ping(ctx context.Context) error {
	return c.cl.Ping(ctx)
}

// Version returns a best guess of the Kafka version from ApiVersions,
// e.g. "3.8" or "4.0+".
func (c *Client) Version(ctx context.Context) (string, error) {
	vs, err := c.adm.ApiVersions(ctx)
	if err != nil {
		return "", err
	}
	var lastErr error
	for _, v := range vs.Sorted() {
		if v.Err != nil {
			lastErr = v.Err
			continue
		}
		return formatGuess(v.VersionGuess()), nil
	}
	if lastErr == nil {
		lastErr = errors.New("no broker answered ApiVersions")
	}
	return "", lastErr
}

// Close closes the client.
func (c *Client) Close() error {
	c.cl.Close()
	return nil
}

func formatGuess(g string) string {
	switch {
	case strings.HasPrefix(g, "at least v"):
		return strings.TrimPrefix(g, "at least v") + "+"
	case strings.HasPrefix(g, "v"):
		return strings.TrimPrefix(g, "v")
	default:
		return g
	}
}

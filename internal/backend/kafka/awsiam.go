package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/sasl/aws"

	"github.com/aurelius15/lode/internal/secret"
)

// Credentials are temporary AWS credentials. Expiration is zero for
// long-lived keys.
type Credentials struct {
	Auth       aws.Auth
	Expiration time.Time
}

// CredentialsFunc returns AWS credentials for a profile (empty = default
// chain) and region (may be empty).
type CredentialsFunc func(ctx context.Context, profile, region string) (Credentials, error)

// awsCLI is the AWS CLI binary name.
const awsCLI = "aws"

// lookPath is replaced in tests.
var lookPath = exec.LookPath

// AWSCLICredentials resolves credentials with
// `aws configure export-credentials --format process`, which supports every
// credential source the AWS CLI does (SSO, assume-role, credential_process,
// env, instance roles). Credentials travel over the child's stdout, never
// argv.
func AWSCLICredentials(run secret.Runner) CredentialsFunc {
	return func(ctx context.Context, profile, region string) (Credentials, error) {
		if _, err := lookPath(awsCLI); err != nil {
			return Credentials{}, errors.New("aws-msk-iam needs the AWS CLI v2 (install with: brew install awscli)")
		}
		args := []string{"configure", "export-credentials", "--format", "process"}
		if profile != "" {
			args = append(args, "--profile", profile)
		}
		var env []string
		if region != "" {
			env = []string{"AWS_REGION=" + region}
		}
		out, err := run(ctx, env, awsCLI, args...)
		if err != nil {
			return Credentials{}, fmt.Errorf("aws configure export-credentials: %w", err)
		}
		return parseProcessCredentials(out)
	}
}

// parseProcessCredentials parses the credential_process JSON format.
func parseProcessCredentials(b []byte) (Credentials, error) {
	var p struct {
		Version         int    `json:"Version"`
		AccessKeyID     string `json:"AccessKeyId"`
		SecretAccessKey string `json:"SecretAccessKey"`
		SessionToken    string `json:"SessionToken"`
		Expiration      string `json:"Expiration"`
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return Credentials{}, errors.New("aws credentials: unexpected output from the AWS CLI")
	}
	if p.AccessKeyID == "" || p.SecretAccessKey == "" {
		return Credentials{}, errors.New("aws credentials: AWS CLI returned no access key")
	}
	c := Credentials{Auth: aws.Auth{
		AccessKey:    p.AccessKeyID,
		SecretKey:    p.SecretAccessKey,
		SessionToken: p.SessionToken,
		UserAgent:    "lode",
	}}
	if p.Expiration != "" {
		t, err := time.Parse(time.RFC3339, p.Expiration)
		if err == nil {
			c.Expiration = t
		}
	}
	return c, nil
}

// credCache reuses credentials until shortly before they expire.
type credCache struct {
	fn      CredentialsFunc
	profile string
	region  string

	mu  sync.Mutex
	cur Credentials
	ok  bool
}

const credRefreshMargin = 2 * time.Minute

func (c *credCache) get(ctx context.Context) (aws.Auth, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ok && (c.cur.Expiration.IsZero() || time.Until(c.cur.Expiration) > credRefreshMargin) {
		return c.cur.Auth, nil
	}
	creds, err := c.fn(ctx, c.profile, c.region)
	if err != nil {
		return aws.Auth{}, err
	}
	c.cur, c.ok = creds, true
	return creds.Auth, nil
}

package secret

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type call struct {
	name string
	args []string
}

func fakeResolver(out string, err error) (*Resolver, *[]call) {
	var calls []call
	r := NewResolver(false)
	r.GOOS = "darwin"
	r.Run = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		calls = append(calls, call{name, args})
		return []byte(out), err
	}
	r.LookupEnv = func(k string) (string, bool) {
		if k == "SET" {
			return "from-env", true
		}
		return "", false
	}
	return r, &calls
}

func TestKind(t *testing.T) {
	cases := map[string]string{
		"":                   KindNone,
		"keychain:lode/prod": KindKeychain,
		"env:X":              KindEnv,
		"cmd:op read x":      KindCmd,
		"hunter2":            KindPlain,
	}
	for src, want := range cases {
		if got := Kind(src); got != want {
			t.Errorf("Kind(%q) = %q, want %q", src, got, want)
		}
	}
}

func TestDescribeHidesPlainText(t *testing.T) {
	if got := Describe("hunter2"); strings.Contains(got, "hunter2") {
		t.Fatalf("Describe leaks plain-text password: %q", got)
	}
	if got := Describe("env:X"); got != "env:X" {
		t.Fatalf("Describe(env:X) = %q", got)
	}
	if got := Describe(""); got != "none" {
		t.Fatalf("Describe(\"\") = %q", got)
	}
}

func TestResolveKeychain(t *testing.T) {
	r, calls := fakeResolver("s3cret\n", nil)
	v, err := r.Resolve(context.Background(), "keychain:lode/orders-prod")
	if err != nil {
		t.Fatal(err)
	}
	if v.Reveal() != "s3cret" {
		t.Fatalf("got %q", v.Reveal())
	}
	want := call{SecurityPath, []string{"find-generic-password", "-s", "lode", "-a", "orders-prod", "-w"}}
	if len(*calls) != 1 || fmt.Sprint((*calls)[0]) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", *calls, want)
	}
}

func TestResolveKeychainKeepsSurroundingSpaces(t *testing.T) {
	r, _ := fakeResolver(" pass with spaces \n", nil)
	v, err := r.Resolve(context.Background(), "keychain:svc/acct")
	if err != nil || v.Reveal() != " pass with spaces " {
		t.Fatalf("got %q, %v", v.Reveal(), err)
	}
}

func TestResolveKeychainNotFound(t *testing.T) {
	r, _ := fakeResolver("", &ExitError{Code: 44, Stderr: "security: SecKeychainSearchCopyNext: The specified item could not be found"})
	_, err := r.Resolve(context.Background(), "keychain:lode/x")
	if err == nil || !strings.Contains(err.Error(), "keychain item not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveKeychainOffMacOS(t *testing.T) {
	r, calls := fakeResolver("x", nil)
	r.GOOS = "linux"
	_, err := r.Resolve(context.Background(), "keychain:lode/x")
	if err == nil || !strings.Contains(err.Error(), "only supported on macOS") || len(*calls) != 0 {
		t.Fatalf("err = %v, calls = %v", err, *calls)
	}
}

func TestResolveEnv(t *testing.T) {
	r, _ := fakeResolver("", nil)
	v, err := r.Resolve(context.Background(), "env:SET")
	if err != nil || v.Reveal() != "from-env" {
		t.Fatalf("got %q, %v", v.Reveal(), err)
	}
	if _, err := r.Resolve(context.Background(), "env:UNSET"); err == nil || !strings.Contains(err.Error(), "UNSET is not set") {
		t.Fatalf("err = %v", err)
	}
}

func TestResolveCmd(t *testing.T) {
	r, calls := fakeResolver("  tok  \n", nil)
	v, err := r.Resolve(context.Background(), "cmd:op read op://dev/x/password")
	if err != nil || v.Reveal() != "tok" {
		t.Fatalf("got %q, %v", v.Reveal(), err)
	}
	if c := (*calls)[0]; c.name != "/bin/sh" || c.args[0] != "-c" || c.args[1] != "op read op://dev/x/password" {
		t.Fatalf("call = %+v", c)
	}
}

func TestResolveCmdReal(t *testing.T) {
	r := NewResolver(false)
	v, err := r.Resolve(context.Background(), "cmd:printf '%s\\n' hello")
	if err != nil || v.Reveal() != "hello" {
		t.Fatalf("got %q, %v", v.Reveal(), err)
	}
	t.Setenv("LODE_TEST_STDOUT", "leaked-secret")
	_, err = r.Resolve(context.Background(), "cmd:echo oops >&2; echo \"$LODE_TEST_STDOUT\"; exit 3")
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "oops") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "leaked-secret") {
		t.Fatalf("error contains stdout: %v", err)
	}
}

func TestResolveCmdTimeout(t *testing.T) {
	r := NewResolver(false)
	r.Timeout = 100 * time.Millisecond
	start := time.Now()
	_, err := r.Resolve(context.Background(), "cmd:sleep 5")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout not enforced")
	}
}

func TestResolvePlainAndEmpty(t *testing.T) {
	r, calls := fakeResolver("", nil)
	v, err := r.Resolve(context.Background(), "hunter2")
	if err != nil || v.Reveal() != "hunter2" {
		t.Fatalf("got %q, %v", v.Reveal(), err)
	}
	v, err = r.Resolve(context.Background(), "")
	if err != nil || !v.IsEmpty() {
		t.Fatalf("empty: %q, %v", v.Reveal(), err)
	}
	if len(*calls) != 0 {
		t.Fatal("no command should run")
	}
}

func TestResolverCache(t *testing.T) {
	r, calls := fakeResolver("pw", nil)
	r.cache = true
	for range 3 {
		if _, err := r.Resolve(context.Background(), "cmd:get-pw"); err != nil {
			t.Fatal(err)
		}
	}
	if len(*calls) != 1 {
		t.Fatalf("cached resolver ran %d commands", len(*calls))
	}
	// Errors are not cached.
	r2, calls2 := fakeResolver("", errors.New("boom"))
	r2.cache = true
	_, _ = r2.Resolve(context.Background(), "cmd:x")
	_, _ = r2.Resolve(context.Background(), "cmd:x")
	if len(*calls2) != 2 {
		t.Fatalf("errors were cached: %d calls", len(*calls2))
	}
}

func TestValueNeverPrints(t *testing.T) {
	v := New("hunter2")
	type wrapper struct{ Pw Value }
	outputs := []string{
		fmt.Sprint(v), fmt.Sprintf("%v %+v %#v %s %q %x %d", v, v, v, v, v, v, v),
		fmt.Sprintf("%+v %#v", wrapper{v}, wrapper{v}),
	}
	b, _ := json.Marshal(wrapper{v})
	outputs = append(outputs, string(b))
	for _, o := range outputs {
		if strings.Contains(o, "hunter2") {
			t.Fatalf("secret leaked: %s", o)
		}
	}
}

func TestValidate(t *testing.T) {
	for _, bad := range []string{"keychain:", "keychain:svc", "keychain:/acct", "env:", "cmd:  "} {
		if Validate(bad) == nil {
			t.Errorf("Validate(%q) = nil", bad)
		}
	}
	for _, good := range []string{"", "keychain:a/b", "env:X", "cmd:x", "plain"} {
		if err := Validate(good); err != nil {
			t.Errorf("Validate(%q) = %v", good, err)
		}
	}
}

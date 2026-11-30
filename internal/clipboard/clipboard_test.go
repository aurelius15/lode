package clipboard

import (
	"bytes"
	"testing"
)

func TestOSC52(t *testing.T) {
	var b bytes.Buffer
	if err := WriteOSC52(&b, "orders-prod"); err != nil {
		t.Fatal(err)
	}
	if want := "\x1b]52;c;b3JkZXJzLXByb2Q=\a"; b.String() != want {
		t.Fatalf("got %q, want %q", b.String(), want)
	}
}

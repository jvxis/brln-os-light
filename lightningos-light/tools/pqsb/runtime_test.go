package pqsb

import (
	"context"
	"os"
	"testing"
	"time"
)

// The native verifier must accept the known-good witness and reject the bad
// witness with only the bundled runtime on the path.
func TestBundledSignerSelfTest(t *testing.T) {
	if !Available() {
		t.Skip("Linux signer test")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	root := t.TempDir()
	if err := Run(ctx, root, "selftest", nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("temporary signer files left behind", err)
	}
}

package web

import (
	"os/exec"
	"testing"
)

// TestLibJS runs the UI helper tests with Node when it is installed.
func TestLibJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.Command(node, "--test", "static/lib.test.mjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node tests failed: %v\n%s", err, out)
	}
}

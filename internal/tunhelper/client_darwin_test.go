package tunhelper

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Check the actual macOS parsers without running the script, loading a job
// or displaying an authorization prompt on a developer's machine.
func TestMacOSComponentSyntax(t *testing.T) {
	target := filepath.Join(t.TempDir(), "authorize.scpt")
	if out, err := exec.Command("/usr/bin/osacompile", "-o", target, "-e", appleScript).CombinedOutput(); err != nil {
		t.Fatalf("osacompile: %v: %s", err, out)
	}
	cmd := exec.Command("/usr/bin/plutil", "-lint", "-")
	cmd.Stdin = strings.NewReader(userJob(501).manifest())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("plutil: %v: %s", err, out)
	}
}

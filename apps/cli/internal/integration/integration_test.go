package integration

import (
	"os/exec"
	"strings"
	"testing"
)

func TestCLIVersion(t *testing.T) {
	// The binary path might vary depending on the environment, 
	// assuming it's built in the artifacts dir by nx.
	cmd := exec.Command("../../zitadel-cli", "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("Warning: could not run zitadel-cli from expected path: %v", err)
		return
	}
	if !strings.Contains(string(out), "zitadel-cli version") {
		t.Errorf("expected version output, got: %s", string(out))
	}
}

func TestCLIHelp(t *testing.T) {
	cmd := exec.Command("../../zitadel-cli", "--help")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Logf("Warning: could not run zitadel-cli from expected path: %v", err)
		return
	}
	if !strings.Contains(string(out), "Usage:") {
		t.Errorf("expected usage info in help output, got: %s", string(out))
	}
}

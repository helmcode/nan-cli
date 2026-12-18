package cli

import (
	"os"
	"strings"
	"testing"
)

// The README and the help describe the same credential rules. These checks
// keep the claims that were once wrong (writes are portal-only, tokens only
// work for runs) from coming back, and the ones agents rely on in place.

func readREADME(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatalf("read README: %v", err)
	}
	return string(b)
}

func TestREADMECredentialContract(t *testing.T) {
	readme := readREADME(t)
	for _, want := range []string{
		"features.write_api",
		"`secrets:read`", "`secrets:write`", "`automations:write`", "`automations:read`", "`automations:run`",
		"NAN_TOKEN", "--token-file",
		"Approving a proposal",
		"nan auth status --json",
		"nan setup --tool codex --dry-run",
		"--key -",
		"https://nan.builders/docs/cli",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README does not mention %q", want)
		}
	}
	for _, stale := range []string{
		"portal-only today",
		"writing a secret and\nediting an automation need the web portal",
		"Approving a proposal, writing a secret and\nediting an automation need the web portal",
		"and for listing your\nworkspaces, and nothing else",
	} {
		if strings.Contains(readme, stale) {
			t.Errorf("README still says %q", stale)
		}
	}
}

func TestHelpCredentialContract(t *testing.T) {
	if strings.Contains(loginCmd.Long, "Tokens work for nan run and nan runs") {
		t.Error("nan auth login --help still says tokens only work for runs")
	}
	for _, want := range []string{"nan secrets", "nan automations", "nan gpu"} {
		if !strings.Contains(loginCmd.Long, want) {
			t.Errorf("nan auth login --help does not mention %q", want)
		}
	}
	for _, want := range []string{"features.write_api", "portal only", "Approving a proposal is portal-only"} {
		if !strings.Contains(writeCredentialHelp, want) {
			t.Errorf("write commands' help does not mention %q", want)
		}
	}
	if !strings.Contains(runCmd.Long, "nan secrets set") {
		t.Error("nan run --help does not say a provider key can be saved with nan secrets set")
	}
	if !strings.Contains(pastedKeyHint, "nan secrets set") {
		t.Error("the pasted-key hint does not offer nan secrets set")
	}
}

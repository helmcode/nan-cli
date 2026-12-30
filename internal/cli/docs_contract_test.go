package cli

import (
	"os"
	"regexp"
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

func TestREADMEMachineWorkflow(t *testing.T) {
	_, gpu, _ := strings.Cut(readREADME(t), "## Dedicated GPUs\n")
	intro, section, found := strings.Cut(gpu, "### GPU Machines\n")
	if !found {
		t.Fatal("missing GPU Machines guide")
	}
	section, _, _ = strings.Cut(section, "\n### ")
	delegation, _, _ := strings.Cut(section, "\n#### Prepare a project offline")
	if name := regexp.MustCompile(`(?i)\b(codex|claude|hermes|pi|omp)\b`).FindString(delegation); name != "" {
		t.Errorf("GPU Machines delegation names a specific agent %q", name)
	}
	for _, stale := range []string{"pilot", "enabled accounts", "allowlisted"} {
		if strings.Contains(strings.ToLower(intro+section), stale) {
			t.Errorf("GPU Machines guide still mentions %q", stale)
		}
	}
	for _, want := range []string{
		"any agent", "nan-gpu", "nan gpu machines capabilities --json", "max_active_rentals", "stopping",
		"available=true", "available=false", "examples/test_gpu_machine.py",
		"--sha256 REVIEWED_SHA256 --accept-external", "complete=true",
		"--max-micros APPROVED_MICROS", "start_outcome_unknown", "billing_ended_at",
		"--resume MACHINE_ID", "checkpoint_sha256", "ready_at - billing_started_at", "before staging",
		"--storage large-v1", "large_storage.runtimes", "--runtime unreal-linux-v1",
		"nan gpu machines unreal pack", "nan gpu machines unreal verify", "PLAN_SHA256", "--mode movie", "--mode sequence",
		"volume_storage", "nan gpu machines volume push", "nan gpu machines volume pull", "nan gpu machines volume get",
		"nan gpu machines volume list", "nan gpu machines volume stage", "nan gpu machines volume delete", "100 GiB", "64 GiB", "30 days",
		"Keep a local copy", "Windows", "volume access", "repeated PNGs within a shot", "241 min", "258 min", "creates no checkpoint",
		"packaged Linux build", "6,516 seconds", "1,908 seconds", "--storage medium-v1", "medium_storage.runtimes", "4 GiB", "1 GiB", "16 GiB",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("GPU Machines guide does not mention %q", want)
		}
	}
	// Keep every action discoverable as a standalone command an agent can use.
	for _, cmd := range gpuCommands(nil).machines().Commands() {
		if !strings.Contains(section, "\nnan gpu machines "+cmd.Name()+" ") {
			t.Errorf("missing GPU Machines example for %s", cmd.Name())
		}
	}
}

func TestREADMESessionWorkflow(t *testing.T) {
	_, section, found := strings.Cut(readREADME(t), "#### Reuse a GPU between commands\n")
	if !found {
		t.Fatal("missing session workflow")
	}
	section, _, _ = strings.Cut(section, "\n#### ")
	for _, cmd := range gpuCommands(nil).machineSessions().Commands() {
		if !strings.Contains(section, "\nnan gpu machines sessions "+cmd.Name()+" ") {
			t.Errorf("missing session example for %s", cmd.Name())
		}
	}
	for _, want := range []string{"--confirm VERSION", "removable", "snapshot_changed", "irreversible", "--limit-micros", "--max-micros", "--discard-unsaved", "--resume SESSION_ID", "session_not_settled", "correction_needed", "30 days", "128 MiB", "15 minutes", "10 minutes", "idle_seconds", "quick_idle_seconds", "--alternate-host", "alternate_host", "start_options_conflict", "0.2.57", "--until settled", "--wait-for-space", "transfer_failed", "storage_full", "untrusted", "/tmp/project", "--id COMMAND_UUID", "--extract"} {
		if !strings.Contains(section, want) {
			t.Errorf("missing session guidance for %s", want)
		}
	}
}

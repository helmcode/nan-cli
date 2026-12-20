package cli

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestImageCheckLocalOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires POSIX Python")
	}
	if err := exec.CommandContext(t.Context(), "python3", "-I", "-S", "-c", "import sys; sys.exit(sys.version_info < (3, 10))").Run(); err != nil {
		t.Skip("requires Python 3.10+")
	}
	dir := filepath.Join(t.TempDir(), "private-image")
	cmd := exec.CommandContext(t.Context(), "python3", "-B", "-c", "import image_profile_test as i, sys; print(i.fixture(i.Path(sys.argv[1])))", dir)
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(raw))
	if !LocalOnly(gpuCommands(nil).imageCheck()) {
		t.Fatal("offline annotation")
	}
	run := func(key string) (string, error) {
		return runGPU(t, "", func(http.ResponseWriter, *http.Request) { t.Error("unexpected network") }, "jobs", "check-image", dir, "--digest", key, "--json")
	}
	// A version manager may use both variables to locate its interpreter.
	shims := t.TempDir()
	shim := `#!/bin/sh
test -n "$HOME" && test -z "$NAN_IMAGE_TEST_SECRET" || exit 1
export PATH="${PATH#*:}"
exec python3 "$@"
`
	if err := os.WriteFile(filepath.Join(shims, "python3"), []byte(shim), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", shims+":"+os.Getenv("PATH"))
	t.Setenv("NAN_IMAGE_TEST_SECRET", "must-not-pass")
	out, err := run(key)
	var result struct {
		Local   bool   `json:"local_only"`
		Checked *bool  `json:"capabilities_checked"`
		Hosted  *bool  `json:"hosted_execution"`
		Digest  string `json:"digest"`
		Profile string `json:"profile"`
	}
	if err != nil || json.Unmarshal([]byte(out), &result) != nil || !result.Local || result.Checked == nil || *result.Checked || result.Hosted == nil || *result.Hosted || result.Digest != key || result.Profile != "app-v1" || strings.Contains(out, "private-image") {
		t.Fatalf("%v %s", err, out)
	}
	dir += string([]byte{0xff})
	if _, err := run(key); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatal("invalid path should be rejected before JSON encoding")
	}
	dir = filepath.Join(filepath.Dir(dir), "private-image")
	for _, bad := range []string{"", "latest", fmt.Sprintf("sha256:%x", sha256.Sum256(nil))} {
		out, err := run(bad)
		if err == nil || strings.Contains(out+err.Error(), "private-image") {
			t.Fatal("bad digest accepted or leaked")
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "executed")); !os.IsNotExist(err) {
		t.Fatal("ran image")
	}
}

package cli

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

// Every rejected dataset archive must name the rule it broke, so the caller
// knows which file to rename, hide or remove.
func TestGPUMachineDatasetPackDiagnostics(t *testing.T) {
	long := strings.Repeat("a", 101)
	for _, tc := range []struct {
		name  string
		want  string
		setup func(*testing.T, string) error
	}{
		{"hidden file", "hidden path not allowed in dataset archive: .DS_Store", func(_ *testing.T, dir string) error {
			return os.WriteFile(filepath.Join(dir, ".DS_Store"), []byte("x"), 0o600)
		}},
		{"hidden directory", "hidden path not allowed in dataset archive: .git", func(_ *testing.T, dir string) error {
			if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(dir, ".git/config"), []byte("x"), 0o600)
		}},
		{"unsupported characters", "path contains unsupported characters (use ASCII letters, digits, _, ., -): bad name", func(_ *testing.T, dir string) error {
			return os.WriteFile(filepath.Join(dir, "bad name"), []byte("x"), 0o600)
		}},
		{"long path", "path longer than 100 bytes is not allowed in dataset archive: " + long, func(_ *testing.T, dir string) error {
			return os.WriteFile(filepath.Join(dir, long), []byte("x"), 0o600)
		}},
		{"symlink", "symlinks are not allowed in dataset archive: link", func(_ *testing.T, dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "data.bin"), []byte("x"), 0o600); err != nil {
				return err
			}
			return os.Symlink("data.bin", filepath.Join(dir, "link"))
		}},
		{"hard link", "hard links are not allowed in dataset archive: data.bin", func(_ *testing.T, dir string) error {
			if err := os.WriteFile(filepath.Join(dir, "data.bin"), []byte("x"), 0o600); err != nil {
				return err
			}
			return os.Link(filepath.Join(dir, "data.bin"), filepath.Join(dir, "other"))
		}},
		{"empty directory", "dataset archive has no files: add at least one regular file", func(*testing.T, string) error {
			return nil
		}},
		{"oversize entry", "dataset archive is limited to 8 GiB including headers: big.bin", func(_ *testing.T, dir string) error {
			file := filepath.Join(dir, "big.bin")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				return err
			}
			return os.Truncate(file, api.GPUMachineDatasetBytes)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "data.tar")
			if err := tc.setup(t, dir); err != nil {
				t.Fatal(err)
			}
			out, err := runGPU(t, "", machineNoRequest(t), "machines", "datasets", "pack", dir, "--out", dst, "--json")
			if err == nil || out != "" {
				t.Fatalf("accepted %s: %s", tc.name, out)
			}
			if code := gpuFailure(err).Code; code != "invalid_dataset" {
				t.Errorf("code %q", code)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("message %q does not name %q", err.Error(), tc.want)
			}
			if _, err := os.Lstat(dst); !os.IsNotExist(err) {
				t.Error("left an unsafe archive")
			}
		})
	}
}

func TestGPUMachineDatasetPackLimits(t *testing.T) {
	dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "data.tar")
	for i := 0; i <= maxMachineFiles; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d", i)), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := runGPU(t, "", machineNoRequest(t), "machines", "datasets", "pack", dir, "--out", dst, "--json")
	if err == nil || !strings.Contains(err.Error(), "dataset archive is limited to 4096 files") {
		t.Fatalf("file limit %v", err)
	}

	// Writing the archive inside the directory it packs would read it back.
	out, err := runGPU(t, "", machineNoRequest(t), "machines", "datasets", "pack", dir, "--out", filepath.Join(dir, "data.tar"), "--json")
	if err == nil || out != "" || !strings.Contains(err.Error(), "output archive path must be outside the source directory") {
		t.Fatalf("inside out %q %v", out, err)
	}
}

// A dataset refusal must explain the dataset rules instead of falling through
// to the managed-job bundle hints.
func TestGPUMachineDatasetHints(t *testing.T) {
	data := []byte("rows\n")
	path := filepath.Join(t.TempDir(), "rows.parquet")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	serve := func(status int, code string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"error":%q}`, code)
		}
	}
	_, err := runGPU(t, "session", serve(http.StatusBadRequest, "invalid_dataset"), "machines", "datasets", "upload", path, "--sha256", isolatedBundleDigest(data), "--accept-external")
	if err == nil {
		t.Fatal("accepted an invalid dataset")
	}
	for _, want := range []string{"1 byte to 8 GiB", "--accept-external", "nan gpu machines datasets pack"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("invalid_dataset hint %q is missing %q", err.Error(), want)
		}
	}
	if strings.Contains(err.Error(), "JSONL") || strings.Contains(err.Error(), "8 MiB") {
		t.Errorf("invalid_dataset fell through to the job hints: %q", err.Error())
	}

	for code, want := range map[string]string{
		"dataset_in_use": "staged copies",
		"active_job":     "still uses this dataset",
	} {
		_, err := runGPU(t, "session", serve(http.StatusConflict, code), "machines", "datasets", "rm", gpuID)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", code, err)
		}
	}
}

package cli

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGPUIsolatedLogs(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		offset   int
		data     []byte
	}{
		{"empty", gpuID, 0, nil},
		{"binary", gpuID, 0, []byte("private\x1b\x00\xff")},
		{"tail after replacement", nextProgram, 35 * 65536, bytes.Repeat([]byte("private\n"), 8192)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			digest := isolatedBundleDigest(tc.data)
			encoded := base64.StdEncoding.EncodeToString(tc.data)
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.RequestURI() != "/api/gpu/jobs/isolated/"+gpuID+"/logs" {
					t.Errorf("%s %s", r.Method, r.URL)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"job_id": tc.id, "offset": tc.offset, "data_base64": encoded, "sha256": digest, "extra": "private"})
			}
			for _, jsonMode := range []bool{false, true} {
				dest := filepath.Join(t.TempDir(), "logs")
				args := []string{"jobs", "isolated", "logs", gpuID, "--out", dest}
				if jsonMode {
					args = append(args, "--json")
				}
				out, err := runGPU(t, "session", serve, args...)
				if err != nil || strings.Contains(out, "private") || encoded != "" && strings.Contains(out, encoded) {
					t.Fatalf("logs %q %v", out, err)
				}
				if jsonMode {
					want := fmt.Sprintf(`{"job_id":%q,"offset":%d,"output_bytes":%d,"sha256":%q}`, tc.id, tc.offset, len(tc.data), digest)
					if !sameGPUJSON(out, want) {
						t.Errorf("metadata %s", out)
					}
				} else {
					wantAll(t, "logs", out, tc.id, fmt.Sprintf("offset %d", tc.offset), "untrusted")
				}
				data, err := os.ReadFile(dest)
				if err != nil || !bytes.Equal(data, tc.data) {
					t.Fatalf("saved %d bytes %v", len(data), err)
				}
				if info, err := os.Stat(dest); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
					t.Errorf("permissions %v %v", info, err)
				}
			}
		})
	}
}

func TestGPUIsolatedLogsInvalid(t *testing.T) {
	digest := isolatedBundleDigest(nil)
	good := fmt.Sprintf(`{"job_id":%q,"offset":0,"sha256":%q,"data_base64":""}`, gpuID, digest)
	large := make([]byte, 65537)
	for _, tc := range []struct{ name, reply string }{
		{"missing data", strings.Replace(good, `,"data_base64":""`, "", 1)},
		{"null data", strings.Replace(good, `""`, "null", 1)},
		{"invalid id", strings.Replace(good, gpuID, "private", 1)},
		{"missing offset", strings.Replace(good, `"offset":0,`, "", 1)},
		{"excessive offset", strings.Replace(good, `"offset":0`, `"offset":9223372036854775808`, 1)},
		{"range overflow", fmt.Sprintf(`{"job_id":%q,"offset":9223372036854775807,"sha256":%q,"data_base64":"YQ=="}`, gpuID, isolatedBundleDigest([]byte("a")))},
		{"negative", strings.Replace(good, `"offset":0`, `"offset":-1`, 1)},
		{"short tail at nonzero offset", strings.Replace(good, `"offset":0`, `"offset":1`, 1)},
		{"fractional", strings.Replace(good, `"offset":0`, `"offset":1.5`, 1)},
		{"digest", strings.Replace(good, digest, strings.Repeat("0", 64), 1)},
		{"uppercase", strings.Replace(good, digest, strings.ToUpper(digest), 1)},
		{"invalid base64", strings.Replace(good, `""`, `"private#"`, 1)},
		{"noncanonical", strings.Replace(good, `""`, `"\n"`, 1)},
		{"large", fmt.Sprintf(`{"job_id":%q,"offset":0,"sha256":%q,"data_base64":%q}`, gpuID, isolatedBundleDigest(large), base64.StdEncoding.EncodeToString(large))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, "jobs", "isolated", "logs", gpuID, "--out", filepath.Join(dir, "logs"), "--json")
			if err == nil || gpuFailure(err).Code != "invalid_response" || out != "" || strings.Contains(err.Error(), "private") {
				t.Fatalf("%s %v", out, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("files %v %v", files, err)
			}
		})
	}
}

func TestGPUIsolatedLogsLocalChecks(t *testing.T) {
	existing := programInput(t, []byte("keep"))
	for _, args := range [][]string{{gpuID}, {gpuID, "--out", "-"}, {gpuID, "--out", existing}, {"invalid", "--out", filepath.Join(t.TempDir(), "new")}} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, append([]string{"jobs", "isolated", "logs"}, args...)...)
		if err == nil || out != "" {
			t.Fatalf("%v %s %v", args, out, err)
		}
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep" {
		t.Fatal("overwritten destination")
	}
}

func TestGPUIsolatedLogsUnavailable(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "logs")
	human, diag := gpuRefusal(t, "jobs isolated logs "+gpuID+" --out "+dest, 503, `{"error":"program_logs_unavailable","message":"private","data_base64":"private"}`)
	wantAll(t, "logs", diag, "program_logs_unavailable")
	wantAll(t, "logs", human, "isolated get")
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("unavailable logs published")
	}
}

package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

const xlargeProfileJSON = `{"storage":"xlarge-v1","runtimes":["pytorch-v1","blender-4.5-v1"],"project_bytes":4294967296,"dataset_bytes":8589934592,"output_bytes":4294967296,"checkpoint_bytes":2147483648,"checkpoint_total_bytes":34359738368,"scratch_bytes":34359738368,"collection_seconds":8564,"logs_supported":true,"compile_cache_supported":true,"gpu_counts":[1,2,4],"gpu_models":["RTX 3090","RTX 4090","RTX 5090","RTX PRO 4000","RTX PRO 4500","RTX PRO 5000","RTX PRO 6000","L40S","A100","H100","B200","B300"]}`

func xlargeCaps(replacements ...string) string {
	body := `{"xlarge_storage":` + xlargeProfileJSON + `,"medium_storage":` + mediumProfileJSON + `,"large_storage":` + largeProfileJSON + `,"runtimes":["pytorch-v1","blender-4.5-v1"],` + machineCapsJSON[1:]
	body = strings.Replace(body, `"max_minutes":120`, `"max_minutes":480`, 1)
	for i := 0; i+1 < len(replacements); i += 2 {
		body = strings.Replace(body, replacements[i], replacements[i+1], 1)
	}
	return body
}

// Eight hours keeps the same 8-second planning rule that large profiles use:
// 480*60 >= 8564 + 8 + 270, and 450000*527/60 = 3952500 EUR micros.
func xlargeQuote(replacements ...string) string {
	body := strings.NewReplacer(
		`"minutes":120`, `"minutes":480`,
		`"max_micros":1252500`, `"max_micros":3952500`,
		`"collection_seconds":600`, `"storage":"xlarge-v1","collection_seconds":8564,"dataset_sha256":"`+gpuIsolatedBundleSHA+`","compile_cache":true,"gpu_count":2`,
	).Replace(machineQuoteJSON)
	for i := 0; i+1 < len(replacements); i += 2 {
		body = strings.Replace(body, replacements[i], replacements[i+1], 1)
	}
	return body
}

func TestGPUMachineXLargeCapabilities(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"dataset bytes", "8589934592", "8589934593"},
		{"tiny dataset", "8589934592", "1048576"},
		{"output bytes", "4294967296", "4294967297"},
		{"checkpoint bytes", "2147483648", "2147483649"},
		{"scratch below inputs", "34359738368", "1"},
		{"checkpoint total", "34359738368", "1073741824"},
		{"collection beyond window", "8564", "30000"},
		{"runtimes", `["pytorch-v1","blender-4.5-v1"]`, `["pytorch-v1","pytorch-v1"]`},
		{"gpu counts only two", `[1,2,4]`, `[2,4]`},
		{"gpu counts unsupported", `[1,2,4]`, `[1,3]`},
		{"gpu counts duplicate", `[1,2,4]`, `[1,1]`},
		{"gpu model too long", `"RTX 4090"`, `"` + strings.Repeat("x", 97) + `"`},
		{"gpu model duplicate", `["RTX 3090","RTX 4090"`, `["RTX 3090","RTX 3090"`},
		{"too many gpu models", `"B200","B300"]`, `"B200","B300","M1","M2","M3","M4","M5","M6","M7","M8","M9","M10","M11","M12","M13"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := xlargeCaps()
			// Restrict each replacement to the xlarge profile.
			start := strings.Index(body, xlargeProfileJSON)
			profile := strings.Replace(xlargeProfileJSON, tc.from, tc.to, 1)
			body = body[:start] + profile + body[start+len(xlargeProfileJSON):]
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "capabilities", "--json")
			if err == nil || out != "" {
				t.Fatalf("accepted %s: %s", tc.name, out)
			}
		})
	}

	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, xlargeCaps()) }
	out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, xlargeCaps()) {
		t.Fatalf("capabilities %s %v", out, err)
	}
	out, err = runGPU(t, "session", serve, "machines", "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "xlarge capabilities", out, "--storage xlarge-v1", "8 GiB", "32 GiB", "8564 seconds", "GPU counts", "1, 2, 4", "RTX PRO 6000", "B300", "H100", "Compile cache", "machines logs")

	// Exactly 24 GPU models is the upper bound and must be accepted.
	twentyFour := xlargeCaps(`"B200","B300"]`, `"B200","B300","M1","M2","M3","M4","M5","M6","M7","M8","M9","M10","M11","M12"]`)
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, twentyFour)
	}, "machines", "capabilities", "--json")
	if err != nil || !strings.Contains(out, `"M12"`) {
		t.Fatalf("24 gpu models rejected: %s %v", out, err)
	}

	// Unknown future profiles are ignored, and one GPU alone is still valid.
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, xlargeCaps(`"gpu_counts":[1,2,4]`, `"gpu_counts":[1]`, `"xlarge-v1"`, `"future-v9"`))
	}, "machines", "capabilities", "--json")
	if err != nil || strings.Contains(out, "future") || strings.Contains(out, "xlarge_storage") {
		t.Fatalf("unknown profile accepted: %s %v", out, err)
	}
}

func TestGPUMachineXLargeQuote(t *testing.T) {
	var calls atomic.Int32
	serve := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case machineAPI + "/capabilities":
			if r.Method != "GET" {
				t.Error("expected a capabilities read")
			}
			_, _ = io.WriteString(w, xlargeCaps())
		case machineAPI + "/quote":
			raw, _ := io.ReadAll(r.Body)
			want := `{"storage":"xlarge-v1","project_id":"` + gpuID + `","minutes":480,"dataset_id":"` + gpuID + `","compile_cache":true,"gpu_count":2,"gpu":"RTX 4090"}`
			if r.Method != "POST" || !sameGPUJSON(string(raw), want) {
				t.Errorf("request %s %s", r.URL.Path, raw)
			}
			_, _ = io.WriteString(w, xlargeQuote())
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}
	args := []string{"machines", "quote", gpuID, "--minutes", "480", "--storage", "xlarge-v1", "--dataset", gpuID, "--compile-cache", "--gpus", "2", "--gpu", "RTX 4090"}
	out, err := runGPU(t, "session", serve, args...)
	if err != nil || calls.Load() != 2 {
		t.Fatalf("xlarge quote %s %v", out, err)
	}
	wantAll(t, "xlarge quote", out, "2× RTX 4090", "Storage: xlarge-v1", "Dataset SHA-256", "Compile cache: enabled", "8564 seconds")
	out, err = runGPU(t, "session", serve, append(args, "--json")...)
	if err != nil || calls.Load() != 4 || !sameGPUJSON(out, xlargeQuote()) {
		t.Fatalf("xlarge quote JSON %s %v", out, err)
	}

	// One GPU is the legacy default and stays out of the request.
	var count atomic.Int32
	out, err = runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if count.Add(1) == 2 {
			raw, _ := io.ReadAll(r.Body)
			if !sameGPUJSON(string(raw), `{"storage":"xlarge-v1","project_id":"`+gpuID+`","minutes":480}`) {
				t.Errorf("legacy shape %s", raw)
			}
			_, _ = io.WriteString(w, strings.NewReplacer(
				`"minutes":120`, `"minutes":480`, `"max_micros":1252500`, `"max_micros":3952500`,
				`"collection_seconds":600`, `"storage":"xlarge-v1","collection_seconds":8564`,
			).Replace(machineQuoteJSON))
			return
		}
		_, _ = io.WriteString(w, xlargeCaps())
	}, "machines", "quote", gpuID, "--minutes", "480", "--storage", "xlarge-v1", "--gpus", "1", "--json")
	if err != nil || count.Load() != 2 {
		t.Fatalf("single GPU quote %s %v", out, err)
	}
}

func TestGPUMachineXLargeQuoteValidation(t *testing.T) {
	for _, args := range [][]string{
		{"--dataset", gpuID},
		{"--compile-cache"},
		{"--gpus", "2"},
		{"--storage", "medium-v1", "--dataset", gpuID},
		{"--storage", "large-v1", "--compile-cache"},
		{"--storage", "large-v1", "--gpus", "2"},
		{"--storage", "xlarge-v1", "--gpus", "3"},
		{"--storage", "xlarge-v1", "--gpus", "0"},
		{"--storage", "xlarge-v1", "--dataset", "not-a-uuid"},
		{"--storage", "xlarge-v1", "--gpu", "bad\nmodel"},
		{"--storage", "future"},
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "quote", gpuID, "--minutes", "480"}, args...)...)
		if err == nil || out != "" {
			t.Errorf("accepted %v: %s", args, out)
		}
	}

	// Capability checks that need the preflight reply.
	for _, tc := range []struct {
		name string
		caps string
		args []string
	}{
		{"single GPU account", xlargeCaps(`"gpu_counts":[1,2,4]`, `"gpu_counts":[1]`), []string{"--gpus", "2"}},
		{"unknown model", xlargeCaps(`"gpu_models":["RTX 3090","RTX 4090","RTX 5090","RTX PRO 4000","RTX PRO 4500","RTX PRO 5000","RTX PRO 6000","L40S","A100","H100","B200","B300"]`, `"gpu_models":["RTX 4090"]`), []string{"--gpu", "RTX PRO 6000"}},
		{"compile cache unavailable", xlargeCaps(`"compile_cache_supported":true`, `"compile_cache_supported":false`), []string{"--compile-cache"}},
		{"datasets unavailable", xlargeCaps(`"dataset_bytes":8589934592,`, ``), []string{"--dataset", gpuID}},
		{"runtime absent", xlargeCaps(`"runtimes":["pytorch-v1","blender-4.5-v1"]`, `"runtimes":["pytorch-v1"]`), []string{"--runtime", "blender-4.5-v1"}},
		{"xlarge not advertised", largeCapsJSON, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != machineAPI+"/capabilities" {
					t.Error("quoted despite the capability check")
				}
				_, _ = io.WriteString(w, tc.caps)
			}, append([]string{"machines", "quote", gpuID, "--minutes", "480", "--storage", "xlarge-v1"}, tc.args...)...)
			if err == nil || out != "" {
				t.Fatalf("accepted unavailable terms: %s %v", out, err)
			}
		})
	}

	for _, reply := range []string{
		xlargeQuote(`"gpu_count":2`, `"gpu_count":1`),
		xlargeQuote(`"compile_cache":true`, `"compile_cache":false`),
		xlargeQuote(`,"compile_cache":true`, ``),
		xlargeQuote(`"dataset_sha256":"`+gpuIsolatedBundleSHA+`",`, ``),
		xlargeQuote(`"gpu_count":2`, `"gpu_count":3`),
		xlargeQuote(`"gpu_count":2`, `"gpu_count":2,"vram_gb":5000`),
		xlargeQuote(`"collection_seconds":8564`, `"collection_seconds":6516`),
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == machineAPI+"/capabilities" {
				_, _ = io.WriteString(w, xlargeCaps())
				return
			}
			_, _ = io.WriteString(w, reply)
		}, "machines", "quote", gpuID, "--minutes", "480", "--storage", "xlarge-v1", "--dataset", gpuID, "--compile-cache", "--gpus", "2", "--json")
		if err == nil || out != "" {
			t.Errorf("accepted changed terms: %s", out)
		}
	}
}

func xlargeMachineJSON(replacements ...string) string {
	body := strings.Replace(machineJSON, `"minutes":120`, `"minutes":480`, 1)
	body = strings.TrimSuffix(body, "}") + `,"storage":"xlarge-v1","dataset_id":"` + gpuID + `","dataset_sha256":"` + gpuIsolatedBundleSHA + `","compile_cache":true,"gpu_count":2,"logs_available":true}`
	for i := 0; i+1 < len(replacements); i += 2 {
		body = strings.Replace(body, replacements[i], replacements[i+1], 1)
	}
	return body
}

func TestGPUMachineXLargeRunView(t *testing.T) {
	body := xlargeMachineJSON()
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "xlarge run", out, "2× RTX 4090", "Dataset: "+gpuID, "Compile cache: enabled", "nan gpu machines logs "+gpuID)
	vramBody := xlargeMachineJSON(`"gpu":"RTX 4090"`, `"gpu":"RTX PRO 6000"`, `"gpu_count":2`, `"gpu_count":2,"vram_gb":192`)
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, vramBody) }, "machines", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "xlarge run vram", out, "2× RTX PRO 6000 (192 GB VRAM)")
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "get", gpuID, "--json")
	if err != nil || !sameGPUJSON(out, body) {
		t.Fatalf("xlarge run JSON %s %v", out, err)
	}
	for _, invalid := range []string{
		strings.Replace(body, `"storage":"xlarge-v1",`, ``, 1),
		strings.Replace(body, `"storage":"xlarge-v1"`, `"storage":"large-v1"`, 1),
		strings.Replace(body, `"gpu_count":2`, `"gpu_count":3`, 1),
		strings.Replace(body, `"gpu_count":2`, `"gpu_count":2,"vram_gb":5000`, 1),
		strings.Replace(body, `"dataset_sha256":"`+gpuIsolatedBundleSHA+`",`, ``, 1),
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, invalid) }, "machines", "get", gpuID, "--json")
		if err == nil || out != "" {
			t.Errorf("accepted invalid run view: %s", out)
		}
	}
	// A compile cache explicitly disabled is still valid.
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, xlargeMachineJSON(`"compile_cache":true`, `"compile_cache":false`, `,"logs_available":true`, ``))
	}, "machines", "get", gpuID, "--json")
	if err != nil || strings.Contains(out, "Compile cache") {
		t.Fatalf("disabled compile cache %s %v", out, err)
	}
}

func datasetPackFixture(t *testing.T, files map[string][]byte) (string, []byte) {
	t.Helper()
	dir, archive := t.TempDir(), filepath.Join(t.TempDir(), "data.tar")
	for name, body := range files {
		full := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runGPU(t, "", machineNoRequest(t), "machines", "datasets", "pack", dir, "--out", archive, "--json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "dataset pack", out, "local_only", "files", isolatedBundleDigest(raw), fmt.Sprint(len(raw)))
	return archive, raw
}

func TestGPUMachineDatasetPack(t *testing.T) {
	files := map[string][]byte{"rows.parquet": []byte("data"), "nested/weights.npy": []byte("-----BEGIN PRIVATE KEY-----")}
	_, a := datasetPackFixture(t, files)
	_, b := datasetPackFixture(t, files)
	if !bytes.Equal(a, b) {
		t.Fatal("expected a deterministic archive")
	}
	r := tar.NewReader(bytes.NewReader(a))
	for _, name := range []string{"nested/weights.npy", "rows.parquet"} {
		h, err := r.Next()
		if err != nil || h.Name != name || h.Format != tar.FormatUSTAR || h.Mode != 0o600 || h.ModTime.Unix() != 0 {
			t.Fatalf("header %+v err %v", h, err)
		}
	}
	if _, err := r.Next(); err != io.EOF {
		t.Fatalf("end %v", err)
	}

	for _, bad := range []string{"empty", "symlink", "hardlink", "invalid path", "oversize"} {
		t.Run(bad, func(t *testing.T) {
			dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "data.tar")
			file := filepath.Join(dir, "data.bin")
			var err error
			switch bad {
			case "empty":
			case "symlink":
				err = os.Symlink(dir, filepath.Join(dir, "other"))
			case "hardlink":
				err = os.WriteFile(file, []byte("data"), 0o600)
				if err == nil {
					err = os.Link(file, filepath.Join(dir, "other"))
				}
			case "invalid path":
				err = os.WriteFile(filepath.Join(dir, "bad name"), []byte("data"), 0o600)
			case "oversize":
				err = os.WriteFile(file, nil, 0o600)
				if err == nil {
					err = os.Truncate(file, api.GPUMachineDatasetBytes)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := runGPU(t, "", machineNoRequest(t), "machines", "datasets", "pack", dir, "--out", dst, "--json")
			if err == nil || out != "" {
				t.Fatalf("accepted %s", bad)
			}
			if _, err := os.Lstat(dst); !os.IsNotExist(err) {
				t.Error("left an unsafe archive")
			}
		})
	}
	for _, args := range [][]string{{}, {".", "--out", "-"}, {".", "--out", filepath.Join(t.TempDir(), "x.tar"), "extra"}} {
		if _, err := runGPU(t, "", machineNoRequest(t), append([]string{"machines", "datasets", "pack"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestGPUMachineDatasetUpload(t *testing.T) {
	data := []byte(`{"row":1}` + "\n")
	path := filepath.Join(t.TempDir(), "rows.parquet")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(data)
	var calls atomic.Int32
	serve := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch {
		case r.URL.Path == machineAPI+"/datasets":
			raw, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || !sameGPUJSON(string(raw), fmt.Sprintf(`{"sha256":"%s","bytes":%d,"accept_external":true}`, digest, len(data))) {
				t.Errorf("create %s %s", r.URL.Path, raw)
			}
			_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":0,"complete":false}`, gpuID, digest, len(data))
		case strings.HasSuffix(r.URL.Path, "/parts/0"):
			raw, _ := io.ReadAll(r.Body)
			if r.Method != "PUT" || r.URL.Path != machineAPI+"/datasets/"+gpuID+"/parts/0" || !bytes.Equal(raw, data) {
				t.Errorf("part %s %q", r.URL.Path, raw)
			}
			_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":false}`, gpuID, digest, len(data), len(data))
		case strings.HasSuffix(r.URL.Path, "/finish"):
			if r.Method != "POST" || r.URL.Path != machineAPI+"/datasets/"+gpuID+"/finish" {
				t.Errorf("finish %s %s", r.Method, r.URL.Path)
			}
			_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":true,"expires_at":"2030-01-01T10:00:00Z"}`, gpuID, digest, len(data), len(data))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}
	args := []string{"machines", "datasets", "upload", path, "--sha256", digest, "--accept-external"}
	out, err := runGPU(t, "session", serve, args...)
	if err != nil || calls.Load() != 3 {
		t.Fatalf("upload %s %v", out, err)
	}
	wantAll(t, "dataset upload", out, gpuID, "2030-01-01T10:00:00Z", "--dataset "+gpuID)
	out, err = runGPU(t, "session", serve, append(args, "--json")...)
	if err != nil || calls.Load() != 6 || !strings.Contains(out, `"complete": true`) {
		t.Fatalf("upload JSON %s %v", out, err)
	}
}

func TestGPUMachineDatasetUploadChecks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.bin")
	if err := os.WriteFile(path, []byte("private-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest([]byte("private-bytes"))
	for _, args := range [][]string{
		{path},
		{path, "--sha256", digest},
		{path, "--accept-external"},
		{path, "--sha256", strings.ToUpper(digest), "--accept-external"},
		{path, "--sha256", digest, "--accept-external", "--json", "extra"},
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "datasets", "upload"}, args...)...)
		if err == nil || out != "" {
			t.Errorf("accepted %v", args)
		}
	}
	// A local digest mismatch never reaches the network.
	_, err := runGPU(t, "session", machineNoRequest(t), "machines", "datasets", "upload", path, "--sha256", gpuIsolatedBundleSHA, "--accept-external", "--json")
	if err == nil || gpuFailure(err).Code != "digest_mismatch" || strings.Contains(err.Error(), "private-bytes") {
		t.Fatalf("digest mismatch %v", err)
	}
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.bin")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{dir, empty} {
		if _, err := runGPU(t, "session", machineNoRequest(t), "machines", "datasets", "upload", file, "--sha256", digest, "--accept-external"); err == nil {
			t.Errorf("accepted %s", file)
		}
	}
}

func TestGPUMachineDatasetUploadParts(t *testing.T) {
	tail := []byte("tail")
	data := append(make([]byte, api.GPUChunkSize), tail...)
	path := filepath.Join(t.TempDir(), "big.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(data)
	var parts atomic.Int32
	serve := func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/finish") {
			_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":true,"expires_at":"2030-01-01T10:00:00Z"}`, gpuID, digest, len(data), len(data))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/parts/0") || strings.HasSuffix(r.URL.Path, "/parts/1") {
			index := parts.Add(1)
			raw, _ := io.ReadAll(r.Body)
			want, uploaded := data[:api.GPUChunkSize], api.GPUChunkSize
			if index == 2 {
				want, uploaded = tail, len(data)
			}
			if !bytes.Equal(raw, want) {
				t.Errorf("part %d mismatch (%d bytes)", index, len(raw))
			}
			_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":false}`, gpuID, digest, len(data), uploaded)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":0,"complete":false}`, gpuID, digest, len(data))
	}
	out, err := runGPU(t, "session", serve, "machines", "datasets", "upload", path, "--sha256", digest, "--accept-external", "--json")
	if err != nil || parts.Load() != 2 || !strings.Contains(out, `"complete": true`) {
		t.Fatalf("two-part upload %s %v (%d parts)", out, err, parts.Load())
	}
}

func TestGPUMachineDatasetUploadInterrupted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.bin")
	data := []byte("data")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(data)
	_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/parts/0") {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":0,"complete":false}`, gpuID, digest, len(data))
	}, "machines", "datasets", "upload", path, "--sha256", digest, "--accept-external", "--json")
	if err == nil || gpuFailure(err).Code != "upload_interrupted" || !strings.Contains(err.Error(), "same file") {
		t.Fatalf("interrupted upload %v", err)
	}
}

func datasetJSON(complete bool) string {
	uploaded := 0
	expires := ""
	if complete {
		uploaded = api.GPUChunkSize
		expires = `,"expires_at":"2030-01-01T10:00:00Z"`
	}
	return fmt.Sprintf(`{"id":"%s","sha256":"%s","bytes":%d,"uploaded_bytes":%d,"complete":%t%s}`, gpuID, gpuIsolatedBundleSHA, api.GPUChunkSize, uploaded, complete, expires)
}

func TestGPUMachineDatasetListGetRemove(t *testing.T) {
	body := `{"datasets":[` + datasetJSON(true) + `]}`
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "datasets", "ls")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "dataset list", out, gpuID, "8 MiB", "complete", "2030-01-01T10:00:00Z", "--dataset")
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "datasets", "ls", "--json")
	if err != nil || !sameGPUJSON(out, body) {
		t.Fatalf("dataset list JSON %s %v", out, err)
	}
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"datasets":[]}`) }, "machines", "datasets", "ls")
	if err != nil || !strings.Contains(out, "No datasets") {
		t.Fatalf("empty list %s %v", out, err)
	}

	for _, invalid := range []string{
		`{"datasets":[` + strings.Replace(datasetJSON(true), gpuID, "private", 1) + `]}`,
		`{"datasets":[` + strings.Replace(datasetJSON(true), `"uploaded_bytes":8388608`, `"uploaded_bytes":0`, 1) + `]}`,
		`{"datasets":[` + strings.Replace(datasetJSON(true), `"bytes":8388608`, `"bytes":0`, 1) + `]}`,
		`{"datasets":[` + strings.Replace(datasetJSON(true), `"expires_at":"2030-01-01T10:00:00Z"`, `"expires_at":"private"`, 1) + `]}`,
		`{"datasets":[` + strings.Repeat(datasetJSON(true)+",", 50) + datasetJSON(true) + `]}`,
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, invalid) }, "machines", "datasets", "ls", "--json")
		if err == nil || out != "" || strings.Contains(err.Error(), "private") {
			t.Errorf("accepted invalid dataset list %s", out)
		}
	}

	out, err = runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != machineAPI+"/datasets/"+gpuID {
			t.Error("wrong get request")
		}
		_, _ = io.WriteString(w, datasetJSON(true))
	}, "machines", "datasets", "get", gpuID)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "dataset get", out, gpuID, "complete true", gpuIsolatedBundleSHA)
	out, err = runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Replace(datasetJSON(true), gpuID, nextProgram, 1))
	}, "machines", "datasets", "get", gpuID, "--json")
	if err == nil || out != "" {
		t.Error("accepted a different dataset ID")
	}

	for _, ok := range []string{"true", "false"} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "DELETE" || r.URL.Path != machineAPI+"/datasets/"+gpuID {
				t.Error("wrong delete request")
			}
			_, _ = fmt.Fprintf(w, `{"ok":%s}`, ok)
		}, "machines", "datasets", "rm", gpuID)
		if ok == "true" && (err != nil || !strings.Contains(out, "deleted")) {
			t.Fatalf("rm %s %v", out, err)
		}
		if ok == "false" && (err == nil || out != "") {
			t.Fatal("accepted an unconfirmed delete")
		}
	}
}

func logReply(id string, offset int64, data []byte) string {
	digest := isolatedBundleDigest(data)
	return fmt.Sprintf(`{"machine_id":%q,"offset":%d,"data_base64":%q,"sha256":%q,"extra":"private"}`, id, offset, base64.StdEncoding.EncodeToString(data), digest)
}

func TestGPUMachineLogsSnapshot(t *testing.T) {
	data := []byte("line one\n\x1b[31mred\x07\nline three")
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != machineAPI+"/"+gpuID+"/logs" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, logReply(gpuID, 0, data))
	}

	// Without --out the bytes are sanitized before printing.
	out, err := runGPU(t, "session", serve, "machines", "logs", gpuID)
	if err != nil || strings.Contains(out, "\x1b[31m") || !strings.Contains(out, "line one\nred\nline three") || strings.Contains(out, "private") {
		t.Fatalf("sanitized stdout %q %v", out, err)
	}

	// --out saves the raw verified bytes and never prints them.
	outPath := filepath.Join(t.TempDir(), "logs")
	out, err = runGPU(t, "session", serve, "machines", "logs", gpuID, "--out", outPath)
	if err != nil || strings.Contains(out, "line one") {
		t.Fatalf("out %q %v", out, err)
	}
	wantAll(t, "logs", out, gpuID, "verified log bytes")
	saved, err := os.ReadFile(outPath)
	if err != nil || !bytes.Equal(saved, data) {
		t.Fatalf("saved %d bytes %v", len(saved), err)
	}
	if info, err := os.Stat(outPath); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("permissions %v %v", info, err)
	}

	// --json reports metadata only, with or without --out.
	for _, args := range [][]string{{"--json"}, {"--json", "--out", filepath.Join(t.TempDir(), "logs")}} {
		out, err := runGPU(t, "session", serve, append([]string{"machines", "logs", gpuID}, args...)...)
		if err != nil || strings.Contains(out, "line one") {
			t.Fatalf("metadata %q %v", out, err)
		}
		want := fmt.Sprintf(`{"machine_id":%q,"offset":0,"output_bytes":%d,"skipped_bytes":0,"sha256":%q}`, gpuID, len(data), isolatedBundleDigest(data))
		if !sameGPUJSON(out, want) {
			t.Errorf("metadata %s", out)
		}
	}
}

func TestGPUMachineLogsInvalid(t *testing.T) {
	good := logReply(gpuID, 0, nil)
	large := make([]byte, machineLogLimit+1)
	for _, tc := range []struct{ name, reply string }{
		{"missing data", strings.Replace(good, `,"data_base64":""`, "", 1)},
		{"null data", strings.Replace(good, `""`, "null", 1)},
		{"other machine", strings.Replace(good, gpuID, nextProgram, 1)},
		{"invalid machine", strings.Replace(good, gpuID, "private", 1)},
		{"missing offset", strings.Replace(good, `"offset":0,`, "", 1)},
		{"negative", strings.Replace(good, `"offset":0`, `"offset":-1`, 1)},
		{"overflow", fmt.Sprintf(`{"machine_id":%q,"offset":9223372036854775807,"sha256":%q,"data_base64":"YQ=="}`, gpuID, isolatedBundleDigest([]byte("a")))},
		{"excessive offset", strings.Replace(good, `"offset":0`, `"offset":9223372036854775808`, 1)},
		{"fractional", strings.Replace(good, `"offset":0`, `"offset":1.5`, 1)},
		{"short tail at nonzero offset", strings.Replace(good, `"offset":0`, `"offset":1`, 1)},
		{"digest", strings.Replace(good, isolatedBundleDigest(nil), strings.Repeat("0", 64), 1)},
		{"uppercase digest", strings.Replace(good, isolatedBundleDigest(nil), strings.ToUpper(isolatedBundleDigest(nil)), 1)},
		{"invalid base64", strings.Replace(good, `""`, `"private#"`, 1)},
		{"noncanonical", strings.Replace(good, `""`, `"\n"`, 1)},
		{"too large", logReply(gpuID, 0, large)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, "machines", "logs", gpuID, "--out", filepath.Join(dir, "logs"))
			if err == nil || gpuFailure(err).Code != "invalid_response" || out != "" || strings.Contains(err.Error(), "private") {
				t.Fatalf("%s %v", out, err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
				t.Fatalf("files %v %v", files, err)
			}
		})
	}
	// Empty snapshots are valid.
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, logReply(gpuID, 0, nil))
	}, "machines", "logs", gpuID)
	if err != nil || strings.TrimSpace(out) != "" {
		t.Fatalf("empty snapshot %q %v", out, err)
	}
}

func TestGPUMachineLogsLocalChecks(t *testing.T) {
	existing := filepath.Join(t.TempDir(), "logs")
	if err := os.WriteFile(existing, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{gpuID, "--interval", "1"},
		{gpuID, "--interval", "0"},
		{gpuID, "--out", existing},
		{"invalid"},
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "logs"}, args...)...)
		if err == nil || out != "" {
			t.Errorf("accepted %v", args)
		}
	}
	if data, err := os.ReadFile(existing); err != nil || string(data) != "keep" {
		t.Fatal("overwrote the destination")
	}
}

func TestGPUMachineLogDelta(t *testing.T) {
	for _, tc := range []struct {
		name    string
		next    int64
		started bool
		offset  int64
		data    string
		skipped int64
		want    string
		wantEnd int64
	}{
		{"first snapshot", 0, false, 0, "abc", 0, "abc", 3},
		{"first snapshot after wrap", 0, false, 5, "abc", 5, "abc", 8},
		{"appended", 3, true, 0, "abcdef", 0, "def", 6},
		{"gap", 6, true, 10, "abcdefghij", 4, "abcdefghij", 20},
		{"overlap after wrap", 20, true, 12, "cdefghijkl", 0, "kl", 22},
		{"nothing new", 22, true, 12, "cdefghij", 0, "", 22},
		{"empty", 22, true, 22, "", 0, "", 22},
	} {
		next, started := tc.next, tc.started
		skipped, data := machineLogDelta(&next, &started, tc.offset, []byte(tc.data))
		if skipped != tc.skipped || string(data) != tc.want || next != tc.wantEnd {
			t.Errorf("%s: skipped %d data %q next %d", tc.name, skipped, data, next)
		}
	}
}

func TestGPUMachineLogsFollow(t *testing.T) {
	full := func() machineLogChunk {
		data := []byte("abcdefghij")
		return machineLogChunk{Offset: 0, Data: data, SHA256: isolatedBundleDigest(data)}
	}
	for _, tc := range []struct {
		name   string
		poll   func(int) (machineLogChunk, error)
		want   string
		skips  []int64
		stopOK bool
	}{
		{"appended", func(i int) (machineLogChunk, error) {
			if i == 1 {
				return machineLogChunk{Offset: 0, Data: []byte("abc")}, nil
			}
			return full(), nil
		}, "abcdefghij", nil, false},
		{"wrap", func(i int) (machineLogChunk, error) {
			switch i {
			case 1:
				return machineLogChunk{Offset: 0, Data: []byte("abcdefghij")}, nil
			case 2:
				return machineLogChunk{Offset: 4, Data: []byte("efghijklmn")}, nil
			}
			return machineLogChunk{}, nil
		}, "abcdefghijklmn", nil, false},
		{"gap", func(i int) (machineLogChunk, error) {
			if i == 1 {
				return machineLogChunk{Offset: 0, Data: []byte("abc")}, nil
			}
			return machineLogChunk{Offset: 10, Data: []byte("abcdefghij")}, nil
		}, "abcabcdefghij", []int64{7}, false},
		{"not ready", func(i int) (machineLogChunk, error) {
			if i == 1 {
				return machineLogChunk{Offset: 0, Data: []byte("abc")}, nil
			}
			return machineLogChunk{}, gpuProblem("machine_not_ready", "done", nil)
		}, "abc", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			calls := 0
			var out bytes.Buffer
			var skips []int64
			err := followMachineLogs(ctx, machineLogFollow{
				Interval: time.Millisecond,
				Poll: func(context.Context) (machineLogChunk, error) {
					calls++
					if calls > 2 && !tc.stopOK {
						cancel()
					}
					return tc.poll(calls)
				},
				Status:  func(context.Context) (string, error) { return "stopped", nil },
				Waiting: func(string) {},
				Emit: func(chunk machineLogChunk) error {
					if chunk.Skipped > 0 {
						skips = append(skips, chunk.Skipped)
					}
					_, _ = out.Write(chunk.Data)
					return nil
				},
			})
			if tc.stopOK {
				if !errors.Is(err, errMachineLogsDone) {
					t.Fatalf("expected a clean stop: %v", err)
				}
			} else if err != nil && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if out.String() != tc.want || fmt.Sprint(skips) != fmt.Sprint(tc.skips) {
				t.Fatalf("wrote %q skips %v", out.String(), skips)
			}
		})
	}
}

func TestGPUMachineLogsFollowCommand(t *testing.T) {
	for _, jsonMode := range []bool{false, true} {
		var calls, reads atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" {
				t.Error("follow must only read")
			}
			switch r.URL.Path {
			case machineAPI + "/" + gpuID + "/logs":
				if calls.Add(1) == 1 {
					_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("one\n\x1b[31mtwo\n")))
					return
				}
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"machine_not_ready"}`)
			case machineAPI + "/" + gpuID:
				reads.Add(1)
				_, _ = io.WriteString(w, strings.Replace(machineJSON, `"status":"ready"`, `"status":"stopped"`, 1))
			default:
				t.Errorf("unexpected read %s", r.URL.Path)
			}
		}))
		defer server.Close()
		var out bytes.Buffer
		a := &app{session: &session.Session{Token: "session"}, client: api.New("session", api.WithBaseURL(server.URL)), p: &Printer{out: &out, errOut: &out, width: 100, asJSON: jsonMode}}
		cmd := gpuCommands(func() *app { return a }).machines()
		cmd.SetArgs([]string{"logs", gpuID, "--follow", "--interval", "2"})
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		err := cmd.ExecuteContext(t.Context())
		if err != nil || calls.Load() != 2 || reads.Load() != 1 {
			t.Fatalf("follow %q %v (%d calls, %d status reads)", out.String(), err, calls.Load(), reads.Load())
		}
		if jsonMode {
			if !strings.Contains(out.String(), `"output_bytes": 13`) {
				t.Errorf("follow metadata %s", out.String())
			}
			continue
		}
		if !strings.Contains(out.String(), "one\ntwo\n") || !strings.Contains(out.String(), "no longer ready") {
			t.Errorf("follow output %q", out.String())
		}
	}
}

func TestGPUMachineLogsFollowInterrupted(t *testing.T) {
	// A read failure that is not machine_not_ready ends the follow with an error.
	var calls atomic.Int32
	_, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, logReply(gpuID, 0, []byte("one\n")))
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not_found"}`)
	}, "machines", "logs", gpuID, "--follow", "--interval", "2")
	if err == nil || calls.Load() != 2 {
		t.Fatalf("follow error %v (%d calls)", err, calls.Load())
	}
}

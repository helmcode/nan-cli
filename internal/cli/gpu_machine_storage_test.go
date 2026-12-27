package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

const largeProfileJSON = `{"storage":"large-v1","runtimes":["pytorch-v1","blender-4.5-v1","unreal-linux-v1"],"project_bytes":4294967296,"output_bytes":4294967296,"checkpoint_bytes":1073741824,"scratch_bytes":17179869184,"checkpoint_total_bytes":17179869184,"collection_seconds":6516}`

const mediumProfileJSON = `{"storage":"medium-v1","runtimes":["pytorch-v1","blender-4.5-v1","unreal-linux-v1"],"project_bytes":4294967296,"output_bytes":1073741824,"checkpoint_bytes":268435456,"scratch_bytes":17179869184,"checkpoint_total_bytes":4294967296,"collection_seconds":1908}`

var largeCapsJSON = `{"medium_storage":` + mediumProfileJSON + `,"large_storage":` + largeProfileJSON + `,"runtimes":["pytorch-v1","blender-4.5-v1"],` + machineCapsJSON[1:]

func TestGPUMachineLargeCapabilities(t *testing.T) {
	for _, tc := range []struct{ from, to string }{
		{"4294967296", "4294967297"},
		{"1073741824", "1073741825"},
		{"17179869184", "42"},
		{"6516", "1"},
		{"6516", "7000"},
		{"unreal-linux-v1", "other"},
		{"unreal-linux-v1", "pytorch-v1"},
		{`["pytorch-v1","blender-4.5-v1","unreal-linux-v1"]`, `[]`},
	} {
		body := strings.Replace(largeCapsJSON, largeProfileJSON, strings.Replace(largeProfileJSON, tc.from, tc.to, 1), 1)
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }, "machines", "capabilities", "--json")
		if err == nil || out != "" {
			t.Errorf("accepted %s to %s: %s", tc.from, tc.to, out)
		}
	}
	serve := func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, largeCapsJSON) }
	out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
	if err != nil || !sameGPUJSON(out, largeCapsJSON) {
		t.Fatalf("capabilities %s %v", out, err)
	}
	out, err = runGPU(t, "session", serve, "machines", "capabilities")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "large capabilities", out, "--storage large-v1", "4 GiB", "1 GiB", "16 GiB", "unreal-linux-v1")
}

func TestGPUMachineLargeQuote(t *testing.T) {
	largeQuote := strings.Replace(machineQuoteJSON, `"collection_seconds":600`, `"storage":"large-v1","collection_seconds":6516`, 1)
	for _, runtime := range []string{"pytorch-v1", "blender-4.5-v1", "unreal-linux-v1"} {
		t.Run(runtime, func(t *testing.T) {
			var calls atomic.Int32
			quote := strings.Replace(largeQuote, "pytorch-v1", runtime, 1)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					if r.Method != "GET" || r.URL.Path != machineAPI+"/capabilities" {
						t.Error("expected preflight")
					}
					_, _ = io.WriteString(w, largeCapsJSON)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				want := `{"project_id":"` + gpuID + `","minutes":120,"storage":"large-v1"`
				if runtime != "pytorch-v1" {
					want += `,"runtime":"` + runtime + `"`
				}
				if r.Method != "POST" || r.URL.Path != machineAPI+"/quote" || !sameGPUJSON(string(raw), want+"}") {
					t.Errorf("quote %s %s", r.URL.Path, raw)
				}
				_, _ = io.WriteString(w, quote)
			}, "machines", "quote", gpuID, "--minutes", "120", "--runtime", runtime, "--storage", "large-v1", "--json")
			if err != nil || calls.Load() != 2 || !sameGPUJSON(out, quote) {
				t.Fatalf("large quote %s %v", out, err)
			}
		})
	}
	for _, args := range [][]string{{"--runtime", "unreal-linux-v1"}, {"--storage", "future"}, {"--storage="}} {
		if _, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "quote", gpuID, "--minutes", "120"}, args...)...); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	for _, caps := range []string{machineCapsJSON, strings.ReplaceAll(largeCapsJSON, `,"unreal-linux-v1"`, ""), strings.Replace(largeCapsJSON, "true", "false", 1)} {
		_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != machineAPI+"/capabilities" {
				t.Error("unavailable large quote requested")
			}
			_, _ = io.WriteString(w, caps)
		}, "machines", "quote", gpuID, "--minutes", "120", "--runtime", "unreal-linux-v1", "--storage", "large-v1")
		if err == nil {
			t.Error("accepted unavailable runtime")
		}
	}
	for _, resp := range []string{machineQuoteJSON, strings.Replace(largeQuote, "6516", "780", 1), strings.Replace(largeQuote, "large-v1", "large-v2", 1)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == machineAPI+"/capabilities" {
				_, _ = io.WriteString(w, largeCapsJSON)
				return
			}
			_, _ = io.WriteString(w, resp)
		}, "machines", "quote", gpuID, "--minutes", "120", "--storage", "large-v1", "--json")
		if err == nil || out != "" {
			t.Errorf("accepted changed terms: %s", out)
		}
	}
}

func TestGPUMachineLargeReceipts(t *testing.T) {
	file := `{"id":"` + gpuID + `","sha256":"` + gpuIsolatedBundleSHA + `","expires_at":"2030-01-01T10:00:00Z","bytes":%d}`
	body := strings.Replace(machineJSON, "ready", "stopped", 1)
	body = `{"storage":"large-v1","output":` + fmt.Sprintf(file, int64(4)<<30) + `,"checkpoint":` + fmt.Sprintf(file, 1<<30) + "," + body[1:]
	for _, op := range []string{"list", "get", "wait"} {
		args := []string{"machines", op, "--json"}
		if op == "wait" {
			args = append(args, "--timeout", "1s")
		}
		resp := body
		if op == "list" {
			resp = `{"machines":[` + body + `]}`
		} else {
			args = append(args, gpuID)
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, resp) }, args...)
		if err != nil || !sameGPUJSON(out, resp) {
			t.Errorf("%s: %s %v", op, out, err)
		}
	}
	for _, invalid := range []string{strings.Replace(body, "large-v1", "", 1), strings.Replace(body, "large-v1", "other", 1), strings.Replace(body, "4294967296", "4294967297", 1), strings.Replace(body, "1073741824", "1073741825", 1)} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, invalid) }, "machines", "get", gpuID, "--json")
		if err == nil || out != "" {
			t.Errorf("accepted invalid receipt %s", out)
		}
	}
}

func TestGPUMachineLargePackAndUpload(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "main.py")
	if err := os.WriteFile(main, []byte("pass"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "project.tar")
	out, err := runGPU(t, "", machineNoRequest(t), "machines", "pack", dir, "--out", archive, "--storage", "large-v1", "--json")
	if err != nil || !strings.Contains(out, "main.py") {
		t.Fatalf("large pack: %s %v", out, err)
	}
	if err := os.Truncate(main, 4<<30); err != nil {
		t.Fatal(err)
	}
	for _, storage := range []string{"large-v1", "unknown", ""} {
		_, err := runGPU(t, "", machineNoRequest(t), "machines", "pack", dir, "--out", archive+".big", "--storage", storage)
		if err == nil {
			t.Error("archive plus headers exceeds limit")
		}
	}
	if err := os.Truncate(archive, 1<<30); err != nil {
		t.Fatal(err)
	}
	_, err = runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != machineAPI+"/capabilities" {
			t.Error("uploaded despite no capability")
		}
		_, _ = io.WriteString(w, machineCapsJSON)
	}, "machines", "upload", archive, "--sha256", gpuIsolatedBundleSHA, "--accept-external")
	if err == nil || !strings.Contains(err.Error(), "large-v1") {
		t.Errorf("missing capability: %v", err)
	}
}

func TestGPUMachineLargeResumeOffset(t *testing.T) {
	// Seek to the last of 512 parts without allocating or transferring 4 GiB.
	const offset = int64(511) * api.GPUChunkSize
	const tail = "last part"
	const size = offset + int64(len(tail))
	f, err := os.CreateTemp(t.TempDir(), "project")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err = f.WriteAt([]byte(tail), offset); err != nil {
		t.Fatal(err)
	}
	path := machineAPI + "/projects/" + gpuID
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := machineProject{ID: gpuID, SHA256: gpuIsolatedBundleSHA, Bytes: size, Uploaded: offset}
		if r.Header.Get("X-NaN-Machine-Storage") != "1" {
			t.Error("missing capability negotiation")
		}
		switch calls.Add(1) {
		case 1:
			if r.Method != "GET" || r.URL.Path != path {
				t.Error("wrong resume request")
			}
		case 2, 3:
			raw, _ := io.ReadAll(r.Body)
			if r.Method != "PUT" || r.URL.Path != path+"/parts/511" || string(raw) != tail {
				t.Errorf("bad part %s (%d bytes)", r.URL.Path, len(raw))
			}
			if calls.Load() == 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			p.Uploaded = size
		case 4:
			if r.Method != "POST" || r.URL.Path != path+"/finish" {
				t.Error("missing finish")
			}
			p.Uploaded = size
			p.Complete = true
		default:
			t.Error("unexpected request")
		}
		_ = json.NewEncoder(w).Encode(p)
	}))
	defer server.Close()
	a := &app{client: api.New("session", api.WithBaseURL(server.URL))}
	p, err := uploadMachine(t.Context(), a, f, size, gpuIsolatedBundleSHA, gpuID)
	if err != nil || !p.Complete || calls.Load() != 4 {
		t.Fatalf("resume: %+v %v", p, err)
	}
}

func TestGPUMachineMediumStorage(t *testing.T) {
	// Unknown profiles must not hide a supported profile or break default uploads.
	body := strings.Replace(largeCapsJSON, "large-v1", "future-v9", 1)
	body = strings.Replace(body, "1908", "1910", 1)
	body = strings.Replace(body, "4294967296", "3221225472", 1)
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-NaN-Machine-Storage") != "1" {
			t.Error("missing storage support header")
		}
		switch r.URL.Path {
		case machineAPI + "/capabilities":
			_, _ = io.WriteString(w, body)
		case machineAPI + "/quote":
			raw, _ := io.ReadAll(r.Body)
			if !sameGPUJSON(string(raw), `{"project_id":"`+gpuID+`","runtime":"unreal-linux-v1","storage":"medium-v1","minutes":120}`) {
				t.Errorf("request %s", raw)
			}
			_, _ = io.WriteString(w, strings.NewReplacer("pytorch-v1", "unreal-linux-v1", `"collection_seconds":600`, `"storage":"medium-v1","collection_seconds":1910`).Replace(machineQuoteJSON))
		default:
			t.Errorf("wrong path %s", r.URL.Path)
		}
	}
	out, err := runGPU(t, "session", serve, "machines", "capabilities", "--json")
	if err != nil || strings.Contains(out, "future") || !strings.Contains(out, "medium-v1") {
		t.Fatalf("capabilities %s %v", out, err)
	}
	out, err = runGPU(t, "session", serve, "machines", "quote", gpuID, "--minutes", "120", "--runtime", "unreal-linux-v1", "--storage", "medium-v1", "--json")
	if err != nil || !strings.Contains(out, "1910") {
		t.Fatalf("quote %s %v", out, err)
	}
	m := machineRun{}
	if err := json.Unmarshal([]byte(machineJSON), &m); err != nil {
		t.Fatal(err)
	}
	m.Storage = "medium-v1"
	m.Output = &machineFile{ID: gpuID, SHA256: gpuIsolatedBundleSHA, ExpiresAt: "2030-01-01T10:00:00Z", Bytes: 1 << 30}
	m.Checkpoint = &machineFile{ID: gpuID, SHA256: gpuIsolatedBundleSHA, ExpiresAt: "2030-01-01T10:00:00Z", Bytes: 256 << 20}
	if !m.valid() {
		t.Fatal("valid medium receipt rejected")
	}
	m.Checkpoint.Bytes++
	if m.valid() {
		t.Fatal("oversized checkpoint")
	}
	m.Checkpoint.Bytes--
	m.Output.Bytes++
	if m.valid() {
		t.Fatal("oversized output")
	}
}

func TestGPUMachineBinarySecretMarker(t *testing.T) {
	if machineHasSecret([]byte("binary\x00ngpu_\x00abc")) {
		t.Fatal("rejected binary marker")
	}
	for _, raw := range []string{"abcngpu_" + strings.Repeat("a", 64), "\x00NGPU_" + strings.Repeat("b", 64), "\x00ngpu_\x00 hf_" + strings.Repeat("c", 32)} {
		if !machineHasSecret([]byte(raw)) {
			t.Error("missed credential")
		}
	}
}

func TestGPUMachineLargeUploadQuotaMessage(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	_, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == machineAPI+"/capabilities" {
			_, _ = io.WriteString(w, largeCapsJSON)
			return
		}
		if r.URL.Path != machineAPI+"/projects" || r.Method != "POST" {
			t.Errorf("unexpected request %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"job_storage_unavailable"}`)
	}, "machines", "upload", archive, "--sha256", isolatedBundleDigest(raw), "--accept-external")
	if err == nil {
		t.Fatal("expected storage rejection")
	}
	wantAll(t, "storage limit", err.Error(), "three", "512 MiB", "--resume")
}

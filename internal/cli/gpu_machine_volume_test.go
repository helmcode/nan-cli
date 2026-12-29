package cli

import (
	"bytes"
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

	"github.com/helmcode/nan-cli/internal/api"
)

const (
	volumeAPI    = machineAPI + "/volumes"
	volumeIDPath = volumeAPI + "/" + gpuID
)

var volumeCapsJSON = strings.TrimSuffix(machineCapsJSON, "}") + `,"volume_storage":{"snapshot_bytes":68719476736,"total_bytes":107374182400,"part_bytes":8388608,"retention_days":30}}`

func volumeReply(data []byte, n int, complete bool) string {
	return fmt.Sprintf(`{"id":%q,"name":"Data_1","sha256":%q,"bytes":%d,"uploaded_bytes":%d,"complete":%t,"expires_at":"2030-01-01T10:00:00Z"}`, gpuID, isolatedBundleDigest(data), len(data), n, complete)
}

func TestGPUVolumeMetadata(t *testing.T) {
	response := volumeReply([]byte("row"), 3, true)
	for _, tc := range []struct{ command, path, method, reply, want string }{
		{"capabilities", machineAPI + "/capabilities", "GET", volumeCapsJSON, "volume_storage"},
		{"volume get " + gpuID, volumeIDPath, "GET", response, gpuID},
		{"volume list", volumeAPI, "GET", `{"volumes":[` + response + `]}`, "Data_1"},
		{"volume delete " + gpuID + " --confirm " + gpuID, volumeIDPath, "DELETE", strings.Replace(response, "2030", "2020", 1), gpuID},
	} {
		t.Run(tc.command, func(t *testing.T) {
			var calls atomic.Int32
			got, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) != 1 || r.URL.Path != tc.path || r.Method != tc.method || r.Header.Get("Authorization") != "Bearer session" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				_, _ = io.WriteString(w, tc.reply)
			}, append([]string{"machines"}, strings.Fields(tc.command+" --json")...)...)
			if err != nil || calls.Load() != 1 || !strings.Contains(got, tc.want) {
				t.Fatalf("got %q, err %v", got, err)
			}
		})
	}
}

func TestGPUVolumeRejectMetadata(t *testing.T) {
	v := volumeReply([]byte("row"), 3, true)
	for _, bad := range []string{
		strings.Replace(v, "Data_1", "../path", 1),
		strings.Replace(v, "Data_1", "data\x1b", 1),
		strings.Replace(v, gpuID, "00000000-0000-0000-0000-000000000000", 1),
		strings.Replace(v, `"complete":true,`, "", 1),
		strings.Replace(v, `"uploaded_bytes":3`, `"uploaded_bytes":2`, 1),
		strings.Replace(v, "2030-01-01T10:00:00Z", "oops", 1),
		strings.Replace(v, `"bytes":3`, `"bytes":68719476737`, 1),
		strings.Replace(v, isolatedBundleDigest([]byte("row")), "bad digest", 1),
		v + "," + v,
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{"volumes":[`+bad+`]}`) }, "machines", "volume", "list", "--json")
		if err == nil || out != "" {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestGPUVolumeValidation(t *testing.T) {
	for _, cmd := range []string{
		"delete " + gpuID,
		"delete " + gpuID + " --confirm aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
		"delete ../foo --confirm ../foo",
		"get ../foo",
		"pull " + gpuID,
		"push FILE --name ../bad --sha256 " + gpuIsolatedBundleSHA + " --accept-external",
		"push FILE --name data --sha256 " + gpuIsolatedBundleSHA,
		"push FILE --name data --accept-external",
		"push FILE --name data --sha256 " + gpuIsolatedBundleSHA + " --accept-external --resume ../foo",
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "volume"}, strings.Fields(cmd+" --json")...)...)
		if err == nil || out != "" {
			t.Errorf("accepted %s", cmd)
		}
	}
}

func TestGPUVolumePush(t *testing.T) {
	data := append(bytes.Repeat([]byte{27}, api.GPUChunkSize), []byte("private last part")...)
	path := filepath.Join(t.TempDir(), "private.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(data)
	args := []string{"machines", "volume", "push", path, "--name", "Data_1", "--sha256", digest, "--accept-external", "--json"}
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		seq := calls.Add(1)
		route := r.Method + " " + r.URL.Path
		var reply string
		switch seq {
		case 1, 5, 9:
			if route != "GET "+machineAPI+"/capabilities" {
				t.Errorf("caps: %s", route)
			}
			reply = volumeCapsJSON
		case 2:
			body, _ := io.ReadAll(r.Body)
			if route != "POST "+volumeAPI || !sameGPUJSON(string(body), fmt.Sprintf(`{"name":"Data_1","sha256":%q,"bytes":%d,"accept_external":true}`, digest, len(data))) {
				t.Error("wrong create request")
			}
			reply = volumeReply(data, 0, false)
		case 3, 4, 7:
			body, _ := io.ReadAll(r.Body)
			part := 0
			if seq != 3 {
				part = 1
			}
			end := min((part+1)*api.GPUChunkSize, len(data))
			if route != fmt.Sprintf("PUT %s/parts/%d", volumeIDPath, part) || !bytes.Equal(body, data[part*api.GPUChunkSize:end]) || r.Header.Get("Content-Type") != "application/octet-stream" {
				t.Error("incorrect part")
			}
			if seq == 4 {
				w.WriteHeader(401)
				return
			}
			reply = volumeReply(data, end, false)
		case 6:
			if route != "GET "+volumeIDPath {
				t.Error(route)
			}
			reply = volumeReply(data, api.GPUChunkSize, false)
		case 8, 10:
			if seq == 8 && route != "POST "+volumeIDPath+"/finish" || seq == 10 && route != "POST "+volumeAPI {
				t.Error(route)
			}
			reply = volumeReply(data, len(data), true)
		default:
			t.Errorf("unexpected %s", route)
		}
		_, _ = io.WriteString(w, reply)
	}
	out, err := runGPU(t, "session", handler, args...)
	if err == nil || out != "" || !strings.Contains(gpuFailure(err).Message, "--resume "+gpuID) {
		t.Fatalf("lost recovery information: %q, %v", out, err)
	}
	for _, a := range [][]string{append(args, "--resume", gpuID), args} {
		out, err = runGPU(t, "session", handler, a...)
		if err != nil || !strings.Contains(out, digest) || strings.Contains(out, "private") {
			t.Fatalf("got %s, error %v", out, err)
		}
	}
	if calls.Load() != 10 {
		t.Fatal(calls.Load())
	}
}

func TestGPUVolumePreflightAndChangedFile(t *testing.T) {
	data := []byte("reviewed")
	for _, scenario := range []string{"absent", "bad profile", "no access", "bad hash", "changed", "resume mismatch", "link", "empty"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "private")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			digest := isolatedBundleDigest(data)
			if scenario == "bad hash" {
				digest = gpuIsolatedBundleSHA
			}
			if scenario == "link" {
				if err := os.Symlink(path, path+"-link"); err != nil {
					t.Fatal(err)
				}
				path += "-link"
			}
			if scenario == "empty" {
				if err := os.Truncate(path, 0); err != nil {
					t.Fatal(err)
				}
			}
			handler := func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == machineAPI+"/capabilities":
					caps := volumeCapsJSON
					switch scenario {
					case "absent":
						caps = machineCapsJSON
					case "bad profile":
						caps = strings.Replace(caps, "68719476736", "68719476737", 1)
					case "no access":
						caps = strings.Replace(caps, "true", "false", 1)
					}
					_, _ = io.WriteString(w, caps)
				case r.URL.Path == volumeAPI && scenario == "changed":
					if err := os.WriteFile(path, bytes.Repeat([]byte("X"), len(data)), 0o600); err != nil {
						t.Error(err)
					}
					_, _ = io.WriteString(w, volumeReply(data, 0, false))
				case r.URL.Path == volumeIDPath && scenario == "resume mismatch":
					_, _ = io.WriteString(w, strings.Replace(volumeReply(data, 0, false), "Data_1", "Other", 1))
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
			}
			args := []string{"machines", "volume", "push", path, "--name", "Data_1", "--sha256", digest, "--accept-external", "--json"}
			if scenario == "resume mismatch" {
				args = append(args, "--resume", gpuID)
			}
			if out, err := runGPU(t, "session", handler, args...); err == nil || out != "" {
				t.Fatal("unexpected success")
			}
		})
	}
}

func TestGPUVolumePullRecovery(t *testing.T) {
	data := append(bytes.Repeat([]byte{27}, api.GPUChunkSize), []byte("private last part")...)
	path := filepath.Join(t.TempDir(), "out")
	args := []string{"machines", "volume", "pull", gpuID, "--out", path, "--resume", "--json"}
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected mutation")
		}
		switch n := calls.Add(1); n {
		case 1, 4:
			if r.URL.Path != volumeIDPath {
				t.Error(r.URL.Path)
			}
			_, _ = io.WriteString(w, volumeReply(data, len(data), true))
		case 2:
			if r.URL.Path != volumeIDPath+"/parts/0" {
				t.Error(r.URL.Path)
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(data[:api.GPUChunkSize])
		case 3, 5, 6:
			if r.URL.Path != volumeIDPath+"/parts/1" {
				t.Error(r.URL.Path)
			}
			if n == 3 {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			if n == 5 {
				_, _ = w.Write([]byte("bad"))
				return
			}
			_, _ = w.Write(data[api.GPUChunkSize:])
		default:
			t.Error("too many attempts")
		}
	}
	if out, err := runGPU(t, "session", handler, args...); err == nil || out != "" || !strings.Contains(gpuFailure(err).Message, "--resume") {
		t.Fatalf("%v %s", err, out)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Error("published partial file")
	}
	out, err := runGPU(t, "session", handler, args...)
	if err != nil || calls.Load() != 6 || strings.Contains(out, "private") || !strings.Contains(out, gpuID) {
		t.Fatalf("bad recovery %q %v", out, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, data) {
		t.Error("wrong bytes")
	}
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() || runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 {
		t.Fatal("download is not private")
	}
}

func TestGPUVolumePullSafety(t *testing.T) {
	for _, scenario := range []string{"exists", "partial link", "partial wrong size", "incomplete", "bad digest", "overrun", "nonbinary", "race"} {
		t.Run(scenario, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out")
			partial := path + "." + gpuID + ".part-0"
			if scenario == "exists" || scenario == "partial wrong size" {
				p := path
				if scenario == "partial wrong size" {
					p = partial
				}
				if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "partial link" {
				if err := os.Symlink(path, partial); err != nil {
					t.Fatal(err)
				}
			}
			handler := func(w http.ResponseWriter, r *http.Request) {
				if scenario == "exists" {
					t.Error("unexpected request")
				}
				if r.URL.Path == volumeIDPath {
					_, _ = io.WriteString(w, volumeReply([]byte("hello"), 5, scenario != "incomplete"))
					return
				}
				if r.URL.Path != volumeIDPath+"/parts/0" {
					t.Error(r.URL.Path)
				}
				if scenario != "nonbinary" {
					w.Header().Set("Content-Type", "application/octet-stream")
				}
				switch scenario {
				case "bad digest":
					_, _ = io.WriteString(w, "wrong")
				case "overrun":
					_, _ = io.WriteString(w, "longer")
				case "race", "nonbinary":
					if scenario == "race" {
						if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
							t.Error(err)
						}
					}
					_, _ = io.WriteString(w, "hello")
				default:
					t.Error("unexpected download")
				}
			}
			if out, err := runGPU(t, "session", handler, "machines", "volume", "pull", gpuID, "--out", path, "--resume", "--json"); err == nil || out != "" {
				t.Errorf("%v %q", err, out)
			}
			if scenario == "race" || scenario == "exists" {
				got, _ := os.ReadFile(path)
				if string(got) != "keep" {
					t.Error("replaced existing destination")
				}
			} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Error("published bad result")
			}
		})
	}
}

func TestGPUVolumeStage(t *testing.T) {
	const project = "8c20d5b9-4add-4716-834b-eaab7f39a908"
	const n = api.GPUChunkSize + 2048
	volume := volumeReply(make([]byte, n), n, true)
	digest := isolatedBundleDigest(make([]byte, n))
	receipt := func(offset int, complete bool) string {
		return fmt.Sprintf(`{"id":%q,"bytes":%d,"sha256":%q,"uploaded_bytes":%d,"complete":%t}`, project, n, digest, offset, complete)
	}
	args := []string{"machines", "volume", "stage", gpuID, "--sha256", digest, "--accept-external", "--json"}
	var calls atomic.Int32
	serve := func(w http.ResponseWriter, r *http.Request) {
		seq := calls.Add(1)
		route := r.Method + " " + r.URL.Path
		var reply string
		switch seq {
		case 1, 6:
			if route != "GET "+machineAPI+"/capabilities" {
				t.Error(route)
			}
			reply = volumeCapsJSON
		case 2, 7:
			if route != "GET "+volumeIDPath {
				t.Error(route)
			}
			reply = volume
		case 3:
			b, _ := io.ReadAll(r.Body)
			if route != "POST "+machineAPI+"/projects" || !sameGPUJSON(string(b), fmt.Sprintf(`{"bytes":%d,"sha256":%q,"accept_external":true}`, n, digest)) {
				t.Errorf("wrong creation %s", route)
			}
			reply = receipt(0, false)
		case 4, 5, 9:
			part := "1"
			offset := n
			if seq == 4 {
				part = "0"
				offset = api.GPUChunkSize
			}
			b, _ := io.ReadAll(r.Body)
			if route != "PUT "+volumeIDPath+"/projects/"+project+"/parts/"+part || len(b) != 0 {
				t.Errorf("wrong stage %s", route)
			}
			if seq == 5 {
				w.WriteHeader(401)
				return
			}
			reply = receipt(offset, false)
		case 8:
			if route != "GET "+machineAPI+"/projects/"+project {
				t.Error(route)
			}
			reply = receipt(api.GPUChunkSize, false)
		case 10:
			if route != "POST "+machineAPI+"/projects/"+project+"/finish" {
				t.Error(route)
			}
			reply = receipt(n, true)
		default:
			t.Errorf("unexpected request %s", route)
		}
		_, _ = io.WriteString(w, reply)
	}
	out, err := runGPU(t, "session", serve, args...)
	if err == nil || out != "" || gpuFailure(err).ProjectID != project || !strings.Contains(gpuFailure(err).Message, "--resume "+project) || !strings.Contains(gpuFailure(err).Message, "volume stage") || !strings.Contains(err.Error(), "volume stage") {
		t.Fatalf("missing project ID: %v %q", err, out)
	}
	out, err = runGPU(t, "session", serve, append(args, "--resume", project)...)
	if err != nil || calls.Load() != 10 || !sameGPUJSON(out, receipt(n, true)) {
		t.Fatalf("%v %q", err, out)
	}
}

func TestGPUVolumeStageGuards(t *testing.T) {
	for _, scenario := range []string{"no consent", "no hash", "invalid resume", "missing profile", "incomplete", "bad digest", "non-tar size", "profile limit", "oversize", "wrong project", "wrong offset", "bad ack", "bad finish"} {
		t.Run(scenario, func(t *testing.T) {
			data := make([]byte, 2048)
			digest := isolatedBundleDigest(data)
			args := []string{"machines", "volume", "stage", gpuID, "--json"}
			if scenario != "no consent" {
				args = append(args, "--accept-external")
			}
			if scenario != "no hash" {
				args = append(args, "--sha256", digest)
			}
			if scenario == "invalid resume" {
				args = append(args, "--resume", "../bad")
			}
			handler := func(w http.ResponseWriter, r *http.Request) {
				if scenario == "no consent" || scenario == "no hash" || scenario == "invalid resume" {
					t.Error("expected no calls")
				}
				v := volumeReply(data, len(data), true)
				switch r.Method + " " + r.URL.Path {
				case "GET " + machineAPI + "/capabilities":
					caps := volumeCapsJSON
					if scenario == "missing profile" {
						caps = machineCapsJSON
					}
					if scenario == "oversize" {
						caps = strings.Replace(volumeCapsJSON, "{", `{"large_storage":`+largeProfileJSON+",", 1)
					}
					_, _ = io.WriteString(w, caps)
				case "GET " + volumeIDPath:
					switch scenario {
					case "missing profile":
						t.Error("should stop at capability check")
					case "incomplete":
						v = volumeReply(data, 0, false)
					case "bad digest":
						v = strings.Replace(v, digest, gpuIsolatedBundleSHA, 1)
					case "non-tar size":
						v = strings.ReplaceAll(v, "2048", "2049")
					case "profile limit":
						v = strings.ReplaceAll(v, "2048", "536871424")
					case "oversize":
						v = strings.ReplaceAll(v, "2048", "4294967808")
					}
					_, _ = io.WriteString(w, v)
				case "POST " + machineAPI + "/projects":
					switch scenario {
					case "wrong project":
						v = strings.Replace(v, digest, gpuIsolatedBundleSHA, 1)
					case "wrong offset":
						v = strings.ReplaceAll(v, "2048", "4096")
					case "bad ack", "bad finish":
						v = volumeReply(data, 0, false)
					default:
						t.Error("unapproved project")
					}
					_, _ = io.WriteString(w, v)
				case "PUT " + volumeIDPath + "/projects/" + gpuID + "/parts/0":
					switch scenario {
					case "bad ack":
						v = volumeReply(data, 0, false)
					case "bad finish":
						v = volumeReply(data, len(data), false)
					default:
						t.Error("unexpected stage")
					}
					_, _ = io.WriteString(w, v)
				case "POST " + machineAPI + "/projects/" + gpuID + "/finish":
					if scenario != "bad finish" {
						t.Error("unexpected finish")
					}
					_, _ = io.WriteString(w, volumeReply(data, len(data), false))
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
				}
			}
			if out, err := runGPU(t, "session", handler, args...); err == nil || out != "" {
				t.Errorf("accepted %s", scenario)
			}
		})
	}
}

func TestGPUVolumeStageLargeResume(t *testing.T) {
	const project = "5962a701-533f-4216-834b-eaab7f39a908"
	const size int64 = 4 << 30
	const digest = gpuIsolatedBundleSHA
	receipt := func(offset int64, complete bool) string {
		return fmt.Sprintf(`{"id":%q,"bytes":%d,"sha256":%q,"uploaded_bytes":%d,"complete":%t}`, project, size, digest, offset, complete)
	}
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var reply string
		switch r.Method + " " + r.URL.Path {
		case "GET " + machineAPI + "/capabilities":
			reply = strings.Replace(volumeCapsJSON, "{", `{"large_storage":`+largeProfileJSON+",", 1)
		case "GET " + volumeIDPath:
			reply = fmt.Sprintf(`{"id":%q,"name":"Data_1","sha256":%q,"bytes":%d,"uploaded_bytes":%d,"complete":true,"expires_at":"2030-01-01T10:00:00Z"}`, gpuID, digest, size, size)
		case "GET " + machineAPI + "/projects/" + project:
			reply = receipt(size-api.GPUChunkSize, false)
		case "PUT " + volumeIDPath + "/projects/" + project + "/parts/511":
			reply = receipt(size, false)
		case "POST " + machineAPI + "/projects/" + project + "/finish":
			reply = receipt(size, true)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, reply)
	}
	out, err := runGPU(t, "session", handler, "machines", "volume", "stage", gpuID, "--sha256", digest, "--accept-external", "--resume", project, "--json")
	if err != nil || calls.Load() != 5 || !sameGPUJSON(out, receipt(size, true)) {
		t.Fatalf("%v %q", err, out)
	}
}

func TestGPUVolumeRejectSecrets(t *testing.T) {
	for _, tc := range []struct {
		name, marker string
		offset       int
		resume       bool
	}{
		{"binary", "-----BEGIN PRIVATE KEY-----", 5, false},
		{"scan boundary", "ghp_" + strings.Repeat("x", 28), (64 << 10) - 2, false},
		{"upload boundary", "ngpu_" + strings.Repeat("a", 64), api.GPUChunkSize - 3, false},
		{"sk boundary", "sk-" + strings.Repeat("xY_9-", 6), api.GPUChunkSize - 6, false},
		{"jwt boundary", "eyJ" + strings.Repeat("A", 10) + "." + strings.Repeat("B", 10) + ".token", (64 << 10) - 6, false},
		{"bearer", "BeArEr xyz", 3, false},
		{"session", "NaN_SeSSion=x", 3, false},
		{"pat", "Nan_PAT_x", 3, false},
		{"hugging face", "HF_" + strings.Repeat("a", 20), 3, false},
		{"resume", "AKIA" + strings.Repeat("A", 16), api.GPUChunkSize - 12, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := append(make([]byte, tc.offset), tc.marker...)
			path := filepath.Join(t.TempDir(), "private.bin")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			args := []string{"machines", "volume", "push", path, "--name", "Reviewed", "--sha256", isolatedBundleDigest(data), "--accept-external", "--json"}
			if tc.resume {
				args = append(args, "--resume", gpuID)
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != machineAPI+"/capabilities" {
					t.Error("contacted storage before screening file")
					w.WriteHeader(400)
					return
				}
				_, _ = io.WriteString(w, volumeCapsJSON)
			}, args...)
			if err == nil || out != "" || gpuFailure(err).Code != "possible_secret" || !strings.Contains(gpuFailure(err).Message, "nothing uploaded") {
				t.Fatal("missing safe warning")
			}
			for _, private := range []string{path, tc.marker} {
				if strings.Contains(gpuFailure(err).Message+err.Error(), private) {
					t.Error("leaked rejected input")
				}
			}
		})
	}
}

func TestGPUVolumeRejectSensitiveNames(t *testing.T) {
	data := []byte("safe")
	for _, name := range []string{"credentials", "secrets-1", "service_account", "token", "pre_ngpu_" + strings.Repeat("a", 20), "github_pat_" + strings.Repeat("a", 28), "id_rsa", "data.key", ".env"} {
		t.Run(name, func(t *testing.T) {
			for _, use := range []string{"source", "label", "response"} {
				file, label := "data.bin", "Reviewed"
				if use == "source" {
					file = name
				}
				if use == "label" {
					label = name
				}
				path := filepath.Join(t.TempDir(), file)
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				handler := machineNoRequest(t)
				args := []string{"machines", "volume", "push", path, "--name", label, "--sha256", isolatedBundleDigest(data), "--accept-external", "--json"}
				if use == "response" {
					args = []string{"machines", "volume", "get", gpuID, "--json"}
					handler = func(w http.ResponseWriter, _ *http.Request) {
						_, _ = io.WriteString(w, strings.Replace(volumeReply(data, len(data), true), "Data_1", name, 1))
					}
				}
				out, err := runGPU(t, "session", handler, args...)
				if err == nil || out != "" || strings.Contains(gpuFailure(err).Message+err.Error(), name) {
					t.Errorf("%s exposed or accepted a sensitive name", use)
				}
			}
		})
	}
}

func TestGPUVolumePullUnsafeAccess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows inherits directory ACLs")
	}
	path := filepath.Join(t.TempDir(), "out")
	segment := volumeSegment(path, gpuID, 0)
	if err := os.WriteFile(segment, make([]byte, api.GPUChunkSize), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(segment, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := replayVolume(t.Context(), path, volumeSnapshot{ID: gpuID, Bytes: api.GPUChunkSize + 1}, io.Discard); err == nil {
		t.Error("reused a public segment")
	}
}

func TestGPUVolumeRejectHardlinks(t *testing.T) {
	out := filepath.Join(t.TempDir(), "output")
	file := filepath.Join(filepath.Dir(out), "source.bin")
	data := make([]byte, api.GPUChunkSize)
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(file, volumeSegment(out, gpuID, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := replayVolume(t.Context(), out, volumeSnapshot{ID: gpuID, Bytes: api.GPUChunkSize + 1}, io.Discard); err == nil {
		t.Error("reused a segment with a second hard link")
	}
	if _, err := runGPU(t, "session", machineNoRequest(t), "machines", "volume", "push", file, "--name", "Reviewed", "--sha256", isolatedBundleDigest(data), "--accept-external", "--json"); err == nil {
		t.Error("pushed a hardlink")
	}
}

func TestGPUVolumeBinaryNoise(t *testing.T) {
	for _, noise := range []string{"\xffsK-a9Zq_0Wx\x80", "sk-" + strings.Repeat("a", 19), "eyJshort.ok.x", "EyJ" + strings.Repeat("x", 14) + "." + strings.Repeat("y", 20) + ".tail"} {
		data := []byte(noise)
		if !machineHasSecret(data) {
			t.Error("project screening weakened")
		}
		path := filepath.Join(t.TempDir(), "model.bin")
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET " + machineAPI + "/capabilities":
				_, _ = io.WriteString(w, volumeCapsJSON)
			case "POST " + volumeAPI:
				_, _ = io.WriteString(w, volumeReply(data, len(data), true))
			default:
				t.Error("unexpected request")
			}
		}, "machines", "volume", "push", path, "--name", "Data_1", "--sha256", isolatedBundleDigest(data), "--accept-external", "--json")
		if err != nil || !strings.Contains(out, gpuID) {
			t.Errorf("rejected binary noise: %v", err)
		}
	}
}

func TestGPUVolumeFutureCapabilities(t *testing.T) {
	archive, raw := machinePackFixture(t, nil)
	digest := isolatedBundleDigest(raw)
	for _, value := range []string{"214748364800", `"more"`, "-1"} {
		caps := strings.Replace(strings.Replace(volumeCapsJSON, machineCapsJSON[:len(machineCapsJSON)-1], largeCapsJSON[:len(largeCapsJSON)-1], 1), "107374182400", value, 1)
		serve := func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET " + machineAPI + "/capabilities":
				_, _ = io.WriteString(w, caps)
			case "POST " + machineAPI + "/projects":
				_, _ = io.WriteString(w, volumeReply(raw, len(raw), true))
			case "POST " + machineAPI + "/quote":
				_, _ = io.WriteString(w, strings.Replace(machineQuoteJSON, `"collection_seconds":600`, `"storage":"medium-v1","collection_seconds":1908`, 1))
			default:
				t.Error("unexpected request")
			}
		}
		for _, args := range [][]string{{"capabilities"}, {"upload", archive, "--sha256", digest, "--accept-external"}, {"quote", gpuID, "--minutes", "120", "--storage", "medium-v1"}, {"volume", "stage", gpuID, "--sha256", digest, "--accept-external"}, {"volume", "push", archive, "--name", "Data_1", "--sha256", digest, "--accept-external"}} {
			cmd := append([]string{"machines", "--json"}, args...)
			out, err := runGPU(t, "session", serve, cmd...)
			if args[0] == "volume" {
				if err == nil || gpuFailure(err).Code != "storage_unavailable" || out != "" {
					t.Errorf("volume: %v %s", err, out)
				}
			} else if err != nil || out == "" || strings.Contains(out, "volume_storage") {
				t.Errorf("%s: %v %s", args[0], err, out)
			}
		}
	}
}

func TestGPUVolumeProgress(t *testing.T) {
	data := make([]byte, api.GPUChunkSize*2)
	path := filepath.Join(t.TempDir(), "data.bin")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := isolatedBundleDigest(data)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + machineAPI + "/capabilities":
			_, _ = io.WriteString(w, volumeCapsJSON)
		case "POST " + volumeAPI:
			_, _ = io.WriteString(w, volumeReply(data, 0, false))
		case "PUT " + volumeIDPath + "/parts/0", "PUT " + volumeIDPath + "/parts/1":
			_, _ = io.Copy(io.Discard, r.Body)
			n := api.GPUChunkSize
			if strings.HasSuffix(r.URL.Path, "/1") {
				n *= 2
			}
			_, _ = io.WriteString(w, volumeReply(data, n, false))
		case "POST " + volumeIDPath + "/finish":
			_, _ = io.WriteString(w, volumeReply(data, len(data), true))
		case "GET " + volumeIDPath + "/parts/0", "GET " + volumeIDPath + "/parts/1":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(data[:api.GPUChunkSize])
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	for _, tc := range []struct{ tty, json bool }{{true, false}, {true, true}, {false, false}} {
		var stdout, stderr bytes.Buffer
		a := &app{client: api.New("session", api.WithBaseURL(server.URL)), p: &Printer{out: &stdout, errOut: &stderr, tty: tc.tty, asJSON: tc.json}}
		v, err := pushVolume(t.Context(), a, path, "Data_1", digest, "")
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "target")
		if err := gpuSave(target, func(f *os.File) error { return pullVolume(t.Context(), a, f, target, v, false) }); err != nil {
			t.Fatal(err)
		}
		if stdout.Len() != 0 {
			t.Error("polluted stdout")
		}
		if !tc.tty || tc.json {
			if stderr.Len() != 0 {
				t.Error("unexpected progress")
			}
			continue
		}
		for _, phase := range []string{"Scanning", "Uploading", "Downloading"} {
			if strings.Count(stderr.String(), phase) != 1 || !strings.Contains(stderr.String(), "16 MiB") {
				t.Errorf("missing or unthrottled progress: %s", stderr.String())
			}
		}
	}
}

func TestGPUCredentialScanWindowBoundaries(t *testing.T) {
	for name, predicate := range map[string]func([]byte) bool{"project": machineHasSecret, "volume": volumeHasSecret} {
		t.Run(name, func(t *testing.T) {
			entry := "mask-00000001.png\n"
			if name == "volume" {
				entry = "mask-00000001-opaque-identifier.png\n"
			}
			// A slice beginning at the 's' of "mask" must not create
			// a credential boundary. Exercise both sides of the overlap.
			for _, delta := range []int{-2, -1, 0, 1, 2} {
				manifest := bytes.Repeat([]byte(entry), 2*machineScanSize/len(entry))
				at := machineScanSize - machineScanOverlap - 2 + delta
				copy(manifest[at:], entry)
				if predicate(manifest) {
					t.Fatal("bad fixture")
				}
				var scan machineSecretScan
				if scan.contains(manifest, predicate) {
					t.Errorf("false credential at offset %d", at)
				}
			}
			key := []byte("sk-" + strings.Repeat("M9_", 12))
			for _, at := range []int{0, machineScanSize - 2, machineScanSize, machineScanSize + 2} {
				data := append(make([]byte, at), key...)
				var scan machineSecretScan
				if !scan.contains(data, predicate) {
					t.Errorf("missed credential at offset %d", at)
				}
			}
			// A JWT can start exactly at the retained overlap and finish
			// in the new window. Its preceding byte decides whether it counts.
			for _, prefix := range []byte{' ', 'a'} {
				header := "eyJ" + strings.Repeat("q", machineScanOverlap-4) + "."
				const payload = "longPayloadSegment.tail"
				data := make([]byte, machineScanSize+len(payload))
				data[machineScanSize-machineScanOverlap-1] = prefix
				copy(data[machineScanSize-machineScanOverlap:], header+payload)
				var scan machineSecretScan
				if scan.contains(data, predicate) != (prefix == ' ') {
					t.Errorf("wrong delimiter %q", prefix)
				}
			}
			var fragments machineSecretScan
			if fragments.contains(key[:2], predicate) || !fragments.contains(key[2:], predicate) {
				t.Error("missed a split credential at file start")
			}
		})
	}
}

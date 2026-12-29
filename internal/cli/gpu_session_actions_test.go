package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	actionUUID = "8bb7e245-3655-4edf-a0dc-76397124d077"
	actionURL  = machineAPI + "/sessions/" + gpuID
)

func sessionScriptFixture(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "command.sh")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGPUSessionActions(t *testing.T) {
	script := sessionScriptFixture(t, "echo private-script\n")
	for _, tc := range []struct {
		verb  string
		flags []string
		want  string
		ack   string
	}{
		{"exec", []string{"--id", strings.ToUpper(actionUUID), "--file", script}, `{"id":"` + actionUUID + `","command":"echo private-script\n"}`, `{"ok":true,"id":"` + actionUUID + `"}`},
		{"cancel", []string{"--id", actionUUID}, `{"id":"` + actionUUID + `"}`, `{"ok":true}`},
		{"pause", nil, `{}`, `{"ok":true}`},
		{"stop", []string{"--discard-unsaved"}, `{"discard_unsaved":true}`, `{"ok":true}`},
	} {
		t.Run(tc.verb, func(t *testing.T) {
			var requests atomic.Int32
			handler := func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != "POST" || r.URL.RequestURI() != actionURL+"/"+tc.verb {
					t.Error(r.Method, r.URL)
				}
				req, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				var got, want map[string]any
				if json.Unmarshal(req, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) {
					t.Error("unexpected request")
				}
				_, _ = fmt.Fprint(w, tc.ack)
			}
			args := append([]string{"machines", "sessions", tc.verb, strings.ToUpper(gpuID), "--json"}, tc.flags...)
			out, err := runGPU(t, "session", handler, args...)
			if err != nil || requests.Load() != 1 || !json.Valid([]byte(out)) || !strings.Contains(out, gpuID) || strings.Contains(out, "private-script") || strings.Contains(out, script) {
				t.Fatal(out, err, requests.Load())
			}
			if (tc.verb == "exec" || tc.verb == "cancel") && !strings.Contains(out, actionUUID) {
				t.Fatal(out)
			}
		})
	}
}

func TestGPUSessionActionsLocalRejection(t *testing.T) {
	script := sessionScriptFixture(t, "whoami")
	for _, args := range [][]string{
		{"stop", gpuID},
		{"stop", gpuID, "--discard-unsaved=false"},
		{"cancel", gpuID},
		{"cancel", gpuID, "--id", "../bad"},
		{"exec", gpuID, "--file", script},
		{"exec", gpuID, "--id", actionUUID},
		{"exec", gpuID, "echo", "private"},
		{"result", gpuID},
		{"result", gpuID, "--id", actionUUID, "--timeout", "1s"},
		{"result", gpuID, "--id", actionUUID, "--wait", "--timeout", "0s"},
		{"result", gpuID, "--id", actionUUID, "--out", "-"},
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), append([]string{"machines", "sessions"}, args...)...)
		if err == nil || out != "" {
			t.Fatal(args, out, err)
		}
	}
}

func TestGPUSessionRejectScript(t *testing.T) {
	for name, data := range map[string]string{
		"empty": "  \n", "binary": "a\x00b", "invalid": "\xff", "large": strings.Repeat("x", 65537),
		"private": "-----BEGIN PRIVATE KEY-----", "access": "api_key='do-not-transmit'", "unquoted": "export API_KEY=do-not-transmit",
		"link": "pwd", "symlink": "pwd", "readable": "pwd", "path": "pwd",
	} {
		t.Run(name, func(t *testing.T) {
			path := sessionScriptFixture(t, data)
			var err error
			switch name {
			case "link":
				err = os.Link(path, path+".other")
			case "symlink":
				err = os.Symlink(path, path+".link")
				path += ".link"
			case "readable":
				if runtime.GOOS == "windows" {
					t.Skip("Windows synthetic modes")
				}
				err = os.Chmod(path, 0o644)
			case "path":
				dst := filepath.Join(filepath.Dir(path), ".env")
				err = os.Rename(path, dst)
				path = dst
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := runGPU(t, "session", machineNoRequest(t), "machines", "sessions", "exec", gpuID, "--id", actionUUID, "--file", path)
			if err == nil || out != "" || strings.Contains(err.Error(), "do-not-transmit") || strings.Contains(err.Error(), path) {
				t.Fatal(out, err)
			}
		})
	}
}

func TestGPUSessionExecUncertain(t *testing.T) {
	script := sessionScriptFixture(t, "echo private-script")
	for _, reply := range []string{"", `{"id":"` + gpuID + `","ok":true}`, `{"ok":true}`, `{"ok":false}`} {
		var count atomic.Int32
		handler := func(w http.ResponseWriter, _ *http.Request) {
			count.Add(1)
			if reply == "" {
				w.WriteHeader(504)
			}
			_, _ = fmt.Fprint(w, reply)
		}
		out, err := runGPU(t, "session", handler, "machines", "sessions", "exec", gpuID, "--id", actionUUID, "--file", script)
		if err == nil || out != "" || count.Load() != 1 || !strings.Contains(err.Error(), actionUUID) || strings.Contains(err.Error(), "private-script") {
			t.Fatal(out, err, count.Load())
		}
	}
}

func actionResultJSON(state, fields, log string) string {
	return fmt.Sprintf(`{"rental_id":"%s","id":"%s","state":%q,"log_base64":%q,"skipped":false,"truncated":false,"log_expired":false%s}`, gpuID, actionUUID, state, log, fields)
}

func actionResultHandler(t *testing.T, reply string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != actionURL+"/commands/"+actionUUID {
			t.Error(r.Method, r.URL)
		}
		_, _ = fmt.Fprint(w, reply)
	}
}

func TestGPUSessionResultPrivate(t *testing.T) {
	raw := []byte("private-log\x00\x1b[31m\xff")
	encoded := base64.StdEncoding.EncodeToString(raw)
	h := actionResultHandler(t, actionResultJSON("succeeded", `,"exit_code":0`, encoded))
	args := []string{"machines", "sessions", "result", gpuID, "--id", actionUUID}
	out, err := runGPU(t, "session", h, append(args, "--json", "--wait")...)
	if err != nil || !strings.Contains(out, encoded) || strings.Contains(out, "private-log") {
		t.Fatal(out, err)
	}
	path := filepath.Join(t.TempDir(), "raw.log")
	out, err = runGPU(t, "session", h, append(args, "--out", path)...)
	if err != nil || strings.Contains(out, "private-log") || strings.Contains(out, encoded) || !strings.Contains(out, "succeeded") {
		t.Fatal(out, err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(raw, got) {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	private := filepath.Join(t.TempDir(), "output.bin")
	out, err = runGPU(t, "session", h, append(args, "--out", private, "--json")...)
	if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "log_base64") || strings.Contains(out, encoded) || strings.Contains(out, private) {
		t.Fatal(out, err)
	}
	if _, err = runGPU(t, "session", h, append(args, "--out", path)...); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestGPUSessionResultInvalid(t *testing.T) {
	success := actionResultJSON("succeeded", `,"exit_code":0`, "YQ==")
	for name, reply := range map[string]string{
		"other-rental":     strings.Replace(success, gpuID, actionUUID, 1),
		"other-command":    strings.Replace(success, actionUUID, gpuID, 1),
		"bad-base64":       strings.Replace(success, "YQ==", "YR==", 1),
		"wrong-state":      actionResultJSON("pending\x1b[H", "", ""),
		"unsafe-reason":    actionResultJSON("failed", `,"reason":"untrusted"`, ""),
		"large":            actionResultJSON("succeeded", `,"exit_code":0`, base64.StdEncoding.EncodeToString(make([]byte, 256<<10+1))),
		"missing-log":      strings.Replace(success, `"log_base64":"YQ==",`, "", 1),
		"expired-with-log": strings.Replace(success, `"log_expired":false`, `"log_expired":true`, 1),
		"missing-exit":     actionResultJSON("succeeded", "", ""),
		"bad-exit":         actionResultJSON("failed", `,"exit_code":0`, ""),
		"running-log":      actionResultJSON("running", "", "YQ=="),
		"skip-success":     strings.Replace(success, `"skipped":false`, `"skipped":true`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out")
			out, err := runGPU(t, "session", actionResultHandler(t, reply), "machines", "sessions", "result", gpuID, "--id", actionUUID, "--out", path, "--json")
			if err == nil || out != "" {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Error("left output")
			}
		})
	}
}

func TestGPUSessionResultUnavailable(t *testing.T) {
	for _, reply := range []string{
		actionResultJSON("unknown", "", ""),
		actionResultJSON("running", "", ""),
		strings.Replace(actionResultJSON("succeeded", `,"exit_code":0`, ""), `"log_expired":false`, `"log_expired":true`, 1),
	} {
		path := filepath.Join(t.TempDir(), "raw.log")
		out, err := runGPU(t, "session", actionResultHandler(t, reply), "machines", "sessions", "result", gpuID, "--id", actionUUID, "--out", path, "--json")
		if err == nil || out != "" || gpuFailure(err).Code != "log_unavailable" {
			t.Fatal(out, err)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Error("left an empty log")
		}
	}
}

func TestGPUSessionResultStates(t *testing.T) {
	for _, reply := range []string{
		actionResultJSON("queued", "", ""), actionResultJSON("sent", "", ""), actionResultJSON("running", "", ""),
		actionResultJSON("unknown", "", ""), actionResultJSON("failed", `,"exit_code":-9`, ""),
		actionResultJSON("failed", `,"reason":"deadline"`, ""), actionResultJSON("cancelled", "", ""),
		strings.Replace(actionResultJSON("cancelled", "", ""), `"skipped":false`, `"skipped":true`, 1),
		strings.Replace(actionResultJSON("failed", `,"exit_code":1`, ""), `"log_expired":false`, `"log_expired":true`, 1),
	} {
		out, err := runGPU(t, "session", actionResultHandler(t, reply), "machines", "sessions", "result", gpuID, "--id", actionUUID, "--json")
		if err != nil || !json.Valid([]byte(out)) {
			t.Fatal(reply, err)
		}
	}
}

func TestGPUSessionResultWait(t *testing.T) {
	var n atomic.Int32
	h := func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			actionResultHandler(t, actionResultJSON("running", "", ""))(w, r)
			return
		}
		actionResultHandler(t, actionResultJSON("succeeded", `,"exit_code":0`, ""))(w, r)
	}
	out, err := runGPU(t, "session", h, "machines", "sessions", "result", gpuID, "--id", actionUUID, "--wait", "--timeout", "10ms")
	if err == nil || out != "" || gpuFailure(err).Code != "wait_timeout" || n.Load() > 1 {
		t.Fatal(out, err, n.Load())
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := pollSession(ctx, gpuID, time.Millisecond, func(context.Context) (bool, error) {
		t.Fatal("read after cancellation")
		return false, nil
	}); gpuFailure(err).Code != "wait_cancelled" {
		t.Fatal(err)
	}
}

func TestGPUSessionBoundarySizes(t *testing.T) {
	script := strings.Repeat("x", 64<<10)
	file := sessionScriptFixture(t, script)
	handler := func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Command string }
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Command != script {
			t.Error("changed script", err)
		}
		_, _ = fmt.Fprint(w, `{"ok":true,"id":"`+actionUUID+`"}`)
	}
	out, err := runGPU(t, "session", handler, "machines", "sessions", "exec", gpuID, "--id", actionUUID, "--file", file)
	if err != nil || !strings.Contains(out, actionUUID) || strings.Contains(out, script) {
		t.Fatal(err)
	}
	log := bytes.Repeat([]byte{0xff}, 256<<10)
	body := strings.Replace(actionResultJSON("failed", `,"exit_code":1`, base64.StdEncoding.EncodeToString(log)), `"truncated":false`, `"truncated":true`, 1)
	path := filepath.Join(t.TempDir(), "raw.log")
	out, err = runGPU(t, "session", actionResultHandler(t, body), "machines", "sessions", "result", gpuID, "--id", actionUUID, "--out", path)
	if err != nil || !strings.Contains(out, "truncated") || !strings.Contains(out, "failed") {
		t.Fatal(out, err)
	}
	if got, e := os.ReadFile(path); e != nil || !bytes.Equal(got, log) {
		t.Fatal("wrong log bytes", e)
	}
}

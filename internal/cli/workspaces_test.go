package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	wsID      = "7bb54934-8d15-47ab-a2f7-f7c9c3e79439"
	wsURL     = "/api/workspaces/" + wsID
	wsBody    = `{"workspace_uuid":"` + wsID + `","name":"dev","tier":"free","status":"running","agent_selection":["pi"],"run_agents":["pi"],"vcpus":2,"memory_mib":2048,"disk_gib":10,"ssh_command":"untrusted-text","hermes_env":"hidden-value","agent_configs":{"token":"hidden-value"}}`
	wsList    = "[" + wsBody + "]"
	wsPreview = `{"tier":"basic","source":"slot","slot_id":42}`
)

type wsReply struct {
	route  string
	status int
	data   string
}

func wsPlatform(t *testing.T, replies ...wsReply) *string {
	t.Helper()
	fakeHome(t, cliSession)
	t.Setenv("NAN_NO_UPDATE_CHECK", "1")
	swap(t, &writeStdinTTY, func() bool { return false })
	var index atomic.Int32
	body := new(string)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(index.Add(1)) - 1
		path := r.Method + " " + r.URL.RequestURI()
		if i >= len(replies) || path != replies[i].route {
			t.Errorf("unexpected request %d %s", i, path)
			w.WriteHeader(400)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sess-cli" {
			t.Error("wrong credential")
		}
		if r.Method != "GET" {
			b, _ := io.ReadAll(r.Body)
			*body = string(b)
		}
		w.WriteHeader(replies[i].status)
		_, _ = io.WriteString(w, replies[i].data)
	}))
	swap(t, &apiBaseURL, server.URL)
	t.Cleanup(func() {
		server.Close()
		if got := int(index.Load()); got != len(replies) {
			t.Errorf("got %d requests, wanted %d", got, len(replies))
		}
	})
	return body
}

func wsCommand(t *testing.T, wantOK bool, args ...string) string {
	t.Helper()
	code, msg, out := runCaptured(t, append([]string{"workspaces"}, args...)...)
	if (code == 0) != wantOK || (!wantOK && out != "") {
		t.Fatalf("args %v: exit %d %q stdout %q", args, code, msg, out)
	}
	assertNoLeak(t, msg+out, "hidden-value", "untrusted-text", "\x1b", "\u202e")
	if !wantOK {
		return msg
	}
	return out
}

func TestWorkspacesRead(t *testing.T) {
	list := wsReply{"GET /api/workspaces", 200, wsList}
	detail := wsReply{"GET " + wsURL, 200, wsBody}
	for _, tc := range []struct {
		args, contains string
		replies        []wsReply
	}{
		{"ls --json", wsID, []wsReply{list}},
		{"ls", "running", []wsReply{list}},
		{"ls", "create", []wsReply{{"GET /api/workspaces", 200, "[]"}}},
		{"show dev --json", "2048", []wsReply{list, detail}},
		{"show " + wsID, wsID, []wsReply{detail}},
		{"ssh dev --json", "ssh.nan.builders", []wsReply{list}},
		{"exec dev --dry-run --json -- git status", "dry_run", []wsReply{list}},
		{"logs dev", "", []wsReply{list, {"GET " + wsURL + "/logs", 404, `{"error":"hidden-value"}`}}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			wsPlatform(t, tc.replies...)
			out := wsCommand(t, tc.contains != "", strings.Fields(tc.args)...)
			if !strings.Contains(out, tc.contains) {
				t.Errorf("missing %s: %s", tc.contains, out)
			}
			if strings.Contains(tc.args, "--json") && !json.Valid([]byte(out)) {
				t.Errorf("bad json %s", out)
			}
		})
	}
}

func TestWorkspacesMutationGuards(t *testing.T) {
	list := wsReply{"GET /api/workspaces", 200, wsList}
	detail := wsReply{"GET " + wsURL, 200, wsBody}
	for _, tc := range []struct {
		args    string
		ok      bool
		replies []wsReply
	}{
		{"rm dev --json", false, []wsReply{list}},
		{"rm dev --dry-run --yes", true, []wsReply{list}},
		{"rm dev --yes --json", true, []wsReply{list, {"DELETE " + wsURL, 204, ""}}},
		{"restart " + wsID + " --yes", true, []wsReply{detail, {"POST " + wsURL + "/restart", 202, `{"status":"restarting"}`}}},
		{"restart dev --dry-run --json", true, []wsReply{list}},
		{"rm dev --dry-run --json", true, []wsReply{list}},
		{"rm dev --yes", false, []wsReply{list, {"DELETE " + wsURL, 403, `{"error":"hidden-value"}`}}},
		{"restart dev --yes", false, []wsReply{list, {"POST " + wsURL + "/restart", 409, `{"error":"restore_in_progress"}`}}},
		{"restart dev --yes", false, []wsReply{list, {"POST " + wsURL + "/restart", 202, "{}"}}},
		{"rm . --yes", false, nil},
		{"rm ../dev --yes", false, nil},
		{"rm 00000000-0000-0000-0000-000000000000 --yes", false, nil},
		{"rm " + wsID + " --yes", false, []wsReply{{"GET " + wsURL, 200, strings.ReplaceAll(wsBody, wsID, "2"+wsID[1:])}}},
		{"rm dev --yes", false, []wsReply{{"GET /api/workspaces", 200, "[" + wsBody + "," + strings.ReplaceAll(wsBody, wsID, "2"+wsID[1:]) + "]"}}},
		{"rm dev --yes", false, []wsReply{{"GET /api/workspaces", 200, strings.ReplaceAll(wsList, wsID, "a/../b")}}},
		{"rm dev --yes", false, []wsReply{{"GET /api/workspaces", 200, "[]"}}},
		{"rm dev --yes", false, []wsReply{{"GET /api/workspaces", 403, `{"error":"hidden-value"}`}}},
		{"exec dev -- git status", false, []wsReply{list}},
		{"exec dev --json -- git --yes", false, []wsReply{list}},
		{"ssh dev", false, []wsReply{list}},
		{"ssh dev --dry-run", true, []wsReply{list}},
		{"ssh dev --dry-run", false, []wsReply{{"GET /api/workspaces", 200, strings.ReplaceAll(wsList, "running", "stopped")}}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			wsPlatform(t, tc.replies...)
			swap(t, &startWorkspaceSSH, func(context.Context, []string, io.Reader, io.Writer, io.Writer) (int, error) {
				t.Fatal("unexpected SSH invocation")
				return 1, nil
			})
			out := wsCommand(t, tc.ok, strings.Fields(tc.args)...)
			if tc.ok && strings.HasPrefix(tc.args, "rm dev --dry-run") && (!strings.Contains(out, "backups") || !strings.Contains(out, "automations")) {
				t.Errorf("missing deletion impact: %q", out)
			}
			if tc.ok && strings.Contains(tc.args, "--json") && !json.Valid([]byte(out)) {
				t.Errorf("bad JSON: %s", out)
			}
		})
	}
}

func testWorkspaceKey(t *testing.T) (string, string) {
	t.Helper()
	// A synthetic public-key record, no private key or member data.
	raw := append([]byte("\x00\x00\x00\x0bssh-ed25519\x00\x00\x00\x20"), []byte(strings.Repeat("x", 32))...)
	key := "ssh-ed25519 " + base64.StdEncoding.EncodeToString(raw)
	path := filepath.Join(t.TempDir(), "example.pub")
	if err := os.WriteFile(path, []byte(key+" hidden-value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, key
}

func TestWorkspacesCreate(t *testing.T) {
	preview := wsReply{"GET /api/workspaces/create-preview", 200, wsPreview}
	write := wsReply{"POST /api/workspaces", 201, wsBody}
	for _, tc := range []struct {
		args     string
		ok       bool
		replies  []wsReply
		expected string
	}{
		{"--model model-1 --yes", true, []wsReply{preview, write}, `{"pi":{"model":"model-1"}}`},
		{"--model model-1 --agent pi_gentle,hermes --yes", true, []wsReply{preview, write}, `{"pi":{"model":"model-1","gentle_shell":true},"hermes":{"model":"model-1"}}`},
		{"--keyless --yes", true, []wsReply{preview, write}, `{"pi":{}}`},
		{"--model model-1 --dry-run", true, []wsReply{preview}, ""},
		{"--model model-1", false, []wsReply{preview}, ""},
		{"--model model-1 --yes", false, []wsReply{{"GET /api/workspaces/create-preview", 409, `{"error":"free_exists"}`}}, ""},
		{"--model model-1 --yes", false, []wsReply{{"GET /api/workspaces/create-preview", 200, `{"source":"slot","tier":"basic"}`}}, ""},
		{"--model model-1 --yes", false, []wsReply{preview, {"POST /api/workspaces", 201, "{}"}}, ""},
		{"--model model-1 --yes", false, []wsReply{preview, {"POST /api/workspaces", 409, `{"error":"slot_capacity_race"}`}}, ""},
		{"--model --dry-run --yes", false, nil, ""},
		{"--keyless --model x", false, nil, ""},
		{"--model x --agent pi,pi_gentle", false, nil, ""},
		{"--model x --agent dev", false, nil, ""},
		{"--model a/b", false, nil, ""},
		{"--yes", false, nil, ""},
	} {
		t.Run(tc.args, func(t *testing.T) {
			body := wsPlatform(t, tc.replies...)
			file, key := testWorkspaceKey(t)
			args := append([]string{"create", "dev", "--ssh-key", file, "--json"}, strings.Fields(tc.args)...)
			out := wsCommand(t, tc.ok, args...)
			assertNoLeak(t, out, key)
			if tc.ok && !json.Valid([]byte(out)) {
				t.Errorf("invalid output %s", out)
			}
			if tc.ok && strings.Contains(tc.args, "--dry-run") && (!strings.Contains(out, "slot") || !strings.Contains(out, "SHA256:")) {
				t.Errorf("preview: %s", out)
			}
			if tc.expected == "" {
				return
			}
			agentList := `["pi"]`
			if strings.Contains(tc.args, "hermes") {
				agentList = `["pi","hermes"]`
			}
			want := fmt.Sprintf(`{"name":"dev","agent_selection":%s,"agent_configs":%s,"ssh_pubkey":%q}`, agentList, tc.expected, key)
			var got, expected any
			if json.Unmarshal([]byte(*body), &got) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(got, expected) {
				t.Errorf("bad request: %s", *body)
			}
		})
	}
}

func TestWorkspacesFreeAllocationAndInvalidInputs(t *testing.T) {
	wsPlatform(t, wsReply{"GET /api/workspaces/create-preview", 200, `{"tier":"free","source":"free","slot_id":null}`})
	file, key := testWorkspaceKey(t)
	if err := os.WriteFile(file, []byte(key+" portátil hidden-value\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := wsCommand(t, true, "create", "lab", "--model", "model-1", "--ssh-key", file, "--dry-run", "--yes")
	if !strings.Contains(out, "free") || !strings.Contains(out, "SHA256:") || strings.Contains(out, key) {
		t.Errorf("bad preview: %q", out)
	}
	wsCommand(t, false, "create", "--model", "model-1", "--ssh-key", file, "--yes")
	wsCommand(t, false, "create", "lab", "--model", "model-1", "--agent", "hermes,hermes", "--ssh-key", file, "--yes")
}

func TestWorkspacesRejectUnsafeKeys(t *testing.T) {
	wsPlatform(t)
	path, key := testWorkspaceKey(t)
	for _, raw := range []string{"", "-----BEGIN OPENSSH PRIVATE KEY-----\nhidden-value", key + "\n" + key, "ssh-ed25519 AAAA", "command=x " + key, key + strings.Repeat("x", 18000)} {
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		wsCommand(t, false, "create", "dev", "--model", "test", "--ssh-key", path, "--yes")
	}
}

func TestWorkspacesExec(t *testing.T) {
	list := wsReply{"GET /api/workspaces", 200, wsList}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"git status"}, "git status"},
		{[]string{"git", "status", "--dry-run", "--yes", "--json"}, "'git' 'status' '--dry-run' '--yes' '--json'"},
		{[]string{"printf", "%s", "don't $(test)"}, "'printf' '%s' 'don'\\''t $(test)'"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			wsPlatform(t, list)
			swap(t, &startWorkspaceSSH, func(_ context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
				if stdin != nil || len(args) < 2 || args[len(args)-1] != tc.want || args[len(args)-2] != wsID+"@ssh.nan.builders" || strings.Contains(strings.Join(args, " "), "untrusted-text") {
					t.Errorf("bad ssh args: %q", args)
				}
				for _, flag := range []string{"-oStrictHostKeyChecking=yes", "-oForwardAgent=no", "-oBatchMode=yes", "-oClearAllForwardings=yes", "-T"} {
					if !strings.Contains(strings.Join(args, " "), flag) {
						t.Errorf("missing SSH option %s", flag)
					}
				}
				_, _ = io.WriteString(stdout, "one\n")
				_, _ = io.WriteString(stderr, "two")
				return 7, nil
			})
			args := append([]string{"workspaces", "exec", "dev", "--yes", "--json", "--"}, tc.args...)
			code, msg, out := runCaptured(t, args...)
			if code != 7 || !json.Valid([]byte(out)) || !strings.Contains(out, `"exit_code": 7`) || !strings.Contains(out, "two") || msg != "" {
				t.Errorf("%d %s %s", code, msg, out)
			}
		})
	}
}

func TestWorkspacesListWithScopedCredential(t *testing.T) {
	fakeHome(t, "")
	t.Setenv(tokenEnvVar, "nan_pat_example")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/workspaces" || r.Header.Get("Authorization") != "Bearer nan_pat_example" {
			t.Errorf("unexpected token request: %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, wsList)
	}))
	defer srv.Close()
	swap(t, &runsBaseURL, srv.URL)
	out := wsCommand(t, true, "ls", "--use-token", "--json")
	if !strings.Contains(out, wsID) {
		t.Error("missing workspace")
	}
	file := writeValueFile(t, "nan_pat_example\n")
	for _, args := range [][]string{{"show", "dev", "--use-token"}, {"show", wsID, "--token-file", file, "--json"}, {"ls", "--token-file", file}} {
		if got := wsCommand(t, true, args...); !strings.Contains(got, wsID) {
			t.Errorf("missing workspace: %s", got)
		}
	}
	wsCommand(t, false, "show", "missing", "--use-token")
	wsCommand(t, false, "show", "dev", "--use-token", "--token-file", file)
	wsCommand(t, false, "rm", "dev", "--use-token", "--yes")
	t.Setenv(tokenEnvVar, "hidden-value")
	wsCommand(t, false, "show", "dev", "--use-token")
	wsCommand(t, false, "ls")
	wsCommand(t, false, "rm", "dev", "--yes")
}

// pflag remembers the location of -- on a reused tree. Construct each
// parser like a fresh binary invocation, including the missing-separator case.
func TestWorkspaceExecRequiresSeparator(t *testing.T) {
	for _, args := range [][]string{
		{"dev", "git", "status", "--yes"},
		{"dev", "--"},
		{"dev", "--", " "},
		{"--", "dev", "pwd"},
		{"dev", "--", "-v"},
		{"dev", "--", "--help"},
		{"dev", "--", "-oConnectTimeout=5"},
	} {
		c := workspaceConnect(func() *app { t.Fatal("unexpected SSH invocation"); return nil }, true)
		c.SilenceUsage, c.SilenceErrors = true, true
		c.SetArgs(args)
		if err := c.ExecuteContext(t.Context()); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestWorkspacesExecLimitsAndSSH(t *testing.T) {
	var buf workspaceOutput
	big := strings.Repeat("x", (4<<20)+2)
	n, err := io.WriteString(&buf, big)
	if err != nil || n != len(big) || !buf.truncated || len(buf.String()) != 4<<20 {
		t.Error("capture limit did not drain input")
	}
	for _, code := range []int{0, 1, 7, 255} {
		err := workspaceExit(code, nil)
		if code == 0 && err != nil || code != 0 && ExitCode(nil, err) != code {
			t.Errorf("exit %d => %v", code, err)
		}
	}
	wsPlatform(t, wsReply{"GET /api/workspaces", 200, wsList})
	swap(t, &writeStdinTTY, func() bool { return true })
	swap(t, &startWorkspaceSSH, func(_ context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		if stdin != os.Stdin || stdout != os.Stdout || stderr != os.Stderr || !strings.HasSuffix(strings.Join(args, " "), "-- "+wsID+"@ssh.nan.builders") {
			t.Error("SSH invocation")
		}
		return 0, nil
	})
	a := newApp(false, true)
	a.p.tty = true
	c := workspaceConnect(func() *app { return a }, false)
	c.SetArgs([]string{"dev"})
	if err := c.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspacesReadFailures(t *testing.T) {
	for _, tc := range []struct {
		args  string
		steps []wsReply
	}{
		{"show dev", []wsReply{{"GET /api/workspaces", 200, wsList}, {"GET " + wsURL, 200, strings.ReplaceAll(wsBody, "dev", "other")}}},
		{"ls", []wsReply{{"GET /api/workspaces", 401, ""}}},
		{"logs dev", []wsReply{{"GET /api/workspaces", 200, wsList}, {"GET " + wsURL + "/logs", 401, ""}}},
		{"show " + wsID, []wsReply{{"GET " + wsURL, 404, ""}}},
		{"ls --use-token", nil},
		{"ls --token-file missing", nil},
		{"unknown --json", nil},
		{"create - --keyless", nil},
		{"create bad_name --keyless", nil},
		{"create dev --model --dry-run --model good --yes", nil},
		{"create dev --keyless", nil},
	} {
		t.Run(tc.args, func(t *testing.T) { wsPlatform(t, tc.steps...); wsCommand(t, false, strings.Fields(tc.args)...) })
	}
}

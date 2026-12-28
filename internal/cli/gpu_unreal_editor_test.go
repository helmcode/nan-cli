package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func editorFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	project := filepath.Join(dir, "Studio Hall.uproject")
	if err := os.WriteFile(project, []byte(`{"FileVersion":3,"EngineAssociation":"5.6","Description":"private-value"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	name := "UnrealEditor"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return project, filepath.Join(dir, name)
}

func editorRun(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	a := &app{p: &Printer{asJSON: true, out: &out, errOut: &out, width: 100}}
	cmd := gpuCommands(func() *app { return a }).unrealEditor()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return out.String(), err
}

func TestUnrealEditorPlans(t *testing.T) {
	project, editor := editorFixture(t)
	if !LocalOnly(gpuCommands(nil).unrealEditor()) {
		t.Fatal("must not request a session")
	}
	for _, tc := range []struct {
		name       string
		args, want []string
	}{
		{"sequence", []string{"--map", "/Game/Maps/Cloud", "--sequence", "/Game/Sequences/Fly_In.Fly_In", "--preset", "/Game/Configs/Film.Film"}, []string{"/Game/Maps/Cloud", "-game", "-LevelSequence=/Game/Sequences/Fly_In.Fly_In", "-MoviePipelineConfig=/Game/Configs/Film.Film"}},
		{"queue", []string{"--queue", "/Game/Queues/Cloud.Cloud"}, []string{"-game", "-MoviePipelineConfig=/Game/Queues/Cloud.Cloud"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := editorRun(t.Context(), append([]string{project, "--editor", editor}, tc.args...)...)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Argv      []string
				LocalOnly bool `json:"local_only"`
				Existing  bool `json:"editor_available"`
				Executed  bool
			}
			if err = json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			want := append([]string{editor, project}, tc.want...)
			want = append(want, "-RenderOffscreen", "-unattended", "-nosplash", "-NoCrashDialog")
			if !slices.Equal(got.Argv, want) || !got.LocalOnly || got.Executed || got.Existing || strings.Contains(out, "private-value") {
				t.Fatal(out)
			}
			wantAll(t, "editor", out, `"frames_verified": false`, `"executed": false`, `"editor_available": false`)
		})
	}
}

func TestUnrealEditorRefusesUnsafeInput(t *testing.T) {
	project, editor := editorFixture(t)
	queue := []string{"--queue", "/Game/Queue.Queue"}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"absent project", append([]string{project + ".uproject", "--editor", editor}, queue...)},
		{"absent editor", append([]string{project}, queue...)},
		{"relative executable", append([]string{project, "--editor", "UnrealEditor"}, queue...)},
		{"other executable", append([]string{project, "--editor", editor + ".sh"}, queue...)},
		{"no editor on execute", append([]string{project, "--editor", editor, "--execute"}, queue...)},
		{"incomplete", []string{project, "--editor", editor, "--map", "/Game/Foo", "--preset", "/Game/P.P"}},
		{"mixed", append([]string{project, "--editor", editor, "--map", "/Game/Map"}, queue...)},
		{"no flags", []string{project, "--editor", editor}},
		{"map travel", []string{project, "--editor", editor, "--map", "/Game/Foo?listen", "--sequence", "/Game/F.F", "--preset", "/Game/P.P"}},
		{"queue argument", []string{project, "--editor", editor, "--queue", "/Game/Q.Q -ExecCmds=private-value"}},
		{"traversal", []string{project, "--editor", editor, "--queue", "/Game/../Queue.Queue"}},
		{"missing object", []string{project, "--editor", editor, "--queue", "/Game/Queue"}},
		{"different object", []string{project, "--editor", editor, "--queue", "/Game/Queue.Other"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := editorRun(t.Context(), tc.args...)
			if err == nil || out != "" || strings.Contains(err.Error(), "private-value") {
				t.Fatalf("%v %q", err, out)
			}
		})
	}
	for _, raw := range []string{"[]", "{", `{"Description":"private-value"}`, `{"FileVersion":3,"Plugins":[{"Name":"MovieRenderPipeline","Enabled": false}]}`} {
		if err := os.WriteFile(project, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := editorRun(t.Context(), project, "--editor", editor, "--queue", "/Game/Q.Q"); err == nil || out != "" {
			t.Fatal(raw)
		}
	}
}

func TestUnrealEditorExecute(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("Unix process fixture")
	}
	project, editor := editorFixture(t)
	args := []string{project, "--editor", editor, "--queue", "/Game/Q.Q", "--execute"}
	t.Setenv("NAN_API_KEY", "private-value")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "private-value")
	t.Setenv("NAN_TOKEN", "private-value")
	writeEditor := func(body string) {
		t.Helper()
		if err := os.WriteFile(editor, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeEditor(`test -z "$NAN_API_KEY$AWS_SECRET_ACCESS_KEY$NAN_TOKEN" || exit 17
test -f "$1" && test "$2" = "-game" && test "$3" = "-MoviePipelineConfig=/Game/Q.Q" || exit 18
echo private-value; echo private-value >&2
touch "$1.executed"`)
	out, err := editorRun(t.Context(), args[:len(args)-1]...)
	if err != nil || !strings.Contains(out, `"editor_available": true`) {
		t.Fatalf("%v %s", err, out)
	}
	if _, err = os.Stat(project + ".executed"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("executed without consent")
	}

	out, err = editorRun(t.Context(), args...)
	if err != nil || !json.Valid([]byte(out)) || strings.Contains(out, "private-value") {
		t.Fatalf("%v %s", err, out)
	}
	wantAll(t, "editor", out, `"executed": true`, `"frames_verified": false`)
	if _, err = os.Stat(project + ".executed"); err != nil {
		t.Fatal(err)
	}
	writeEditor("echo private-value >&2; exit 23")
	if out, err = editorRun(t.Context(), args...); err == nil || !strings.Contains(err.Error(), "23") || strings.Contains(err.Error(), "private-value") || out != "" {
		t.Fatalf("%v %s", err, out)
	}
	writeEditor("exec sleep 15")
	ctx, cancel := context.WithTimeout(t.Context(), 250*time.Millisecond)
	defer cancel()
	if _, err = editorRun(ctx, args...); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancellation: %v", err)
	}
}

func TestUnrealEditorOffline(t *testing.T) {
	project, editor := editorFixture(t)
	args := []string{"machines", "unreal", "editor", project, "--editor", editor, "--queue", "/Game/Shot.Shot", "--json"}
	out, err := runGPU(t, "", machineNoRequest(t), args...)
	if err != nil || !json.Valid([]byte(out)) {
		t.Fatalf("%v %q", err, out)
	}
	wantAll(t, "planned invocation", out, `"timeout_seconds": 28800`, `"executed": false`)
	for _, timeout := range []string{"0s", "1ms", "169h"} {
		if _, err := editorRun(t.Context(), append(args[3:len(args)-1], "--timeout", timeout)...); err == nil {
			t.Errorf("accepted timeout %s", timeout)
		}
	}
}

func TestUnrealEditorCancelStopsChildren(t *testing.T) {
	if testing.Short() || runtime.GOOS == "windows" {
		t.Skip("Unix process fixture")
	}
	project, editor := editorFixture(t)
	body := `#!/bin/sh
(: > "$1.started"; sleep 1; : > "$1.orphan") &
wait
`
	if err := os.WriteFile(editor, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := editorRun(ctx, project, "--editor", editor, "--queue", "/Game/Q.Q", "--execute", "--timeout", "30s")
		done <- err
	}()
	for {
		if _, err := os.Stat(project + ".started"); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("exited too early: %v", err)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	time.Sleep(1200 * time.Millisecond)
	if _, err := os.Stat(project + ".orphan"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("child still running")
	}
}

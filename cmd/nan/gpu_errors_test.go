package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/fang/v2"

	"github.com/helmcode/nan-cli/internal/cli"
	"github.com/helmcode/nan-cli/internal/session"
)

func runFailedGPU(t *testing.T, server string, args []string) *bytes.Buffer {
	t.Helper()
	home := t.TempDir()
	t.Chdir(home)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("NAN_TELEMETRY", "0")
	t.Setenv("NAN_NO_UPDATE_CHECK", "1")
	t.Setenv("NAN_API_URL", server)
	if err := session.Save(&session.Session{Token: "root-session"}); err != nil {
		t.Fatal(err)
	}
	root := cli.NewRootCmd()
	root.SetArgs(args)
	var out, diagnostic bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&diagnostic)
	err := fang.Execute(t.Context(), root, fang.WithErrorHandler(cli.CommandErrorHandler(root, args)))
	if err == nil || cli.ExitCode(root, err) != 1 || out.Len() != 0 {
		t.Fatal("expected exit 1 with empty stdout")
	}
	return &diagnostic
}

func TestGPUDiagnostics(t *testing.T) {
	const gpuID = "7c20d5b9-4add-4716-834b-eaab7f39a908"
	for _, tc := range []struct {
		name, args           string
		status               int
		response, code, hint string
	}{
		{"training architecture", "gpu jobs quote train test/model --data-id " + gpuID + " --minutes 5 --json", 422, `{"error":"architecture_unsupported"}`, "architecture_unsupported", "config.json"},
		{"LoRA architecture", "gpu jobs quote finetune test/model --data-id " + gpuID + " --minutes 5 --json", 422, `{"error":"architecture_unsupported"}`, "architecture_unsupported", "config.json"},
		{"abliteration architecture", "gpu jobs quote abliterate test/model --data-id " + gpuID + " --minutes 5 --json", 422, `{"error":"architecture_unsupported"}`, "architecture_unsupported", "untied embeddings"},
		{"LoRA weights", "gpu jobs quote finetune test/model --data-id " + gpuID + " --minutes 5 --json", 422, `{"error":"unsupported_weights"}`, "unsupported_weights", "shard layout"},
		{"inference weights", "gpu check test/model --json", 422, `{"error":"unsupported_weights"}`, "unsupported_weights", "Safetensors"},
		{"job incompatible", "gpu jobs quote quantize test/model --minutes 5 --json", 422, `{"error":"unsupported_weights","message":"canary"}`, "unsupported_weights", "weights"},
		{"storage full", "gpu jobs ls --json", 409, `{"error":"job_storage_unavailable"}`, "job_storage_unavailable", "128 GiB"},
		{"checkpoint too large", "gpu jobs quote train test/model --data-id " + gpuID + " --minutes 5 --json", 422, `{"error":"training_checkpoint_too_large"}`, "training_checkpoint_too_large", "finetune"},
		{"login", "--json gpu status", 401, `{"error":"canary"}`, "session_expired", "auth login"},
		{"refusal", "gpu launch " + gpuID + " --max-eur 1 --json", 409, `{"error":"quote_expired"}`, "quote_expired", "review"},
		{"launch timeout", "gpu launch " + gpuID + " --max-eur 1 --json", 408, `{"error":"canary"}`, "launch_outcome_unknown", "nan gpu status"},
		{"job launch ambiguous", "gpu jobs launch " + gpuID + " --max-eur 1 --json", 503, `{"error":"unavailable"}`, "launch_outcome_unknown", "nan gpu jobs ls"},
		{"job launch unreadable", "gpu jobs launch " + gpuID + " --max-eur 1 --json", 201, `{"deployment":{"id":"canary"}}`, "launch_outcome_unknown", "billing"},
		{"unrecognized", "gpu keys ls --json", 400, `{"error":"canary","request_id":"canary"}`, "gpu_request_failed", "status"},
		{"malformed success", "gpu status --json", 200, `{"unexpected":"canary"}`, "gpu_request_failed", "status"},
		{"lost key response", "gpu keys create test --out OUTPUT --json", 201, `{"id":"invalid","api_key":"canary"}`, "key_outcome_unknown", "nan gpu keys ls"},
		{"no artifact", "gpu jobs download " + gpuID + " --out OUTPUT --json", 200, `{"job":{"id":"` + gpuID + `","job_state":"running"}}`, "artifact_not_ready", "jobs show"},
		{"invalid dataset", "gpu jobs upload DATA --json", 0, "", "invalid_dataset", "line 1"},
		{"empty offers", "gpu jobs quote simulation --minutes 5 --json", 200, `{"currency":"eur","quotes":[]}`, "no_capacity", "region"},
		{"invalid minutes", "gpu quote test/model --minutes 0 --json", 0, "", "invalid_arguments", "--minutes"},
		{"missing data", "gpu jobs quote finetune test/model --minutes 5 --json", 0, "", "invalid_arguments", "--data-id"},
		{"bad id", "gpu jobs show canary --json", 0, "", "invalid_arguments", "UUID"},
		{"invalid flag value", "gpu quote test/model --minutes canary --json", 0, "", "invalid_arguments", "--help"},
		{"invalid JSON option", "gpu keys ls --json=canary", 0, "", "invalid_arguments", "--help"},
		{"unknown subcommand", "gpu jobs canary --json", 0, "", "invalid_arguments", "--help"},
		{"missing subcommand", "gpu keys --json", 0, "", "invalid_arguments", "--help"},
		{"bad flag", "gpu jobs quote --json --canary", 0, "", "invalid_arguments", "--help"},
		{"wrong count", "gpu status canary --json", 0, "", "invalid_arguments", "--help"},
		{"dataset file", "gpu jobs upload missing-canary.jsonl --json", 0, "", "dataset_unreadable", "dataset"},
		{"regular output flag precedes JSON", "gpu keys create test --out OUTPUT --json", 409, `{"error":"key_limit"}`, "key_limit", "key limit"},
		{"JSON before missing output value", "--json gpu keys create test --out --json", 0, "", "invalid_arguments", "--out"},
		{"JSON after missing output value", "gpu keys create test --out --json=false --json", 0, "", "invalid_arguments", "--out"},
		{"JSON after missing placement value", "gpu quote test/model --minutes 5 --region --json --json", 0, "", "invalid_arguments", "--region"},
		{"malformed key with valid id", "gpu keys create test --out OUTPUT --json", 201, `{"id":"` + gpuID + `","api_key":"canary"}`, "key_not_saved", "revoke " + gpuID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.status == 0 {
					t.Error("unexpected request")
					return
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer srv.Close()
			args := strings.Fields(tc.args)
			for i, x := range args {
				if x == "DATA" {
					args[i] = filepath.Join(t.TempDir(), "canary.jsonl")
					if err := os.WriteFile(args[i], []byte("{canary}"), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				if x == "OUTPUT" {
					args[i] = filepath.Join(t.TempDir(), "canary.key")
				}
			}
			diagnostic := runFailedGPU(t, srv.URL, args)
			var v struct {
				Error, Message string
				Status         int
			}
			if json.Unmarshal(diagnostic.Bytes(), &v) != nil || strings.Count(diagnostic.String(), "\n") != 1 || strings.Contains(diagnostic.String(), "canary") || v.Error != tc.code || !strings.Contains(v.Message, tc.hint) {
				t.Fatalf("unexpected diagnostic %q", diagnostic.String())
			}
			if !strings.Contains(tc.args, "quote abliterate ") && strings.Contains(strings.ToLower(v.Message), "abliteration") {
				t.Fatalf("unrelated guidance: %q", v.Message)
			}
			if tc.status >= 400 && v.Status != tc.status {
				t.Errorf("status %d, want %d", v.Status, tc.status)
			}
		})
	}
}

func TestGPUErrorScope(t *testing.T) {
	for _, args := range [][]string{
		{"gpu", "status"},
		{"gpu", "status", "--json=false"},
		{"me", "--json"},
		{"gpu", "status", "--", "--json"},
		{"gpu", "keys", "create", "test", "--out", "--json"},
		{"gpu", "jobs", "download", "id", "--out", "--json=true"},
		{"gpu", "quote", "test/model", "--minutes", "--json"},
		{"gpu", "check", "test/model", "--lora", "--json"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var out bytes.Buffer
			cli.CommandErrorHandler(cli.NewRootCmd(), args)(&out, fang.Styles{}, fmt.Errorf("usual error"))
			if !strings.Contains(out.String(), "usual error") || json.Valid(out.Bytes()) {
				t.Fatalf("changed other error output: %q", out.String())
			}
		})
	}
}

func TestGPUKeyDestination(t *testing.T) {
	const keyID = "7c20d5b9-4add-4716-834b-eaab7f39a908"
	secret := "ngpu_" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name      string
		collision bool
	}{
		{"missing output value", false},
		{"another process creates the destination", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			collision := tc.collision
			dest := "--json"
			args := []string{"gpu", "keys", "create", "runner", "--out", dest}
			if collision {
				dest = filepath.Join(t.TempDir(), "private.key")
				args = []string{"gpu", "keys", "create", "runner", "--out", dest, "--json"}
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !collision || r.Method != http.MethodPost || r.URL.Path != "/api/gpu/keys" {
					t.Error("unexpected request")
					return
				}
				if err := os.WriteFile(dest, []byte("original"), 0o600); err != nil {
					t.Error(err)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = fmt.Fprintf(w, `{"id":"%s","api_key":"%s"}`, keyID, secret)
			}))
			defer srv.Close()
			diagnostic := runFailedGPU(t, srv.URL, args)
			if strings.Contains(diagnostic.String(), secret) {
				t.Fatal("unexpected secret")
			}
			if !collision {
				if _, err := os.Lstat(dest); !os.IsNotExist(err) || json.Valid(diagnostic.Bytes()) || !strings.Contains(diagnostic.String(), "--out") {
					t.Fatal("missing --out value must fail without creating a key or enabling JSON")
				}
				return
			}
			var v struct{ Error, Message string }
			if json.Unmarshal(diagnostic.Bytes(), &v) != nil || v.Error != "key_not_saved" || !strings.Contains(v.Message, "revoke "+keyID) || strings.Contains(v.Message, dest) {
				t.Fatal("missing revoke ID or leaked key path")
			}
			contents, err := os.ReadFile(dest)
			if err != nil || string(contents) != "original" {
				t.Fatal("destination overwritten")
			}
			entries, err := os.ReadDir(filepath.Dir(dest))
			if err != nil || len(entries) != 1 {
				t.Fatal("temporary key file left behind")
			}
		})
	}
}

package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	storageToken     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	storageRM        = "storage rm " + gpuID
	storageConfirm   = " --confirm " + storageToken
	storageStatus    = `{"used_bytes":150,"reserved_bytes":200,"available_bytes":650,"limit_bytes":1000,"files":2,"reserved_files":1,"limit_files":128,"inputs":1,"limit_inputs":64,"input_bytes":512,"input_limit_bytes":12288,"slot_bytes":512,"incomplete":0,"limit_incomplete":8}`
	storageFile      = `{"id":"` + gpuID + `","job_id":"124dbbf0-e2f3-4ee7-903c-5318feeddffe","kind":"artifact","size_bytes":150,"created_at":"2026-12-27T12:05:00Z","expires_at":"2026-12-31T12:05:00Z","complete":true,"cleanable":true}`
	storageProtected = `{"id":"124dbbf0-e2f3-4ee7-903c-5318feeddffe","kind":"dataset","size_bytes":42,"created_at":"2026-12-27T12:00:00Z","expires_at":"2026-12-29T12:00:00Z","complete":true,"cleanable":false,"protected_reason":"active_job"}`
	storageItems     = `"count":1,"bytes":150,"files":[` + storageFile + `]`
	storagePreview   = `{"dry_run":true,"confirmation":"` + storageToken + `",` + storageItems + `}`
	storageDeleted   = `{"dry_run":false,` + storageItems + `}`
)

func TestGPUStorageCommands(t *testing.T) {
	for _, tc := range []struct {
		name, args, path, body, reply string
		want                          []string
	}{
		{"status", "storage status", "GET /status", "", storageStatus, []string{"150 bytes", "reserved 200 bytes", "available 650 bytes", "2/128", "1/64", "512 bytes", "12288 bytes", "0/8", "nan gpu storage ls"}},
		{"list", "storage ls", "GET /files", "", `{"files":[` + storageFile + "," + storageProtected + `]}`, []string{gpuID, "artifact", "124dbbf0-e2f3-4ee7-903c-5318feeddffe", "150 bytes", "2026-12-31T12:05:00Z", "cleanable", "protected", "active_job"}},
		{"checkpoint", "storage ls", "GET /files", "", `{"files":[` + strings.Replace(strings.Replace(storageFile, "artifact", "checkpoint", 1), `"cleanable":true`, `"cleanable":false`, 1) + `]}`, []string{"checkpoint", "manual rm only"}},
		{"no known expiry", "storage ls", "GET /files", "", `{"files":[` + strings.Replace(storageFile, `"2026-12-31T12:05:00Z"`, "null", 1) + `]}`, []string{"no known expiry"}},
		{"preview checkpoint", storageRM, "POST /rm", `{"id":"` + gpuID + `","dry_run":true}`, strings.Replace(strings.Replace(storagePreview, "artifact", "checkpoint", 1), `"cleanable":true`, `"cleanable":false`, 1), []string{"prevent recovery"}},
		{"empty", "storage ls", "GET /files", "", `{"files":[]}`, []string{"No stored files"}},
		{"preview one", "storage rm " + strings.ToUpper(gpuID), "POST /rm", `{"id":"` + gpuID + `","dry_run":true}`, storagePreview, []string{"Preview", "irreversible", "Save", "150 bytes", "nan gpu " + storageRM + storageConfirm}},
		{"remove one", storageRM + storageConfirm, "POST /rm", `{"id":"` + gpuID + `","dry_run":false,"confirm":"` + storageToken + `"}`, storageDeleted, []string{"Deleted", "150 bytes", "quota", "background"}},
		{"preview all", "storage clean", "POST /clean", `{"dry_run":true}`, storagePreview, []string{gpuID, "Preview", "irreversible", "across your account", "nan gpu storage clean" + storageConfirm}},
		{"explicit dry run", "storage clean --dry-run", "POST /clean", `{"dry_run":true}`, storagePreview, []string{"Preview", "150 bytes"}},
		{"none eligible", "storage clean", "POST /clean", `{"dry_run":true}`, `{"dry_run":true,"files":[],"count":0,"bytes":0}`, []string{"Nothing to clean"}},
		{"clean", "storage clean" + storageConfirm, "POST /clean", `{"dry_run":false,"confirm":"` + storageToken + `"}`, storageDeleted, []string{"Deleted", "150 bytes", gpuID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), "/api/gpu/storage") != tc.path || !strings.HasPrefix(r.URL.Path, "/api/gpu/storage/") || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
					t.Error("wrong route or credentials")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil || tc.body == "" && len(body) > 0 || tc.body != "" && (!sameGPUJSON(string(body), tc.body) || r.Header.Get("Content-Type") != "application/json") {
					t.Errorf("unexpected body %s", body)
				}
				_, _ = io.WriteString(w, strings.ReplaceAll(tc.reply, "{", `{"secret":"private",`))
			}
			out, err := runGPU(t, "session", serve, strings.Fields(tc.args)...)
			if err != nil || strings.Contains(out, "private") {
				t.Fatalf("out=%q err=%v", out, err)
			}
			wantAll(t, tc.name, out, tc.want...)
			out, err = runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) || calls.Load() != 2 {
				t.Fatalf("JSON %s err=%v calls=%d", out, err, calls.Load())
			}
		})
	}
}

func TestGPUStorageLocalValidation(t *testing.T) {
	reject := func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }
	for _, args := range []string{"storage rm", "storage rm ..", "storage rm 00000000-0000-0000-0000-000000000000", storageRM + " extra", "storage clean " + gpuID, "storage ls extra", "storage status --yes", "storage clean --yes", "storage clean --confirm=", "storage clean --confirm x", storageRM + " --confirm " + strings.ToUpper(storageToken), storageRM + " --dry-run" + storageConfirm, "storage clean --dry-run=false" + storageConfirm, "storage clean --dry-run=false", "storage clean" + storageConfirm + storageConfirm} {
		if out, err := runGPU(t, "session", reject, strings.Fields(args+" --json")...); err == nil || out != "" {
			t.Errorf("%s unexpectedly returned %q err=%v", args, out, err)
		}
	}
	t.Setenv("NAN_TOKEN", "nan_pat_test")
	if _, err := runGPU(t, "", reject, strings.Fields(storageRM+storageConfirm)...); err == nil || gpuFailure(err).Code != "not_logged_in" {
		t.Fatalf("expected login requirement, got %v", err)
	}
}

func TestGPUStorageRejectsInvalidReceipts(t *testing.T) {
	for _, tc := range []struct{ name, args, reply string }{
		{"missing status", "storage status", "{}"},
		{"missing field", "storage status", strings.Replace(storageStatus, `"incomplete":0,`, "", 1)},
		{"negative", "storage status", strings.Replace(storageStatus, "150", "-1", 1)},
		{"bad available", "storage status", strings.Replace(storageStatus, "650", "700", 1)},
		{"missing files", "storage ls", `{"files":null}`},
		{"duplicate key", "storage ls", `{"files":[],"files":[]}`},
		{"duplicate file", "storage ls", `{"files":[` + storageFile + "," + storageFile + `]}`},
		{"protected", storageRM, strings.Replace(storagePreview, storageFile, strings.Replace(storageProtected, "124dbbf0-e2f3-4ee7-903c-5318feeddffe", gpuID, 1), 1)},
		{"cleanable protected", "storage ls", `{"files":[` + strings.Replace(storageProtected, "false", "true", 1) + `]}`},
		{"bad complete", "storage ls", `{"files":[` + strings.Replace(storageProtected, `"complete":true,`, "", 1) + `]}`},
		{"negative size", "storage ls", `{"files":[` + strings.Replace(storageFile, "150", "-1", 1) + `]}`},
		{"missing dry_run", storageRM, strings.Replace(storagePreview, `"dry_run":true,`, "", 1)},
		{"wrong file", storageRM, strings.Replace(storagePreview, gpuID, "00000000-0000-4000-8000-000000000111", 1)},
		{"bad kind", storageRM, strings.Replace(storagePreview, "artifact", "private", 1)},
		{"bad job", storageRM, strings.Replace(storagePreview, "124dbbf0", "private", 1)},
		{"bad expiry", storageRM, strings.Replace(storagePreview, "2026-12-31", "private", 1)},
		{"bad reason", "storage ls", `{"files":[` + strings.Replace(storageProtected, "active_job", "private", 1) + `]}`},
		{"incomplete", storageRM, strings.Replace(storagePreview, `"complete":true`, `"complete":false`, 1)},
		{"no token", storageRM, strings.Replace(storagePreview, `"confirmation":"`+storageToken+`",`, "", 1)},
		{"bad token", storageRM, strings.Replace(storagePreview, storageToken, "private", 1)},
		{"empty rm", storageRM, `{"dry_run":true,"count":0,"bytes":0,"files":[]}`},
		{"bad count", storageRM, strings.Replace(storagePreview, `"count":1`, `"count":0`, 1)},
		{"bad bytes", storageRM, strings.Replace(storagePreview, "150", "12", 1)},
		{"checkpoint", "storage clean", strings.Replace(storagePreview, "artifact", "checkpoint", 1)},
		{"manual only", "storage clean", strings.Replace(storagePreview, `"cleanable":true`, `"cleanable":false`, 1)},
		{"unexpected deletion", "storage clean", storageDeleted},
		{"unexpected preview", storageRM + storageConfirm, storagePreview},
		{"unexpected token", "storage clean" + storageConfirm, strings.Replace(storagePreview, "true", "false", 1)},
		{"invalid JSON", "storage clean" + storageConfirm, "private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, diag := gpuRefusal(t, tc.args+" --json", 200, tc.reply)
			want := "invalid_storage_response"
			if strings.Contains(tc.args, "--confirm") || tc.name == "unexpected deletion" {
				want = "storage_outcome_unknown"
			}
			wantAll(t, tc.name, diag, want)
		})
	}
}

func TestGPUStorageResponseStatus(t *testing.T) {
	_, diag := gpuRefusal(t, storageRM+storageConfirm, 201, storageDeleted)
	wantAll(t, "unexpected HTTP status", diag, "storage_outcome_unknown")
	_, diag = gpuRefusal(t, "storage clean --json", 503, `{"error":"job_storage_unavailable","message":"private"}`)
	wantAll(t, "preview outage", diag, "job_storage_unavailable")
}

func TestGPUStorageErrors(t *testing.T) {
	for _, tc := range []struct {
		status     int
		code, hint string
	}{
		{400, "invalid_storage_request", "preview"},
		{409, "storage_selection_changed", "preview"},
		{409, "storage_file_protected", "nan gpu storage ls"},
		{404, "not_found", "nan gpu storage ls"},
		{503, "job_storage_unavailable", "nan gpu storage ls"},
		{408, "private", "nan gpu storage ls"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			human, diag := gpuRefusal(t, storageRM+storageConfirm+" --json", tc.status, `{"error":"`+tc.code+`","message":"private"}`)
			code := tc.code
			if tc.status >= 500 || tc.status == 408 {
				code = "storage_outcome_unknown"
			}
			wantAll(t, tc.code, human, tc.hint)
			wantAll(t, tc.code, diag, code, fmt.Sprint(tc.status))
		})
	}
}

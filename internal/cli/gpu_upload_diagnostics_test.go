package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestGPUUploadDiagnostics(t *testing.T) {
	t.Chdir(t.TempDir())
	const file = "private.jsonl"
	if err := os.WriteFile(file, []byte(`{"text":"private"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	const upload = "jobs upload " + file
	const expiry = "2026-12-29T19:02:03.123456Z"
	for _, tc := range []struct {
		name, args         string
		status             int
		sent, date         string
		reason, next, hint string
	}{
		{"datasets", upload, 409, `"dataset_limit"`, `"` + expiry + `"`, "dataset_limit", expiry, "24 shared slots"},
		{"datasets without expiry", upload + " --json", 409, `"dataset_limit"`, `null`, "dataset_limit", "", "64 unexpired inputs"},
		{"uploads", upload + " --json", 409, `"upload_limit"`, `null`, "upload_limit", "", "8 incomplete uploads"},
		{"files", upload, 409, `"file_limit"`, `"2026-12-29T19:02:03+00:00"`, "file_limit", "2026-12-29T19:02:03Z", "file limit"},
		{"bytes", upload, 409, `"storage_limit"`, `"private"`, "storage_limit", "", "128 GiB"},
		{"malformed date", upload, 409, `"upload_limit"`, `{"private":1}`, "upload_limit", "", "8 incomplete uploads"},
		{"invalid date", upload, 409, `"file_limit"`, `"2026-02-31T12:00:00Z"`, "file_limit", "", "file limit"},
		{"non UTC", upload, 409, `"file_limit"`, `"2026-12-29T19:02:03+01:00"`, "file_limit", "", "file limit"},
		{"unknown reason", upload, 409, `"private"`, `"` + expiry + `"`, "", "", "upload"},
		{"wrong reason type", upload, 409, `{"private":1}`, `"` + expiry + `"`, "", "", "upload"},
		{"legacy unavailable", upload + " --json", 503, `"dataset_limit"`, `"` + expiry + `"`, "", "", "quota"},
		{"another route", "jobs quote simulation --minutes 5", 409, `"dataset_limit"`, `"` + expiry + `"`, "", "", "128 GiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"error":"job_storage_unavailable","message":"private","failure_reason":%s,"next_expiry_at":%s,"new_hourly_micros":1,"new_max_cost_micros":2}`, tc.sent, tc.date)
			human, diag := gpuRefusal(t, tc.args, tc.status, body)
			var d map[string]any
			if err := json.Unmarshal([]byte(diag), &d); err != nil || d["error"] != "job_storage_unavailable" || d["status"] != float64(tc.status) || d["message"] != human || !strings.Contains(human, tc.hint) {
				t.Fatalf("unexpected upload diagnostic %s", diag)
			}
			for key, want := range map[string]string{"failure_reason": tc.reason, "next_expiry_at": tc.next} {
				if got, ok := d[key]; ok != (want != "") || ok && got != want {
					t.Errorf("unexpected %s in %s", key, diag)
				}
			}
			if strings.Contains(diag, "new_hourly") || strings.Contains(diag, "new_max") || tc.next == "" && strings.Contains(human, "2026-") {
				t.Errorf("unexpected details in %s", diag)
			}
			if tc.reason != "" {
				wantAll(t, "quota guidance", human, "nan gpu storage status", "nan gpu storage ls")
			}
			if tc.reason == "dataset_limit" {
				wantAll(t, "input limits", human, "24 shared slots of 512 MiB or 64 unexpired inputs",
					"dataset or program uses one slot", "Machine projects", "declared size", "up to one slot",
					"Wait for inputs to expire", "--data-id", "identical dataset", "more than three hours")
			}
			if tc.next != "" {
				wantAll(t, "expiry hint", human, tc.next, "not guaranteed")
			}
			if tc.status == 503 {
				wantAll(t, "legacy warning", human, "outage", "automatic retries")
			}
		})
	}
}

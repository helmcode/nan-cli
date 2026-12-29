package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestEditorQuote(t *testing.T) {
	sha := strings.Repeat("b", 64)
	caps := `{"unreal_editor":{"runtime":"unreal-editor-linux-v1","storage":"large-v1","sha256":"` + sha + `","bytes":123456789},` + largeCapsJSON[1:]
	caps = strings.Replace(caps, `"max_minutes":120`, `"max_minutes":480`, 1)
	quote := strings.Replace(strings.Replace(machineQuoteJSON, "pytorch-v1", "unreal-editor-linux-v1", 1), `"collection_seconds":600`, `"storage":"large-v1","collection_seconds":6516,"editor_sha256":"`+sha+`"`, 1)
	quote = strings.NewReplacer(`"minutes":120`, `"minutes":240`, `"max_micros":1252500`, `"max_micros":2152500`).Replace(quote)
	args := []string{"machines", "quote", gpuID, "--minutes", "240", "--runtime", "unreal-editor-linux-v1", "--storage", "large-v1", "--editor-sha256", sha, "--json"}
	short := append([]string(nil), args...)
	short[4] = "172"
	for _, bad := range [][]string{short, args[:9], append(append([]string{}, args[:8]...), "medium-v1", "--editor-sha256", sha), append(append([]string{}, args[:6]...), "unreal-linux-v1", "--storage", "large-v1", "--editor-sha256", sha)} {
		if _, err := runGPU(t, "session", machineNoRequest(t), bad...); err == nil {
			t.Error("accepted invalid editor flags")
		}
	}
	for _, tc := range []struct {
		name, caps, quote string
		wantPost, success bool
	}{
		{"ok", caps, quote, true, true},
		{"legacy", largeCapsJSON, quote, false, false},
		{"wrong_engine", strings.Replace(caps, sha, gpuIsolatedBundleSHA, 1), quote, false, false},
		{"wrong_storage", strings.Replace(caps, "large-v1", "medium-v1", 1), quote, false, false},
		{"wrong_quote", caps, strings.Replace(quote, sha, gpuIsolatedBundleSHA, 1), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == machineAPI+"/capabilities" {
					_, _ = io.WriteString(w, tc.caps)
					return
				}
				raw, _ := io.ReadAll(r.Body)
				want := fmt.Sprintf(`{"project_id":"%s","minutes":240,"runtime":"unreal-editor-linux-v1","storage":"large-v1","editor_sha256":"%s"}`, gpuID, sha)
				if !tc.wantPost || r.Method != "POST" || r.URL.Path != machineAPI+"/quote" || !sameGPUJSON(string(raw), want) {
					t.Error("unexpected request")
				}
				_, _ = io.WriteString(w, tc.quote)
			}, args...)
			if (err == nil) != tc.success || tc.success && !sameGPUJSON(out, quote) {
				t.Fatalf("quote %s %v", out, err)
			}
		})
	}
}

func TestEditorQuotePlanningGuidance(t *testing.T) {
	sha := strings.Repeat("b", 64)
	caps := strings.Replace(`{"unreal_editor":{"runtime":"unreal-editor-linux-v1","storage":"large-v1","sha256":"`+sha+`","bytes":123456789},`+largeCapsJSON[1:], `"max_minutes":120`, `"max_minutes":480`, 1)
	quote := strings.NewReplacer("pytorch-v1", "unreal-editor-linux-v1", `"collection_seconds":600`, `"storage":"large-v1","collection_seconds":6516,"editor_sha256":"`+sha+`"`, `"minutes":120`, `"minutes":240`, `"max_micros":1252500`, `"max_micros":2152500`).Replace(machineQuoteJSON)
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == machineAPI+"/capabilities" {
			_, _ = io.WriteString(w, caps)
			return
		}
		_, _ = io.WriteString(w, quote)
	}, "machines", "quote", gpuID, "--minutes", "240", "--runtime", "unreal-editor-linux-v1", "--storage", "large-v1", "--editor-sha256", sha)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "editor planning", out, "3,600 seconds", "editor-pack", "no checkpoint")
	if strings.Contains(out, "at least 60 seconds") {
		t.Fatal("wrong reserve for Unreal Editor")
	}
}

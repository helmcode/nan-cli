package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func costFile(t *testing.T, data string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestGPUComparisonCost(t *testing.T) {
	raw := pairedSummary(t)
	var summary compareSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	settled := fmt.Sprintf(`{"rental_id":%q,"comparison_id":%q,"endpoint_id":%q,"status":"settled","currency":"EUR","requests":4,"rental_requests":4,"cost_micros":123457,"unknown":"private"}`, cmpVariant, summary.ComparisonID, cmpBase)
	file := costFile(t, raw)
	run := func(file, body string, asJSON bool) string {
		t.Helper()
		cmd := []string{"comparison-cost", "--summary", file}
		if asJSON {
			cmd = append(cmd, "--json")
		}
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.RequestURI() != "/api/gpu/comparisons/"+cmpVariant+"/cost?comparison_id="+summary.ComparisonID || r.Header.Get("Authorization") != "Bearer session" || r.ContentLength != 0 || r.Header.Get("X-NaN-Comparison-ID") != "" {
				t.Error("unsafe query")
			}
			_, _ = io.WriteString(w, body)
		}, cmd...)
		if err != nil || strings.Contains(out, "private") {
			t.Fatalf("%v %s", err, out)
		}
		return out
	}
	out := run(file, settled, true)
	var got map[string]any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	for label, want := range map[string]string{"average_per_valid": `{"numerator_micros":123457,"denominator":4}`, "average_per_100_valid": `{"numerator_micros":12345700,"denominator":4}`, "average_per_pair": `{"numerator_micros":123457,"denominator":2}`} {
		b, _ := json.Marshal(got[label])
		if !sameGPUJSON(string(b), want) {
			t.Errorf("missing exact %s in %s", label, out)
		}
	}
	wantAll(t, "whole rental", run(file, settled, false), "0,123457 €", "startup", "release", "average")
	for _, status := range []string{"pending", "shared", "settled"} {
		body := strings.Replace(settled, "settled", status, 1)
		if status != "settled" {
			body = strings.Replace(body, "123457", "null", 1)
		}
		if status == "shared" {
			body = strings.Replace(body, `rental_requests":4`, `rental_requests":6`, 1)
		}
		if status == "settled" {
			body = strings.ReplaceAll(body, `requests":4`, `requests":2`)
		}
		wantAll(t, status, run(file, body, true), status, `"average_per_valid": null`, `"average_per_100_valid": null`, `"average_per_pair": null`)
	}
	partial := summary
	partial.Status = "partial"
	partial.ValidPairs, partial.ScoredPairs = 1, 1
	partial.Variant.Valid, partial.Variant.Scored, partial.Variant.Passed = 1, 1, 1
	partial.Variant.Outcomes = map[string]int{"empty": 1, "valid": 1}
	encoded, _ := json.Marshal(partial)
	wantAll(t, "partial", run(costFile(t, string(encoded)), settled, true), `"average_per_valid": null`)

	for _, change := range [][2]string{{cmpVariant, cmpBase}, {summary.ComparisonID, cmpBase}, {cmpBase, cmpVariant}, {"EUR", "USD"}, {"settled", "private"}, {"123457", "null"}, {"123457", "-1"}, {"123457", "9223372036854775807"}, {`,"requests":4`, ""}, {`"requests":4`, `"requests":null`}, {`"requests":4`, `"requests":5`}, {`"requests":4`, `"requests":4,"requests":4`}, {"settled", "pending"}} {
		body := strings.Replace(settled, change[0], change[1], 1)
		gpuRefusal(t, "comparison-cost --summary "+file+" --json", 200, body)
	}
}

func TestGPUComparisonCostRejectsBadSummary(t *testing.T) {
	raw := pairedSummary(t)
	var summary compareSummary
	if err := json.Unmarshal([]byte(raw), &summary); err != nil {
		t.Fatal(err)
	}
	noNetwork := func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }
	file := costFile(t, raw)
	if out, err := runGPU(t, "", noNetwork, "comparison-cost", "--summary", file); err == nil || out != "" {
		t.Error("missing session")
	}
	for _, change := range [][2]string{
		{cmpVariant, "../private"},
		{cmpVariant, cmpBase},
		{pairBaseRevision, pairAdapterRevision},
		{pairAdapterRevision, "bad"},
		{summary.ComparisonID, "private"},
		{pairModel + ":base", pairModel},
		{`"paired": true`, `"paired": false`},
		{`"cases": 2`, `"cases": 0`},
		{`"valid_pairs": 2`, `"valid_pairs": 1`},
		{`"valid": 2`, `"valid": 1`},
		{`"schema_version": 1`, `"schema_version": 2`},
		{"{", `{"paired":true,`},
		{"{", `{"PAIRED":true,`},
		{"{", strings.Repeat(" ", 1<<20) + "{"},
	} {
		modified := strings.Replace(raw, change[0], change[1], 1)
		out, err := runGPU(t, "session", noNetwork, "comparison-cost", "--summary", costFile(t, modified), "--json")
		if modified == raw || out != "" || err == nil || strings.Contains(err.Error(), "private") {
			t.Errorf("bad summary accepted %q: %v", change[0], err)
		}
	}
}

func TestGPUComparisonCostAfterStop(t *testing.T) {
	o := pairOptions(t)
	calls := 0
	raw, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return cmpHTTP(200, pairCatalog), nil
		}
		calls++
		switch calls {
		case 1:
			return pairReply(1, pairModel+":base"), nil
		case 2:
			return pairReply(2, pairModel), nil
		default:
			return cmpHTTP(503, "private"), nil
		}
	})
	var s compareSummary
	if err != nil || calls != 3 || json.Unmarshal([]byte(raw), &s) != nil || s.Status != "stopped" || s.StopReason != "endpoint_unavailable" || s.ValidPairs != 1 {
		t.Fatalf("did not stop after one pair %s %v", raw, err)
	}
	out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"rental_id":%q,"comparison_id":%q,"endpoint_id":%q,"status":"settled","currency":"EUR","requests":2,"rental_requests":2,"cost_micros":123457}`, cmpVariant, s.ComparisonID, cmpBase)
	}, "comparison-cost", "--summary", costFile(t, raw), "--json")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "stopped", out, `"cost_micros": 123457`, `"average_per_valid": null`, `"average_per_100_valid": null`, `"average_per_pair": null`)
}

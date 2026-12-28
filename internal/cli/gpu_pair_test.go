package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

const (
	pairBaseRevision    = "1111111111111111111111111111111111111111"
	pairAdapterRevision = "2222222222222222222222222222222222222222"
	pairModel           = "dedicated/" + cmpBase
	pairCatalog         = `{"data":[{"id":"` + pairModel + `"}]}`
	pairCases           = cmpCase + "\n" + `{"id":"two","messages":[{"role":"user","content":"test question"}],"exact":"yes"}`
)

func TestGPULoRAJob(t *testing.T) {
	const info = `{"model":"test/model","inference_engine":"vllm","lora":{"model":"_nan--jobs/` + gpuID + `","revision":"` + pairAdapterRevision + `"}}`
	offer := `{"id":"` + gpuID + `","max_cost_micros":100,` + info[1:]
	wrap := func(offers string) string { return `{"currency":"eur","quotes":[` + offers + `]}` }
	for _, tc := range []struct{ command, path, body, response string }{
		{"check test/model", "/api/gpu/model-info", `{"model":"test/model","lora":"job:` + gpuID + `"}`, info},
		{"quote test/model --minutes 5", "/api/gpu/quotes?regions=2", `{"model":"test/model","lora":"job:` + gpuID + `","minutes":5,"currency":"eur","billing_mode":"allocation"}`, wrap(offer)},
	} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || r.URL.RequestURI() != tc.path || !sameGPUJSON(string(b), tc.body) {
				t.Errorf("wrong request %s %s", r.URL, b)
			}
			_, _ = io.WriteString(w, tc.response)
		}, strings.Fields(tc.command+" --lora-job "+strings.ToUpper(gpuID)+" --json")...)
		if err != nil || !sameGPUJSON(out, tc.response) {
			t.Fatalf("%v %s", err, out)
		}
	}
	for _, response := range []string{
		strings.Replace(info, gpuID, cmpVariant, 1), strings.Replace(info, pairAdapterRevision, "private", 1), strings.Replace(info, "vllm", "transformers", 1), strings.Replace(info, "_nan--jobs/", "user/", 1), strings.Replace(info, pairAdapterRevision, "", 1),
	} {
		_, diag := gpuRefusal(t, "check test/model --lora-job "+gpuID, 200, response)
		wantAll(t, "job substitution", diag, "engine_mismatch")
	}
	gpuRefusal(t, "quote test/model --lora-job "+gpuID+" --minutes 5", 200, wrap(offer+","+strings.Replace(offer, pairAdapterRevision, pairBaseRevision, 1)))
}

func TestGPUComparePairedArguments(t *testing.T) {
	for _, args := range []string{
		"check test/model --lora-job bad",
		"check test/model --lora-job " + gpuID + " --lora test/adapter",
		"quote test/model --lora-job " + gpuID + " --engine transformers --minutes 5",
		"check test/model:Q4_K_M --lora-job " + gpuID,
		"compare --paired " + gpuID + " --variant " + cmpVariant, "compare --paired " + gpuID + " --base=", "compare --paired=", "compare --paired invalid",
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
		if err == nil || out != "" || strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("%s %q %v", args, out, err)
		}
	}
}

func pairOptions(t *testing.T) compareOptions {
	t.Helper()
	o := cmpSetup(t, pairCases)
	o.Base, o.Variant, o.Paired = "", "", cmpBase
	return o
}

func pairReply(i int, model string) *http.Response {
	return pairReplyWithAnswer(i, model, "yes")
}

func pairReplyWithAnswer(i int, model, answer string) *http.Response {
	response := cmpReply(model, answer, "stop")
	h := response.Header
	h.Set("X-NaN-Model-Revision", pairBaseRevision)
	h.Set("X-NaN-Engine", "vllm")
	h.Set("X-NaN-Rental-ID", cmpVariant)
	h.Set("X-NaN-Execution-ID", fmt.Sprintf("b1234567-0000-4000-8000-%012d", i))
	h.Set("X-NaN-Variant", "base")
	if i%2 == 0 {
		h.Set("X-NaN-Variant", "adapter")
		h.Set("X-NaN-Adapter-Revision", pairAdapterRevision)
	}
	h.Set("X-Untrusted", "INTERNAL")
	return response
}

func pairedSummary(t *testing.T) string {
	t.Helper()
	o := pairOptions(t)
	var comparison string
	n := 0
	out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
		id := r.Header.Get("X-NaN-Comparison-ID")
		if r.Method == "GET" {
			if id != "" {
				t.Error("comparison header on listing")
			}
			return cmpHTTP(200, pairCatalog), nil
		}
		if comparison == "" {
			comparison = id
		}
		if !validGPUID(id) || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) || id != comparison {
			t.Error("not a stable UUIDv4")
		}
		n++
		model := pairModel
		if n%2 == 1 {
			model += ":base"
		}
		body, _ := io.ReadAll(r.Body)
		if !sameGPUJSON(string(body), fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"test question"}],"max_tokens":512,"temperature":0}`, model)) {
			t.Errorf("unexpected paired body %s", body)
		}
		return pairReply(n, model), nil
	})
	if err != nil || n != 4 {
		t.Fatalf("calls=%d %v", n, err)
	}
	report := cmpReport(t, o)
	var summary compareSummary
	if json.Unmarshal([]byte(out), &summary) != nil || summary.ValidPairs != 2 || summary.Base.Passed != 2 || summary.Variant.Passed != 2 {
		t.Fatal(out)
	}
	for _, doc := range []string{report, out} {
		wantAll(t, "paired", doc, comparison, pairModel+":base", pairAdapterRevision, pairBaseRevision, cmpVariant, `"paired"`, `"selector"`)
		for _, bad := range []string{"INTERNAL", "ngpu_", "yes", "test question", "execution_ids"} {
			if strings.Contains(doc, bad) {
				t.Errorf("private field %s", bad)
			}
		}
	}
	if strings.Contains(out, "execution_id") || strings.Count(report, "execution_id") != 4 || strings.Count(report, `"endpoint_id":"`+cmpBase) != 4 {
		t.Fatal("wrong execution or endpoint scope")
	}
	return out
}

func TestGPUComparePaired(t *testing.T) {
	var first, second compareSummary
	if json.Unmarshal([]byte(pairedSummary(t)), &first) != nil || json.Unmarshal([]byte(pairedSummary(t)), &second) != nil || first.ComparisonID == second.ComparisonID {
		t.Fatal("comparison identifier reused")
	}
}

func TestGPUComparePairedRefusesMismatch(t *testing.T) {
	for _, tc := range []struct {
		n           int
		name, value string
	}{
		{1, "X-NaN-Variant", "adapter"},
		{2, "X-NaN-Variant", "base"},
		{1, "X-NaN-Adapter-Revision", pairAdapterRevision},
		{2, "X-NaN-Adapter-Revision", ""},
		{4, "X-NaN-Adapter-Revision", pairBaseRevision},
		{1, "X-NaN-Rental-ID", ""},
		{3, "X-NaN-Rental-ID", gpuID},
		{1, "X-NaN-Engine", "private"},
		{1, "X-NaN-Model-Revision", "private"},
		{2, "X-NaN-Model-Revision", pairAdapterRevision},
		{1, "X-NaN-Execution-ID", ""},
		{3, "X-NaN-Execution-ID", "b1234567-0000-4000-8000-000000000001"},
		{1, "duplicate", ""},
		{1, "model", ""},
		{1, "model alias", ""},
	} {
		t.Run(fmt.Sprintf("%d-%s", tc.n, tc.name), func(t *testing.T) {
			o := pairOptions(t)
			n := 0
			out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" {
					return cmpHTTP(200, pairCatalog), nil
				}
				n++
				m := pairModel
				if n%2 == 1 && tc.name != "model" {
					m += ":base"
				}
				response := pairReply(n, m)
				if n == tc.n {
					switch {
					case tc.name == "model alias":
						response.Body = io.NopCloser(strings.NewReader(`{"model":"private","MODEL":"` + m + `","choices":[{"finish_reason":"stop","message":{"content":"yes"}}]}`))
					case tc.name == "duplicate":
						response.Header.Add("X-NaN-Engine", "vllm")
					case tc.value == "":
						response.Header.Del(tc.name)
					default:
						response.Header.Set(tc.name, tc.value)
					}
				}
				return response, nil
			})
			if _, statErr := os.Stat(o.Out); err == nil || out != "" || n != tc.n || !os.IsNotExist(statErr) {
				t.Fatalf("calls=%d %q %v", n, out, err)
			}
			d, _ := json.Marshal(gpuFailure(err))
			wantAll(t, "evidence", string(d), "comparison_evidence_mismatch")
			if strings.Contains(err.Error()+string(d), "private") {
				t.Error("unsafe evidence")
			}
		})
	}
}

func TestGPULoRAJobDiagnostics(t *testing.T) {
	for code, hint := range map[string]string{"lora_unavailable": "finetune", "lora_mismatch": "base model"} {
		human, diag := gpuRefusal(t, "check test/model --lora-job "+gpuID, 422, `{"error":"`+code+`","message":"private"}`)
		wantAll(t, code, human, hint)
		wantAll(t, code, diag, code, hint)
	}
}

func TestGPUComparePairedStops(t *testing.T) {
	for _, status := range []int{400, 401, 503} {
		o := pairOptions(t)
		calls := 0
		out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
			if r.Method == "GET" {
				return cmpHTTP(200, pairCatalog), nil
			}
			calls++
			return cmpHTTP(status, "private"), nil
		})
		if calls != 1 || strings.Contains(out, "private") {
			t.Errorf("status=%d calls=%d", status, calls)
		}
		if status == 400 {
			if err == nil || out != "" {
				t.Fatal("must reject incompatible endpoint")
			}
			wantAll(t, "incompatible", err.Error(), "single-GPU", "prefix caching")
		} else if err != nil || !strings.Contains(out, "endpoint_unavailable") {
			t.Fatalf("%v %s", err, out)
		}
	}
}

func TestGPUFinetuneRevision(t *testing.T) {
	const base = "jobs quote finetune owner/model --minutes 5 --data-id " + gpuID
	const args = base + " --revision " + pairBaseRevision
	const offer = `{"id":"` + gpuID + `","model":"owner/model","revision":"` + pairBaseRevision + `","job":{"kind":"finetune"},"max_cost_micros":123}`
	const body = `{"model":"owner/model","revision":"` + pairBaseRevision + `","minutes":5,"billing_mode":"allocation","currency":"eur","job":{"kind":"finetune","data_id":"` + gpuID + `"}}`
	wrap := func(offers string) string { return `{"currency":"eur","quotes":[` + offers + `]}` }
	for _, format := range []string{"", " --json"} {
		out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			if r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/jobs/quotes?regions=2" || !sameGPUJSON(string(b), body) {
				t.Errorf("wrong job %s, %q", r.URL, b)
			}
			_, _ = io.WriteString(w, wrap(offer))
		}, strings.Fields(args+format)...)
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, "pinned", out, pairBaseRevision)
	}
	for _, bad := range []string{
		strings.Replace(offer, pairBaseRevision, pairAdapterRevision, 1),
		strings.Replace(offer, `"revision"`, `"other"`, 1),
		strings.Replace(offer, "owner/model", "other/model", 1),
		strings.Replace(offer, "finetune", "train", 1),
		offer + "," + strings.Replace(offer, pairBaseRevision, "private", 1),
	} {
		_, diag := gpuRefusal(t, args+" --json", 200, wrap(bad))
		wantAll(t, "revision mismatch", diag, "revision_mismatch")
	}
	for _, cmd := range []string{
		base + " --revision=", base + " --revision main", base + " --revision " + strings.Repeat("a", 64),
		strings.Replace(args, "finetune", "train", 1), strings.Replace(args, "finetune", "abliterate", 1),
		"jobs quote simulation --minutes 5 --revision " + pairBaseRevision,
		"jobs quote finetune --resume-from " + gpuID + " --minutes 5 --revision " + pairBaseRevision,
	} {
		out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(cmd)...)
		if err == nil || out != "" {
			t.Fatalf("%s %q %v", cmd, out, err)
		}
	}
}

func TestGPUComparePairedPartialReport(t *testing.T) {
	for _, tc := range []struct {
		when   int
		status int
		reason string
	}{{1, 400, "comparison_incompatible"}, {2, 200, "comparison_response_unreadable"}, {3, 400, "request_rejected"}, {4, 400, "request_rejected"}, {3, 200, "response_unreadable"}} {
		o := cmpSetup(t, strings.ReplaceAll(pairCases+"\n"+strings.Replace(cmpCase, "one", "third", 1), `"messages":`, `"task":"PRIVATE","messages":`))
		o.Base, o.Variant, o.Paired = "", "", cmpBase
		calls := 0
		var id string
		out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
			if r.Method == "GET" {
				return cmpHTTP(200, pairCatalog), nil
			}
			id = r.Header.Get("X-NaN-Comparison-ID")
			calls++
			if calls == tc.when {
				return cmpHTTP(tc.status, "PRIVATE"), nil
			}
			if calls%2 == 1 {
				return pairReply(calls, pairModel+":base"), nil
			}
			return pairReply(calls, pairModel), nil
		})
		if calls != tc.when || strings.Contains(out, "PRIVATE") {
			t.Errorf("calls=%d, expected %d and no private data", calls, tc.when)
		}
		if tc.when <= 2 {
			if _, fileErr := os.Stat(o.Out); err == nil || out != "" || !os.IsNotExist(fileErr) {
				t.Errorf("unverified result %s %v", out, err)
				continue
			}
			d, _ := json.Marshal(gpuFailure(err))
			wantAll(t, "early error", string(d), id, tc.reason, "row 1")
			if strings.Contains(string(d), "PRIVATE") {
				t.Error("private input echoed")
			}
			continue
		}
		var summary compareSummary
		if err != nil || json.Unmarshal([]byte(out), &summary) != nil || summary.Status != "stopped" || summary.ValidPairs != 1 || summary.StopReason != tc.reason || summary.ComparisonID != id || summary.Skipped != 1 || !summary.validForCost() {
			t.Errorf("incomplete report %s %v", out, err)
			continue
		}
		report := cmpReport(t, o)
		if strings.Count(report, "\n") != 3 || !strings.Contains(report, `"status":"skipped"`) {
			t.Error("lost partial report")
		}
	}
}

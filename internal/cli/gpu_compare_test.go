package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGPUCompareCommand(t *testing.T) {
	cmd, _, err := newGPUCmd(nil).Find([]string{"compare"})
	if err != nil || cmd.Name() != "compare" || !LocalOnly(cmd) || !strings.Contains(cmd.Long, "messages") {
		t.Fatal("compare must skip unrelated telemetry and disclose exactly what is sent")
	}
}

const (
	cmpBase    = "7c20d5b9-4add-4716-834b-eaab7f39a908"
	cmpVariant = "7c20d5b9-4add-4716-834b-eaab7f39a909"
	cmpCase    = `{"id":"one","messages":[{"role":"user","content":"test question"}],"exact":"yes"}`
	cmpModels  = `{"object":"list","data":[{"id":"dedicated/` + cmpBase + `"},{"id":"dedicated/` + cmpVariant + `"}]}`
)

type cmpTransport func(*http.Request) (*http.Response, error)

func (fn cmpTransport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }
func cmpHTTP(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

func cmpSetup(t *testing.T, data string) compareOptions {
	t.Helper()
	dir := t.TempDir()
	o := compareOptions{Base: cmpBase, Variant: cmpVariant, Input: filepath.Join(dir, "input"), KeyFile: filepath.Join(dir, "key"), Out: filepath.Join(dir, "report"), Send: true, MaxTokens: 512, MaxFailures: 3, Timeout: time.Minute, Duration: time.Minute}
	for file, body := range map[string]string{o.Input: data, o.KeyFile: "ngpu_" + strings.Repeat("a", 64) + "\n"} {
		if err := os.WriteFile(file, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

func cmpRun(t *testing.T, o compareOptions, rt cmpTransport) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := o.run(t.Context(), &Printer{out: &out, errOut: &out, asJSON: true}, rt)
	return out.String(), err
}

func cmpReport(t *testing.T, o compareOptions) string {
	t.Helper()
	data, err := os.ReadFile(o.Out)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(o.Out)
	if err != nil || info.Mode().Perm()&0o077 != 0 {
		t.Fatal("report must be private")
	}
	return string(data)
}

func cmpReply(model, content, finish string) *http.Response {
	body, _ := json.Marshal(content)
	return cmpHTTP(200, fmt.Sprintf(`{"model":%q,"choices":[{"finish_reason":%q,"message":{"content":%s,"reasoning_content":"INTERNAL","reasoning":"INTERNAL"}}],"usage":{"prompt_tokens":12,"completion_tokens":8},"unknown":"INTERNAL"}`, model, finish, body))
}

func TestGPUCompareScore(t *testing.T) {
	for _, tc := range []struct {
		rules, answer string
		pass          bool
	}{
		{`"exact":"answer"`, "answer", true},
		{`"exact":"answer"`, " answer", false},
		{`"fields":{"ok":true,"nested":[1,"two"],"extra":null}`, `{"nested":[1,"two"],"ok":true,"extra":null,"x":1}`, true},
		{`"fields":{"ok":null}`, `{}`, false},
		{`"fields":{"n":9007199254740993}`, `{"n":9007199254740992}`, false},
		{`"fields":{"n":2}`, `{"n":1,"n":2}`, false},
		{`"fields":{"n":2}`, `{"n":2} trailing`, false},
		{`"citations":["Case","Article 5"],"exclude":["Secret"]`, "Case Article 5", true},
		{`"citations":["Case","Article 5"]`, "case Article 5", false},
		{`"citations":["Case"],"exclude":["Secret"]`, "Case Secret", false},
	} {
		rows, err := compareRead([]byte(`{"id":"a","messages":[{"role":"user","content":"q"}],` + tc.rules + `}`))
		if err != nil {
			t.Fatal(err)
		}
		score := rows[0].score(tc.answer)
		if score.Pass == nil || *score.Pass != tc.pass {
			t.Errorf("%s unexpected score %+v", tc.rules, score)
		}
	}
}

func TestGPUComparePrivate(t *testing.T) {
	o := cmpSetup(t, cmpCase+"\n"+`{"id":"two","task":"math","messages":[{"role":"user","content":"test question"}],"fields":{"score":1},"citations":["score"],"exclude":["private"]}`+"\n")
	var calls atomic.Int32
	rt := func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "api.nan.builders" || r.Header.Get("Authorization") != "Bearer ngpu_"+strings.Repeat("a", 64) {
			t.Error("wrong credential destination")
		}
		if r.Method == "GET" && r.URL.Path == "/dedicated/v1/models" {
			return cmpHTTP(200, cmpModels), nil
		}
		if r.Method != "POST" || r.URL.Path != "/dedicated/v1/chat/completions" {
			t.Error("unexpected request")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		model, _ := body["model"].(string)
		raw, _ := json.Marshal(body)
		if !sameGPUJSON(string(raw), fmt.Sprintf(`{"messages":[{"role":"user","content":"test question"}],"model":%q,"max_tokens":512,"temperature":0}`, model)) {
			t.Error("grading material leaked or generation parameters changed")
		}
		answer := "yes"
		if calls.Add(1) > 2 {
			answer = `{"score":1}`
		}
		if model == "dedicated/"+cmpVariant {
			answer = "no"
		} else if model != "dedicated/"+cmpBase {
			t.Error("unknown selector")
		}
		return cmpReply(model, answer, "stop"), nil
	}
	out, err := cmpRun(t, o, rt)
	if err != nil {
		t.Fatal(err)
	}
	report := cmpReport(t, o)
	for _, bad := range []string{"test question", "yes", "INTERNAL", "ngpu_", "private", `"answer":`} {
		if strings.Contains(report+out, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	var s compareSummary
	if err := json.Unmarshal([]byte(out), &s); err != nil || calls.Load() != 4 || s.ValidPairs != 2 || s.Losses != 2 || s.Base.Passed != 2 || s.Variant.Passed != 0 || s.Base.PromptTokens != 24 || s.Status != "complete" || len(strings.Split(strings.TrimSpace(report), "\n")) != 2 {
		t.Fatalf("bad summary %s %v", out, err)
	}
	for _, needle := range []string{`"cost_per_100_valid_micros": null`, `"effective_parameters": null`, `"adapter_fingerprint": null`, `"engine_version": null`, `"base_revision": null`} {
		if !strings.Contains(out, needle) {
			t.Errorf("unknown %s missing", needle)
		}
	}
}

func TestGPUCompareFailsClosed(t *testing.T) {
	noNetwork := func(_ *http.Request) (*http.Response, error) {
		t.Error("unexpected network request")
		return nil, io.EOF
	}
	for _, data := range []string{"", cmpCase + "\n" + cmpCase, cmpCase + "\n" + `{"id":"sensitive"}`, strings.Replace(cmpCase, `"id":`, `"id":"bad","id":`, 1), strings.Replace(cmpCase, "test question", "ngpu_"+strings.Repeat("a", 64), 1), strings.Replace(cmpCase, "exact", "exe", 1), strings.Replace(cmpCase, "user", "tool", 1), strings.Replace(cmpCase, `"yes"`, `null`, 1)} {
		o := cmpSetup(t, data)
		if out, err := cmpRun(t, o, noNetwork); err == nil || out != "" || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("unsafe failure %v %q", err, out)
		}
	}
	for _, change := range []func(*compareOptions){
		func(o *compareOptions) { o.Send = false }, func(o *compareOptions) { o.Variant = o.Base }, func(o *compareOptions) { o.Base = "https://invalid" }, func(o *compareOptions) { o.Out = o.KeyFile }, func(o *compareOptions) { o.Out = ""; o.Answers = true }, func(o *compareOptions) { o.Timeout = 0 }, func(o *compareOptions) { o.MaxTokens = 0 }, func(o *compareOptions) { o.Duration = 0 }, func(o *compareOptions) { o.MaxFailures = 0 }, func(o *compareOptions) {
			if err := os.Chmod(o.KeyFile, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		o := cmpSetup(t, cmpCase)
		change(&o)
		if out, err := cmpRun(t, o, noNetwork); err == nil || out != "" || strings.Contains(err.Error(), filepath.Dir(o.KeyFile)) {
			t.Errorf("unsafe failure %v %q", err, out)
		}
	}
}

func TestGPUComparePartial(t *testing.T) {
	examples := make([]string, 0, 5)
	for _, id := range []string{"one", "two", "three", "four", "five"} {
		examples = append(examples, strings.Replace(cmpCase, "one", id, 1))
	}
	o := cmpSetup(t, strings.Join(examples, "\n"))
	o.Answers = true
	var calls atomic.Int32
	out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return cmpHTTP(200, cmpModels), nil
		}
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		n := calls.Add(1)
		if req.Model == "dedicated/"+cmpVariant {
			return cmpReply(req.Model, "final answer", "stop"), nil
		}
		switch {
		case n <= 2:
			return cmpHTTP(502, `{"error":"INTERNAL"}`), nil
		case n <= 4:
			return cmpReply(req.Model, " ", "stop"), nil
		default:
			return cmpReply(req.Model, "partial", "length"), nil
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	report := cmpReport(t, o)
	var s compareSummary
	if json.Unmarshal([]byte(out), &s) != nil || s.Status != "stopped" || s.StopReason != "failure_limit" || s.ValidPairs != 0 || calls.Load() != 6 || strings.Count(report, "\n") != 5 || strings.Contains(out, "final answer") || strings.Contains(report, "INTERNAL") {
		t.Fatalf("invalid report %s %s", out, report)
	}
	for _, what := range []string{"http_error", "empty", "truncated", "skipped", "final answer", `"http_status":502`} {
		if !strings.Contains(report, what) {
			t.Errorf("missing %s", what)
		}
	}
}

func TestGPUCompareAccess(t *testing.T) {
	for _, mode := range []string{"redirect", "not_listed", "deadline"} {
		o := cmpSetup(t, cmpCase)
		var calls atomic.Int32
		out, err := cmpRun(t, o, func(_ *http.Request) (*http.Response, error) {
			calls.Add(1)
			if mode == "not_listed" {
				return cmpHTTP(200, strings.Replace(cmpModels, cmpVariant, cmpBase, 1)), nil
			}
			if mode == "deadline" {
				return nil, context.DeadlineExceeded
			}
			resp := cmpHTTP(307, "")
			resp.Header.Set("Location", "https://api.nan.builders/elsewhere")
			return resp, nil
		})
		if calls.Load() != 1 || out != "" || err == nil {
			t.Errorf("unsafe preflight %s: %s %v", mode, out, err)
		}
		if _, err := os.Stat(o.Out); !os.IsNotExist(err) {
			t.Error("report published after failed preflight")
		}
	}
}

func TestGPUCompareWithholdSensitiveOutput(t *testing.T) {
	o := cmpSetup(t, cmpCase)
	o.Answers = true
	out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return cmpHTTP(200, cmpModels), nil
		}
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "dedicated/"+cmpBase {
			return cmpReply(req.Model, "<think>INTERNAL</think> final", "stop"), nil
		}
		return cmpReply(req.Model, "Bearer INTERNAL", "stop"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	report := cmpReport(t, o)
	if strings.Contains(report+out, "INTERNAL") || strings.Count(report, `"answer_withheld":true`) != 2 {
		t.Error("private text leaked into report")
	}
}

func TestGPUCompareUnscored(t *testing.T) {
	const row = `{"id":"one","task":"sensitive","messages":[{"role":"user","content":"question"}]}`
	o := cmpSetup(t, row+"\n"+strings.Replace(row, "one", "two", 1))
	o.Out = ""
	out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return cmpHTTP(200, cmpModels), nil
		}
		var req struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		return cmpReply(req.Model, "final", "stop"), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Tasks []struct {
			Cases  int
			Scored int `json:"scored_pairs"`
		} `json:"by_task"`
	}
	if json.Unmarshal([]byte(out), &summary) != nil || strings.Contains(out, "sensitive") || len(summary.Tasks) != 1 || summary.Tasks[0].Cases != 2 || summary.Tasks[0].Scored != 0 {
		t.Errorf("unscored task is invalid %s", out)
	}
}

func TestGPUCompareInvalidMessage(t *testing.T) {
	for _, row := range []string{
		strings.Replace(cmpCase, `"messages":`, `"Messages":[],"messages":`, 1),
		strings.Replace(cmpCase, `"content":`, `"Content":"hidden","content":`, 1),
		strings.Replace(cmpCase, `"id":"one"`, `"id":"ngpu_x"`, 1),
		strings.Replace(cmpCase, `"exact":"yes"`, `"fields":null`, 1),
	} {
		if _, err := compareRead([]byte(row)); err == nil {
			t.Error("unexpected ambiguous or secret row accepted")
		}
	}
}

func TestGPUCompareWireErrors(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"no_access", "http_error"}, {"timeout", "timeout"}, {"wrong_model", "invalid_response"}, {"ambiguous", "invalid_response"}, {"oversize", "invalid_response"}, {"unsafe", "invalid_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := cmpSetup(t, cmpCase+"\n"+strings.Replace(cmpCase, "one", "two", 1))
			o.Answers = true
			out, err := cmpRun(t, o, func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" {
					return cmpHTTP(200, cmpModels), nil
				}
				var req struct{ Model string }
				_ = json.NewDecoder(r.Body).Decode(&req)
				switch tc.name {
				case "no_access":
					return cmpHTTP(401, "sensitive"), nil
				case "timeout":
					return nil, context.DeadlineExceeded
				case "wrong_model":
					return cmpReply("dedicated/elsewhere", "yes", "stop"), nil
				case "ambiguous":
					return cmpHTTP(200, fmt.Sprintf(`{"model":%q,"choices":[{"finish_reason":"stop","message":{"content":"yes","content":"sensitive"}}]}`, req.Model)), nil
				case "oversize":
					return cmpHTTP(200, strings.Repeat("x", 1<<20+1)), nil
				default:
					return cmpReply(req.Model, "<think>sensitive</think>yes", "stop"), nil
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			report := cmpReport(t, o)
			var row struct {
				Base struct {
					Endpoint string `json:"endpoint_id"`
					Status   string
					Score    struct{ Pass *bool }
				}
				Variant struct {
					Endpoint string `json:"endpoint_id"`
				}
			}
			if json.Unmarshal([]byte(strings.Split(report, "\n")[0]), &row) != nil || row.Base.Status != tc.want || row.Base.Score.Pass != nil || row.Base.Endpoint != cmpBase || row.Variant.Endpoint != cmpVariant || strings.Contains(out+report, "sensitive") {
				t.Errorf("bad report %s", report)
			}
			if tc.name == "no_access" && !strings.Contains(out, "endpoint_unavailable") {
				t.Error("expected immediate cutoff")
			}
		})
	}
}

func TestGPUCompareNoUploadBeforeOptIn(t *testing.T) {
	o := cmpSetup(t, cmpCase)
	for _, args := range [][]string{
		{"compare", "--base", o.Base, "--variant", o.Variant, "--input", o.Input, "--key-file", o.KeyFile, "--json"},
		{"compare", "--key", "sensitive_value"},
		{"compare", "--timeout", "sensitive_value"},
		{"compare", "sensitive_value"},
	} {
		out, err := runGPU(t, "", func(w http.ResponseWriter, _ *http.Request) {
			t.Error("unexpected platform request")
			http.Error(w, "fail", 400)
		}, args...)
		if err == nil || out != "" || strings.Contains(err.Error(), "sensitive_value") {
			t.Errorf("bad argument handling: %s %v", out, err)
		}
	}
}

package cli

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	fixedProgram = `"mode":"background","minutes":43200,"continuous":false`
	httpProgram  = `"mode":"http","minutes":0,"continuous":true`
	programRates = `"hourly_micros":450000,"first_window_micros":342000`
	programStart = "jobs isolated start " + gpuID
	fixedStart   = programStart + " --mode background --max-micros 342000"
	httpStart    = programStart + " --mode http --continuous --max-hourly-micros 450000 --max-first-window-micros 342000"
)

func programInput(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func programQuote(t *testing.T, terms string, timeout int) string {
	t.Helper()
	s := strings.Replace(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, isolatedBundleDigest(isolatedBundle(t)), 1)
	return strings.Replace(s, `"timeout_seconds":70`, fmt.Sprintf(`"timeout_seconds":%d,%s`, timeout, terms), 1)
}

func programJob(terms string) string {
	return `{` + terms + "," + programRates + `,"funded_until":"2026-12-24T11:00:00Z",` + gpuIsolatedJobJSON[1:]
}

func TestGPUProgramQuote(t *testing.T) {
	input := isolatedBundle(t)
	for _, tc := range []struct {
		name, flags, request, terms, start string
		seconds                            int
	}{
		{"fixed", "--mode background --minutes 43200", `"mode":"background","minutes":43200`, fixedProgram, fixedStart, 2592000},
		{"minimum", "--mode background --minutes 5", `"mode":"background","minutes":5`, strings.Replace(fixedProgram, "43200", "5", 1), fixedStart, 300},
		{"continuous", "--mode http --continuous", `"mode":"http","minutes":0`, httpProgram, httpStart, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"jobs", "isolated", "quote", "--python", programInput(t, input)}, strings.Fields(tc.flags)...)
			reply := programQuote(t, tc.terms, tc.seconds)
			serve := func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				want := fmt.Sprintf(`{"runtime":"python","bundle_b64":"%s","sha256":"%s",%s}`, base64.StdEncoding.EncodeToString(input), isolatedBundleDigest(input), tc.request)
				if r.Method != "POST" || r.URL.RequestURI() != "/api/gpu/jobs/isolated/quote" || !sameGPUJSON(string(data), want) {
					t.Errorf("quote %s", data)
				}
				_, _ = io.WriteString(w, reply)
			}
			out, err := runGPU(t, "session", serve, args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.name, out, "nan gpu "+tc.start, "startup", "release", "no automatic replacement", "last 1 MiB", "stdout", "isolated logs")
			if strings.Contains(out, "70 seconds") {
				t.Fatal(out)
			}
			if tc.seconds == 0 {
				wantAll(t, tc.name, out, "15 minutes", "no total cap", "first", "8080", "credit", "no replay", "isolated stop", "GET /health")
				if strings.Contains(out, "--max-micros") || strings.Contains(out, "Maximum (EUR micros)") {
					t.Fatal(out)
				}
			}
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, reply) {
				t.Fatalf("%s %v", out, err)
			}
		})
	}
}

func TestGPUProgramDocker(t *testing.T) {
	dir, key := isolatedImageFixture(t)
	packet := isolatedPacket(key)
	for _, tc := range []struct{ name, terms, policy string }{
		{"default", httpProgram, ""},
		{"checkpoint", recoverTerms, `,"recovery":"checkpoint"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"jobs", "isolated", "quote", "--image", dir, "--digest", key, "--mode", "http", "--continuous", "--json"}
			if tc.policy != "" {
				args = append(args, "--recover")
			}
			response := strings.ReplaceAll(strings.ReplaceAll(programQuote(t, tc.terms, 0), isolatedBundleDigest(isolatedBundle(t)), isolatedBundleDigest(packet)), `"python"`, `"docker"`)
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				wire, _ := io.ReadAll(r.Body)
				want := fmt.Sprintf(`{"runtime":"docker","bundle_b64":"%s","sha256":"%s","mode":"http","minutes":0%s}`, base64.StdEncoding.EncodeToString(packet), isolatedBundleDigest(packet), tc.policy)
				if !sameGPUJSON(string(wire), want) {
					t.Errorf("wire %s", wire)
				}
				_, _ = io.WriteString(w, response)
			}, args...)
			if err != nil || !sameGPUJSON(out, response) {
				t.Fatalf("%s %v", out, err)
			}
		})
	}
}

func TestGPUProgramInvalidFlags(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t)) + " "
	for _, args := range []string{
		quote + "--mode http", quote + "--mode http --continuous --minutes 0", quote + "--mode background --continuous --minutes 5", quote + "--minutes 5", quote + "--continuous", quote + "--continuous=false", quote + "--mode invalid --minutes 5", quote + "--mode=", quote + "--mode http --minutes 4", quote + "--mode background --minutes 43201", quote + "--mode http --minutes 0",
		httpStart + " --max-micros 1", httpStart + " --max-micros=", fixedStart + " --continuous", fixedStart + " --max-hourly-micros 1", fixedStart + " --max-first-window-micros 1", programStart + " --mode http --continuous", programStart + " --mode http --continuous --max-hourly-micros 1", programStart + " --mode invalid --max-micros 1", programStart + " --max-micros 1 --continuous=false", programStart + " --max-micros 1 --mode=", strings.Replace(httpStart, " --mode http", "", 1), strings.Replace(httpStart, "450000", "0", 1), strings.Replace(httpStart, "342000", "9223372036854775808", 1), strings.Replace(httpStart, "342000", "0.1", 1),
	} {
		t.Run(args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) { t.Error("unexpected request") }, strings.Fields(args)...)
			if err == nil || out != "" {
				t.Fatalf("accepted %s %v", out, err)
			}
		})
	}
}

func TestGPUProgramJob(t *testing.T) {
	active := strings.Replace(programJob(httpProgram), `"max_micros":342000`, `"max_micros":600000`, 1)
	for _, tc := range []struct{ args, body, reply string }{
		{fixedStart, `{"quote_id":"` + gpuID + `","mode":"background","continuous":false,"max_micros":342000}`, programJob(fixedProgram)},
		{httpStart, `{"quote_id":"` + gpuID + `","mode":"http","continuous":true,"max_hourly_micros":450000,"max_first_window_micros":342000}`, active},
		{"jobs isolated get " + gpuID, "", active},
		{"jobs isolated stop " + gpuID, "", programJob(fixedProgram)},
		{"jobs isolated list", "", `{"jobs":[` + active + "," + gpuIsolatedJobJSON + "]}"},
	} {
		t.Run(tc.args, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				data, _ := io.ReadAll(r.Body)
				if tc.body != "" && (!sameGPUJSON(string(data), tc.body) || r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/isolated/start") {
					t.Errorf("wire %s", data)
				}
				_, _ = io.WriteString(w, tc.reply)
			}
			out, err := runGPU(t, "session", serve, strings.Fields(tc.args+" --json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("%s %v", out, err)
			}
			out, err = runGPU(t, "session", serve, strings.Fields(tc.args)...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.args, out, "2026-12-24T11:00:00Z")
			if strings.Contains(tc.reply, httpProgram) {
				wantAll(t, tc.args, out, "http", "no total cap by default", "nan gpu budget show "+gpuID, "hold", "15 minutes", "isolated stop "+gpuID)
			}
		})
	}
}

func TestGPUProgramRejectsWrongTerms(t *testing.T) {
	quote := "jobs isolated quote --python " + programInput(t, isolatedBundle(t))
	continuous := quote + " --mode http --continuous"
	openQuote := programQuote(t, httpProgram, 0)
	fixedQuote := programQuote(t, fixedProgram, 2592000)
	get := "jobs isolated get " + gpuID
	for _, tc := range []struct{ args, reply string }{
		{quote, openQuote},
		{continuous, strings.Replace(gpuIsolatedQuoteJSON, gpuIsolatedBundleSHA, isolatedBundleDigest(isolatedBundle(t)), 1)},
		{continuous, strings.Replace(openQuote, `"minutes":0,`, "", 1)},
		{continuous, strings.Replace(openQuote, `"timeout_seconds":0,`, "", 1)},
		{continuous, strings.Replace(openQuote, `"timeout_seconds":0`, `"timeout_seconds":70`, 1)},
		{continuous, strings.Replace(openQuote, "http", "background", 1)},
		{continuous, strings.Replace(openQuote, "true", "false", 1)},
		{quote + " --mode background --minutes 5", fixedQuote},
		{quote + " --mode background --minutes 43200", strings.Replace(fixedQuote, `,"continuous":false`, "", 1)},
		{programStart + " --max-micros 342000", programJob(httpProgram)},
		{fixedStart, programJob(httpProgram)},
		{httpStart, gpuIsolatedJobJSON},
		{httpStart, programJob(fixedProgram)},
		{httpStart, strings.Replace(programJob(httpProgram), "450000", "450001", 1)},
		{httpStart, strings.ReplaceAll(programJob(httpProgram), "342000", "342001")},
		{httpStart, strings.Replace(programJob(httpProgram), "http", "background", 1)},
		{get, strings.Replace(programJob(httpProgram), "2026-12-24T11:00:00Z", "private", 1)},
		{get, strings.Replace(programJob(httpProgram), "450000", "0", 1)},
		{get, strings.Replace(programJob(httpProgram), `"first_window_micros":342000,`, "", 1)},
		{get, strings.Replace(programJob(httpProgram), `"mode":"http",`, "", 1)},
		{get, strings.Replace(programJob(fixedProgram), "43200", "43201", 1)},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.reply) }, strings.Fields(tc.args+" --json")...)
			if out != "" || err == nil || strings.HasPrefix(tc.args, programStart) && gpuFailure(err).Code != "start_outcome_unknown" {
				t.Fatalf("accepted %s: %s %v", tc.reply, out, err)
			}
		})
	}
}

func TestGPUProgramHelp(t *testing.T) {
	root := newGPUCmd(func() *app { return nil })
	for _, action := range []string{"quote", "start", "request"} {
		t.Run(action, func(t *testing.T) {
			cmd, _, err := root.Find([]string{"jobs", "isolated", action})
			if err != nil || cmd == nil || cmd.Name() != action {
				t.Fatalf("missing operation %v", err)
			}
			wantAll(t, action, cmd.Long, "8080", "secrets", "replay", "isolated logs")
			if strings.Contains(cmd.Long, "cumulative") {
				t.Fatal("obsolete stdout limit")
			}
			if action == "request" {
				wantAll(t, action, cmd.Long, "application/json", "256 KiB", "1 MiB", "no redirects",
					"per member", "API replica", "36 requests per minute", "burst of 6", "quote", "start", "2 concurrent HTTP requests")
			} else {
				wantAll(t, action, cmd.Long, "--mode background", "--mode http", "43200", "--continuous", "--max-hourly-micros", "--max-first-window-micros", "15 minutes", "no total cap", "no automatic replacement", "isolated stop JOB_ID")
			}
		})
	}
}

func TestGPUProgramOutputLimit(t *testing.T) {
	job := strings.Replace(programJob(httpProgram), `"status":"queued"`, `"status":"failed"`, 1)
	job = strings.Replace(job, `"failure_code":""`, `"failure_code":"output_limit"`, 1)
	for _, tc := range []struct{ name, args, reply string }{
		{"get", "get " + gpuID, job},
		{"list", "list", `{"jobs":[` + job + `]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					t.Errorf("unexpected request %s", r.Method)
				}
				_, _ = io.WriteString(w, strings.Replace(tc.reply, `"failure_code"`, `"logs":"private","failure_code"`, 1))
			}
			args := strings.Fields("jobs isolated " + tc.args)
			out, err := runGPU(t, "session", serve, args...)
			if err != nil || strings.Contains(out, "private") || strings.Contains(out, "Renews every") {
				t.Fatalf("output %q, err %v", out, err)
			}
			wantAll(t, tc.name, out, "output_limit", "1 MiB", "stdout", "logs")
			out, err = runGPU(t, "session", serve, append(args, "--json")...)
			if err != nil || !sameGPUJSON(out, tc.reply) {
				t.Fatalf("JSON %q, err %v", out, err)
			}
		})
	}
}

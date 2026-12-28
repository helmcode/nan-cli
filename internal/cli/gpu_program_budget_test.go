package cli

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGPUProgramTotalLimitFlags(t *testing.T) {
	for _, args := range []string{
		fixedStart + " --max-total-micros 342000",
		programStart + " --max-micros 342000 --max-total-micros 342000",
		httpStart + " --max-total-micros 342000 --max-micros 342000",
		httpStart + " --max-total-micros=",
		httpStart + " --max-total-micros 341999",
		httpStart + " --max-total-micros 0",
		httpStart + " --max-total-micros +500000",
		httpStart + " --max-total-micros -500000",
		httpStart + " --max-total-micros 500000.0",
		httpStart + " --max-total-micros 1e6",
		httpStart + " --max-total-micros 1000000000001",
		httpStart + " --max-total-micros 9223372036854775808",
		httpStart + " --max-total-micros 500000 --max-total-micros 600000",
	} {
		t.Run(args, func(t *testing.T) {
			out, err := runGPU(t, "session", func(http.ResponseWriter, *http.Request) {
				t.Error("unexpected request")
			}, strings.Fields(args)...)
			if err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" {
				t.Fatalf("accepted invalid spending limit: %s %v", out, err)
			}
		})
	}
}

func TestGPUProgramTotalLimitHelp(t *testing.T) {
	root := newGPUCmd(func() *app { return nil })
	start, _, err := root.Find([]string{"jobs", "isolated", "start"})
	if err != nil || start.Flags().Lookup("max-total-micros") == nil {
		t.Fatal("missing total limit flag", err)
	}
	wantAll(t, "start", start.Long, "--max-total-micros", "1000000000000", "nan gpu budget show", "cannot be raised or removed", "renewals", "replacements")
	quote, _, err := root.Find([]string{"jobs", "isolated", "quote"})
	if err != nil || quote.Flags().Lookup("max-total-micros") != nil {
		t.Fatal("total limit belongs to start only", err)
	}
}

func TestGPUProgramTotalLimitRefusal(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{
		{409, "budget_conflict"}, {500, "start_outcome_unknown"}, {408, "start_outcome_unknown"},
	} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/isolated/start" {
					t.Error("unexpected request")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":"budget_conflict","message":"private"}`)
			}, strings.Fields(httpStart+" --max-total-micros 42000001 --json")...)
			if err == nil || out != "" || calls.Load() != 1 || gpuFailure(err).Code != tc.code || strings.Contains(err.Error(), "private") {
				t.Fatalf("calls=%d out=%q err=%v", calls.Load(), out, err)
			}
			wantAll(t, tc.code, gpuFailure(err).Message, "nan gpu jobs isolated list", "nan gpu budget show")
		})
	}
}

func TestGPUProgramTotalLimitStart(t *testing.T) {
	const rates = `"max_hourly_micros":450000,"max_first_window_micros":342000`
	for _, tc := range []struct {
		name, args, request, terms string
		limit, receipt             int64
	}{
		{"first hold", httpStart, `"mode":"http"`, httpProgram, 342000, 342000},
		{
			"background persistent", strings.Replace(recoverStart+persistentFlag, "http", "background", 1),
			`"mode":"background","recovery":"checkpoint","persistent_recovery":true`, strings.Replace(persistentProgram, "http", "background", 1), 1000000000000, 1000000000000,
		},
		{"stricter replay", recoverStart, `"mode":"http","recovery":"checkpoint"`, recoverTerms, 42000001, 42000000},
		{"lowered after release", httpStart, `"mode":"http"`, httpProgram, 342000, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"quote_id":%q,"continuous":true,%s,%s,"max_total_micros":%d}`, gpuID, tc.request, rates, tc.limit)
			reply := programJob(fmt.Sprintf(`%s,"max_total_micros":%d`, tc.terms, tc.receipt))
			if tc.receipt == 1 {
				reply = strings.Replace(reply, `"queued"`, `"stopped"`, 1)
			}
			args := fmt.Sprintf("%s --max-total-micros %d", tc.args, tc.limit)
			var calls atomic.Int32
			serve := func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				data, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/api/gpu/jobs/isolated/start" || !sameGPUJSON(string(data), body) {
					t.Errorf("unexpected request %s %s %s", r.Method, r.URL.Path, data)
				}
				_, _ = io.WriteString(w, reply)
			}
			out, err := runGPU(t, "session", serve, strings.Fields(args+" --json")...)
			if err != nil || !sameGPUJSON(out, reply) || calls.Load() != 1 {
				t.Fatalf("calls=%d out=%q err=%v", calls.Load(), out, err)
			}
			out, err = runGPU(t, "session", serve, strings.Fields(args)...)
			if err != nil || strings.Contains(out, "no total cap") || calls.Load() != 2 {
				t.Fatalf("calls=%d out=%q err=%v", calls.Load(), out, err)
			}
			wantAll(t, tc.name, out, "lifetime cap "+gpuEUR(tc.receipt), "nan gpu budget show "+gpuID)
		})
	}
}

func TestGPUProgramTotalLimitUnverified(t *testing.T) {
	for _, term := range []string{
		"", `,"max_total_micros":null`, `,"max_total_micros":0`, `,"max_total_micros":-1`, `,"max_total_micros":1`,
		`,"max_total_micros":42000002`, `,"max_total_micros":"42000001"`, `,"MAX_TOTAL_MICROS":42000001`,
		`,"max_total_micros":42000002,"max_total_micros":42000001`,
	} {
		t.Run(term, func(t *testing.T) {
			var calls atomic.Int32
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				_, _ = io.WriteString(w, programJob(httpProgram+term))
			}, strings.Fields(httpStart+" --max-total-micros 42000001 --json")...)
			if err == nil || out != "" || calls.Load() != 1 || gpuFailure(err).Code != "start_outcome_unknown" {
				t.Fatalf("calls=%d out=%q err=%v", calls.Load(), out, err)
			}
			wantAll(t, term, gpuFailure(err).Message, "nan gpu jobs isolated list", "nan gpu budget show")
		})
	}
}

func TestGPUProgramTotalLimitCommitments(t *testing.T) {
	for _, status := range []string{"queued", "provisioning", "ready", "stopping", "stopped", "failed"} {
		t.Run(status, func(t *testing.T) {
			reply := programJob(httpProgram + `,"max_total_micros":342000`)
			reply = strings.Replace(reply, `"queued"`, `"`+status+`"`, 1)
			reply = strings.Replace(reply, `"max_micros":342000`, `"max_micros":450000`, 1)
			if status == "stopped" || status == "failed" {
				reply = strings.Replace(reply, `"cost_micros":0`, `"cost_micros":342001`, 1)
			}
			out, err := runGPU(t, "session", func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, reply)
			}, strings.Fields(httpStart+" --max-total-micros 42000001 --json")...)
			if err == nil || out != "" || gpuFailure(err).Code != "start_outcome_unknown" {
				t.Fatalf("out=%q err=%v", out, err)
			}
		})
	}
}

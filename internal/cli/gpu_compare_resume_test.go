package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompareContinueSingleRental(t *testing.T) {
	// A short answer such as "yes" can occur by chance in the Base64 MAC.
	const answer = "private test answer"
	o := cmpSetup(t, strings.ReplaceAll(pairCases, `"yes"`, `"`+answer+`"`))
	o.Base, o.Variant, o.Paired = "", "", cmpBase
	o.Checkpoint = filepath.Join(t.TempDir(), "state")
	o.Batch = 1
	n := 0
	id := ""
	rt := func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			return cmpHTTP(200, pairCatalog), nil
		}
		if n == 0 {
			id = r.Header.Get("X-NaN-Comparison-ID")
		}
		if id == "" || id != r.Header.Get("X-NaN-Comparison-ID") {
			t.Fatal("split billing identity")
		}
		n++
		model := pairModel
		if n%2 == 1 {
			model += ":base"
		}
		return pairReplyWithAnswer(n, model, answer), nil
	}
	out, err := cmpRun(t, o, rt)
	var first compareSummary
	if err != nil || json.Unmarshal([]byte(out), &first) != nil || n != 2 || first.Skipped != 1 || first.Status != "stopped" || first.StopReason != "batch_limit" {
		t.Fatal(err, out)
	}
	entries, _ := os.ReadDir(o.Checkpoint)
	if len(entries) < 2 {
		t.Fatal("no durable prefix")
	}
	for _, e := range entries {
		raw, err := os.ReadFile(filepath.Join(o.Checkpoint, e.Name()))
		if err != nil || bytes.Contains(raw, []byte("test question")) || bytes.Contains(raw, []byte("ngpu_")) || bytes.Contains(raw, []byte(answer)) {
			t.Fatal("leak")
		}
	}
	o.Out += "2"
	if _, err = cmpRun(t, o, rt); err == nil || n != 2 {
		t.Fatal("replaced existing run")
	}
	o.Resume = true
	changed := o
	changed.MaxTokens++
	if _, err = cmpRun(t, changed, rt); err == nil || n != 2 {
		t.Fatal("resumed with changed options")
	}
	out, err = cmpRun(t, o, rt)
	var final compareSummary
	if err != nil || json.Unmarshal([]byte(out), &final) != nil || n != 4 || final.ValidPairs != 2 || !final.validForCost() || final.Status != "complete" || final.Restored != 1 || final.ComparisonID != first.ComparisonID {
		t.Fatal(err, out)
	}
	if strings.Count(cmpReport(t, o), "execution_id") != 4 {
		t.Fatal("incomplete export")
	}
	o.Out += "3"
	if _, err = cmpRun(t, o, rt); err != nil || n != 4 {
		t.Fatal("repeated requests", err)
	}
}

func TestCompareJournalNeverReplaysAmbiguousRow(t *testing.T) {
	for _, mode := range []string{"corrupt", "key", "input", "empty", "symlink", "gap", "tail", "permissions"} {
		t.Run(mode, func(t *testing.T) {
			o := cmpSetup(t, cmpCase+"\n"+strings.Replace(cmpCase, "one", "two", 1))
			o.Checkpoint = filepath.Join(t.TempDir(), "state")
			var calls atomic.Int32
			rt := func(r *http.Request) (*http.Response, error) {
				if r.Method == "GET" {
					return cmpHTTP(200, cmpModels), nil
				}
				calls.Add(1)
				var body struct{ Model string }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				return cmpReply(body.Model, "yes", "stop"), nil
			}
			if _, err := cmpRun(t, o, rt); err != nil {
				t.Fatal(err)
			}
			o.Resume = true
			o.Out += "2"
			name := filepath.Join(o.Checkpoint, "0001.json")
			var err error
			switch mode {
			case "corrupt":
				err = os.WriteFile(name, []byte("{}"), 0o600)
			case "empty":
				err = os.Truncate(name, 0)
			case "key":
				err = os.WriteFile(o.KeyFile, []byte("ngpu_"+strings.Repeat("b", 64)), 0o600)
			case "input":
				err = os.WriteFile(o.Input, []byte(cmpCase), 0o600)
			case "tail":
				err = os.Remove(filepath.Join(o.Checkpoint, "0002.json"))
			case "gap":
				err = os.Remove(name)
			case "symlink":
				if err = os.Remove(name); err == nil {
					err = os.Symlink(o.Input, name)
				}
			case "permissions":
				err = os.Chmod(o.Checkpoint, 0o755)
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = cmpRun(t, o, rt); err == nil || calls.Load() != 4 {
				t.Fatal("ambiguous request was retried")
			}
		})
	}
}

func TestCompareProgressAndDeadline(t *testing.T) {
	o := cmpSetup(t, strings.Replace(cmpCase, `"id":`, `"task":"math","id":`, 1))
	o.Progress = true
	o.TaskLabels = true
	o.RentalUntil = time.Now().Add(20 * time.Second).UTC().Format(time.RFC3339)
	var progress, stdout bytes.Buffer
	err := o.run(t.Context(), &Printer{out: &stdout, errOut: &progress, asJSON: true}, cmpTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Error("dispatched near deadline")
		}
		return cmpHTTP(200, cmpModels), nil
	}))
	if err != nil || !json.Valid(stdout.Bytes()) || !strings.Contains(stdout.String(), `"task": "math"`) || !strings.Contains(stdout.String(), "rental_deadline") || !strings.Contains(progress.String(), "pending") || strings.Contains(progress.String(), "question") {
		t.Fatal(err, stdout.String(), progress.String())
	}
}

func TestComparisonSummaryTaskLimit(t *testing.T) {
	var s compareSummary
	for i := range 1024 {
		s.Tasks = append(s.Tasks, &compareTask{FirstRow: i + 1, Task: fmt.Sprintf("%064d", i)})
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil || len(b) > comparisonSummaryLimit {
		t.Fatal("cannot read own report", len(b))
	}
}

func TestCompareReceiptContext(t *testing.T) {
	var s compareSummary
	if json.Unmarshal([]byte(pairedSummary(t)), &s) != nil || s.Base.Evidence.EffectiveParameters == nil || s.Variant.Evidence.EffectiveParameters == nil || *s.Base.Evidence.EffectiveParameters != "gpu_count=1,enable_prefix_caching=false" || s.Variant.Evidence.AdapterRevision != pairAdapterRevision {
		t.Fatal("missing verified paired settings")
	}
	requests, cost := 4, int64(1000)
	b := comparisonBill{Status: "settled", Requests: &requests, RentalRequests: &requests, Cost: &cost}
	out, _ := json.Marshal(b.result(s))
	if !bytes.Contains(out, []byte(`"allocation_method":"exclusive_rental_equal_share"`)) {
		t.Fatal("missing attribution method")
	}
	b.Status = "shared"
	out, _ = json.Marshal(b.result(s))
	if bytes.Contains(out, []byte("exclusive_rental_equal_share")) {
		t.Fatal("mixed rental attribution")
	}
}

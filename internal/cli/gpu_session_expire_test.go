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
	expiryVersion = "ab1234567890cdefab1234567890cdefab1234567890cdefab1234567890cdef"
	expiryEntry   = `{"session_id":"` + gpuID + `","version":"` + expiryVersion + `","bytes":12,"expires_at":"2030-01-31T10:10:00Z","removable":true}`
	expiryReceipt = `{"session_id":"` + gpuID + `","version":"` + expiryVersion + `","bytes":12,"expired":true}`
	expiryDelete  = "delete-snapshot " + gpuID + " --confirm " + expiryVersion
)

func runExpiry(t *testing.T, args string, status int, body string) (string, error) {
	t.Helper()
	method, path := http.MethodGet, machineAPI+"/session-snapshots"
	if strings.HasPrefix(args, "delete-snapshot") {
		method, path = http.MethodDelete, path+"/"+gpuID+"/"+expiryVersion
	}
	var calls atomic.Int32
	out, err := runGPU(t, "session", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != method || r.URL.RequestURI() != path || r.ContentLength != 0 || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected snapshot request %s %s", r.Method, r.URL.Path)
		}
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}, strings.Fields("machines sessions "+args)...)
	if calls.Load() != 1 {
		t.Fatalf("%s: expected one request, got %d (%v)", args, calls.Load(), err)
	}
	return out, err
}

func TestGPUSessionExpiry(t *testing.T) {
	locked := strings.NewReplacer(gpuID, rentalViewSession, expiryVersion, strings.Repeat("c", 64), "true", "false").Replace(expiryEntry)
	for _, tc := range []struct {
		args, response string
		want           []string
	}{
		{"snapshots", `{"snapshots":[]}`, []string{"No"}},
		{"snapshots", `{"snapshots":[` + expiryEntry + "," + locked + `]}`, []string{gpuID, expiryVersion, "12 bytes", "2030-01-31T10:10:00Z", "removable", rentalViewSession, "settlement"}},
		{expiryDelete, expiryReceipt, []string{gpuID, "12 bytes"}},
	} {
		wire := strings.ReplaceAll(tc.response, `{`, `{"path":"private-name","volume_id":"private-id","sha256":"private-hash","command":"private-code",`)
		out, err := runExpiry(t, tc.args+" --json", 200, wire)
		if err != nil || !sameGPUJSON(out, tc.response) {
			t.Fatalf("%s: %s %v", tc.args, out, err)
		}
		out, err = runExpiry(t, tc.args, 200, wire)
		if err != nil || strings.Contains(out, "private-") {
			t.Fatalf("%s: %s %v", tc.args, out, err)
		}
		wantAll(t, tc.args, out, tc.want...)
	}
}

func TestGPUSessionExpiryRejectsBadLists(t *testing.T) {
	var entries []string
	for i := 1; i <= 129; i++ {
		entries = append(entries, strings.NewReplacer(gpuID, fmt.Sprintf("00000000-0000-4000-8000-%012x", i), expiryVersion, fmt.Sprintf("%064x", i)).Replace(expiryEntry))
	}
	list := func(data string) string { return `{"snapshots":[` + data + `]}` }
	if _, err := runExpiry(t, "snapshots --json", 200, list(strings.Join(entries[:128], ","))); err != nil {
		t.Fatal(err)
	}
	for i, response := range []string{
		`{}`, `{"snapshots":null}`, list(strings.Join(entries, ",")), list(expiryEntry + "," + expiryEntry),
		list(strings.Replace(expiryEntry, gpuID, strings.ToUpper(gpuID), 1)),
		list(strings.Replace(expiryEntry, expiryVersion, "private-version", 1)),
		list(strings.Replace(expiryEntry, `"bytes":12`, `"bytes":0`, 1)),
		list(strings.Replace(expiryEntry, `"bytes":12`, `"bytes":134217729`, 1)),
		list(strings.Replace(expiryEntry, "2030-", "private-date", 1)),
		list(strings.Replace(expiryEntry, `,"removable":true`, "", 1)),
	} {
		if out, err := runExpiry(t, "snapshots --json", 200, response); err == nil || out != "" || gpuFailure(err).Code != "invalid_response" {
			t.Fatalf("case %d: %s %v", i, out, err)
		}
	}
}

func TestGPUSessionExpiryRequiresConfirmation(t *testing.T) {
	for _, args := range []string{
		"snapshots " + gpuID, "delete-snapshot " + gpuID, "delete-snapshot --confirm " + expiryVersion, expiryDelete + " extra",
		strings.Replace(expiryDelete, gpuID, strings.ToUpper(gpuID), 1),
		strings.Replace(expiryDelete, gpuID, "00000000-0000-0000-0000-000000000000", 1),
		strings.Replace(expiryDelete, expiryVersion, strings.ToUpper(expiryVersion), 1),
		expiryDelete[:len(expiryDelete)-1], expiryDelete + "/", expiryDelete + "f",
		expiryDelete + " --confirm " + strings.Repeat("c", 64),
	} {
		out, err := runGPU(t, "session", machineNoRequest(t), strings.Fields("machines sessions "+args+" --json")...)
		if err == nil || out != "" || gpuFailure(err).Code != "invalid_arguments" {
			t.Fatalf("%s: %s %v", args, out, err)
		}
	}
}

func TestGPUSessionExpiryRejectsConflict(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{409, "session_not_settled"}, {409, "snapshot_changed"}, {404, "not_found"}} {
		out, err := runExpiry(t, expiryDelete+" --json", tc.status, `{"error":"`+tc.code+`","message":"private-path"}`)
		if err == nil || out != "" || gpuFailure(err).Code != tc.code || strings.Contains(gpuFailure(err).Message, "private-") {
			t.Fatalf("%s: %s %v", tc.code, out, err)
		}
	}
}

func TestGPUSessionExpiryUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
	}{
		{0, ""},
		{408, ""},
		{502, "private-path"},
		{200, "private-data"},
		{200, "{}"},
		{200, strings.Replace(expiryReceipt, gpuID, rentalViewSession, 1)},
		{200, strings.Replace(expiryReceipt, expiryVersion, strings.Repeat("a", 64), 1)},
		{200, strings.Replace(expiryReceipt, "true", "false", 1)},
		{200, strings.Replace(expiryReceipt, `"bytes":12`, `"bytes":-1`, 1)},
		{200, strings.Replace(expiryReceipt, `"bytes":12`, `"bytes":134217729`, 1)},
	} {
		out, err := runExpiry(t, expiryDelete+" --json", tc.status, tc.body)
		if err == nil || out != "" || gpuFailure(err).Code != "snapshot_delete_outcome_unknown" || !strings.Contains(gpuFailure(err).Message, "nan gpu machines sessions snapshots") || strings.Contains(gpuFailure(err).Message, "private-") {
			t.Fatalf("status %d: %s %v", tc.status, out, err)
		}
	}
}

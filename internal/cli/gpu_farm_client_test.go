package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

func newFarmTestClient(t *testing.T, h http.HandlerFunc) farmClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/auth/me" && (r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "") {
			t.Error("expected CLI authorization")
		}
		if strings.HasPrefix(r.URL.Path, machineAPI) && r.Header.Get("X-NaN-Machine-Storage") != "1" {
			t.Error("missing storage support")
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return farmClient{a: &app{client: api.New("session", api.WithBaseURL(srv.URL))}}
}

var farmTestRun = `{"storage":"medium-v1",` + machineJSON[1:]

func TestFarmClientPreflight(t *testing.T) {
	const balance = `{"currency":"eur","balance_micros":5000000,"available_micros":1234567}`
	const account = `{"userUUID":"` + gpuID + `","email":"user@example.test"}`
	for _, tc := range []struct {
		name, who, caps, wallet string
		ok                      bool
	}{
		{"spendable", account, largeCapsJSON, balance, true},
		{"missing account", "{}", largeCapsJSON, balance, false},
		{"no storage", account, machineCapsJSON, balance, false},
		{"no blender", account, strings.Replace(largeCapsJSON, `,"blender-4.5-v1"`, "", 1), balance, false},
		{"different reserve", account, strings.Replace(largeCapsJSON, "1908", "1910", 1), balance, false},
		{"no available", account, largeCapsJSON, `{"currency":"eur","balance_micros":5000000}`, false},
		{"ambiguous balance", account, largeCapsJSON, `{"currency":"eur","balance_micros":5000000,"available_micros":0,"available_micros":1234567}`, false},
		{"different currency", account, largeCapsJSON, strings.Replace(balance, "eur", "usd", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("preflight must not write")
				}
				switch r.URL.Path {
				case "/api/auth/me":
					_, _ = io.WriteString(w, tc.who)
				case "/api/gpu":
					_, _ = io.WriteString(w, tc.wallet)
				case machineAPI + "/capabilities":
					_, _ = io.WriteString(w, tc.caps)
				default:
					t.Error(r.URL.Path)
				}
			})
			pre, err := c.preflight(t.Context())
			if (err == nil) != tc.ok || tc.ok && (pre.owner != "user@example.test" || pre.available != 1234567) {
				t.Fatalf("account=%q available=%d error=%v", pre.owner, pre.available, err)
			}
		})
	}
}

func TestFarmClientUpload(t *testing.T) {
	path, raw := machinePackFixture(t, []byte("scene"))
	sha := isolatedBundleDigest(raw)
	var calls atomic.Int32
	c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		receipt := machineProject{ID: gpuID, SHA256: sha, Bytes: int64(len(raw))}
		body, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "GET " + machineAPI + "/capabilities":
			_, _ = io.WriteString(w, largeCapsJSON)
			return
		case "POST " + machineAPI + "/projects":
			if !sameGPUJSON(string(body), fmt.Sprintf(`{"sha256":"%s","bytes":%d,"accept_external":true}`, sha, len(raw))) {
				t.Error("wrong project")
			}
		case "PUT " + machineAPI + "/projects/" + gpuID + "/parts/0":
			if !bytes.Equal(raw, body) {
				t.Error("modified content")
			}
			receipt.Uploaded = receipt.Bytes
		case "POST " + machineAPI + "/projects/" + gpuID + "/finish":
			receipt.Uploaded = receipt.Bytes
			receipt.Complete = true
		default:
			t.Error(r.URL.Path)
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(receipt)
	})
	if _, err := c.upload(t.Context(), path, gpuIsolatedBundleSHA); err == nil || calls.Load() != 0 {
		t.Fatal("unreviewed upload")
	}
	if id, err := c.upload(t.Context(), path, sha); err != nil || id != gpuID || calls.Load() != 3 {
		t.Fatalf("upload %s %v", id, err)
	}
}

func farmTestQuote() machineQuote {
	return machineQuote{Storage: machineMediumStorage, QuoteID: gpuID, Runtime: machineBlenderRuntime, SHA256: gpuIsolatedBundleSHA, Minutes: 120, CollectionSeconds: 1908, GPU: "RTX 4090", Region: "Europe", HourlyMicros: 450000, MaxMicros: 1252500, ExpiresAt: time.Now().UTC().Add(time.Minute).Format(time.RFC3339)}
}

func TestFarmClientQuote(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*machineQuote)
	}{
		{"valid", nil},
		{"hold", func(q *machineQuote) { q.MaxMicros-- }},
		{"region", func(q *machineQuote) { q.Region = "not available" }},
		{"gpu", func(q *machineQuote) { q.GPU = "unknown" }},
		{"minutes", func(q *machineQuote) { q.Minutes = 121; q.MaxMicros = 1260000 }},
		{"collection", func(q *machineQuote) { q.CollectionSeconds = 780 }},
		{"runtime", func(q *machineQuote) { q.Runtime = machineRuntime }},
		{"storage", func(q *machineQuote) { q.Storage = machineLargeStorage }},
		{"different project", func(q *machineQuote) { q.SHA256 = strings.Repeat("0", 64) }},
		{"unexpected checkpoint", func(q *machineQuote) { q.CheckpointSHA256 = q.SHA256 }},
		{"unexpected editor", func(q *machineQuote) { q.EditorSHA256 = q.SHA256 }},
		{"expired", func(q *machineQuote) { q.ExpiresAt = "2000-01-01T00:00:00Z" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := farmTestQuote()
			if tc.change != nil {
				tc.change(&q)
			}
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != machineAPI+"/quote" || !sameGPUJSON(string(b), `{"project_id":"`+gpuID+`","storage":"medium-v1","runtime":"blender-4.5-v1","minutes":120}`) {
					t.Error("wrong quote request")
				}
				_ = json.NewEncoder(w).Encode(q)
			})
			got, err := c.quote(t.Context(), gpuID, gpuIsolatedBundleSHA, 120, machineQuoteFilters{})
			if (err == nil) != (tc.change == nil) || err == nil && got != q {
				t.Fatalf("quote=%+v err=%v", got, err)
			}
		})
	}
}

func TestFarmClientNoPurchaseRetry(t *testing.T) {
	receipt := farmTestRun
	for _, tc := range []struct {
		name   string
		status int
		body   string
		busy   bool
	}{
		{"success", 200, receipt, false},
		{"mismatch", 200, strings.Replace(receipt, "Europe", "Asia", 1), false},
		{"ambiguous receipt", 200, `{"max_micros":5000000,` + receipt[1:], false},
		{"lost response", 502, "", false},
		{"busy", 409, `{"error":"capacity_busy"}`, true},
		{"no funds", 402, `{"error":"insufficient_balance"}`, false},
		{"unknown", 404, `{"error":"not_found"}`, false},
		{"rate limited", 429, `{"error":"rate_limited"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var starts atomic.Int32
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case machineAPI + "/capabilities":
					_, _ = io.WriteString(w, `{"alternate_host":true,`+largeCapsJSON[1:])
					return
				case machineAPI + "/quote":
				case machineAPI + "/start":
					starts.Add(1)
					b, _ := io.ReadAll(r.Body)
					if r.Method != "POST" || !sameGPUJSON(string(b), `{"quote_id":"`+gpuID+`","max_micros":1252500,"alternate_host":true}`) {
						t.Error("wrong purchase")
					}
				default:
					t.Error(r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			if tc.status != 200 {
				if _, err := c.quote(t.Context(), gpuID, gpuIsolatedBundleSHA, 120, machineQuoteFilters{}); err == nil || errors.Is(err, errFarmBusy) != tc.busy {
					t.Fatalf("quote=%v", err)
				}
			}
			id, err := c.start(t.Context(), farmTestQuote(), true)
			if starts.Load() != 1 || errors.Is(err, errFarmBusy) || (err == nil) != (tc.name == "success") || err == nil && id != gpuID {
				t.Fatalf("start=%s err=%v calls=%d", id, err, starts.Load())
			}
		})
	}
}

func TestFarmClientHistory(t *testing.T) {
	receipt := farmTestRun
	for _, tc := range []struct {
		name, list, run string
		ok              bool
	}{
		{"history", `{"machines":[` + receipt + `]}`, receipt, true},
		{"invalid", `{"machines":[{}]}`, "{}", false},
		{"ambiguous", `{"machines":[` + receipt + "," + receipt + `]}`, strings.Replace(receipt, gpuID, "aaaa1111-2222-4444-8888-222222222222", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Error("history must not write")
				}
				switch r.URL.Path {
				case machineAPI:
					_, _ = io.WriteString(w, tc.list)
				case machineAPI + "/" + gpuID:
					_, _ = io.WriteString(w, tc.run)
				default:
					t.Error(r.URL.Path)
				}
			})
			rows, err := c.list(t.Context())
			if (err == nil) != tc.ok || tc.ok && (len(rows) != 1 || rows[0].ID != gpuID) {
				t.Fatalf("list %v %v", rows, err)
			}
			row, err := c.get(t.Context(), gpuID)
			if (err == nil) != tc.ok || tc.ok && row.ID != gpuID {
				t.Fatalf("get %v %v", row, err)
			}
		})
	}
}

func TestFarmClientDownload(t *testing.T) {
	raw := []byte("frames")
	c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != machineAPI+"/"+gpuID+"/files/"+gpuID+"/parts/0" {
			t.Error("unexpected download")
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(raw)
	})
	path := filepath.Join(t.TempDir(), "frames.zip")
	f := machineFile{ID: gpuID, SHA256: gpuIsolatedBundleSHA, Bytes: int64(len(raw)), ExpiresAt: "2030-01-01T10:00:00Z"}
	if err := c.download(t.Context(), gpuID, "output", path, &f); err == nil {
		t.Fatal("ignored digest")
	}
	f.SHA256 = isolatedBundleDigest(raw)
	if err := c.download(t.Context(), gpuID, "checkpoint", path, &f); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0 || st.Size() != f.Bytes {
		t.Fatalf("unexpected file %v, %v", st, err)
	}
	if err := c.download(t.Context(), gpuID, "output", path, &f); err == nil {
		t.Fatal("overwrote result")
	}
}

func TestFarmClientRejectsAmbiguousQuote(t *testing.T) {
	q := farmTestQuote()
	c := newFarmTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		raw, _ := json.Marshal(q)
		_, _ = io.WriteString(w, `{"gpu":"RTX 3090",`+string(raw[1:]))
	})
	if _, err := c.quote(t.Context(), gpuID, q.SHA256, q.Minutes, machineQuoteFilters{}); err == nil {
		t.Fatal("ambiguous GPU")
	}
}

func TestFarmClientNoInvalidStart(t *testing.T) {
	c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != machineAPI+"/capabilities" || r.Method != "GET" {
			t.Error("unexpected purchase")
		}
		_, _ = io.WriteString(w, largeCapsJSON)
	})
	q := farmTestQuote()
	if _, err := c.start(t.Context(), q, true); err == nil {
		t.Fatal("no alternate-host support")
	}
	q.ExpiresAt = "2000-01-01T00:00:00Z"
	if _, err := c.start(t.Context(), q, false); err == nil {
		t.Fatal("started expired quote")
	}
	q = farmTestQuote()
	q.MaxMicros++
	if _, err := c.start(t.Context(), q, false); err == nil {
		t.Fatal("started with a different hold")
	}
}

func TestFarmClientReadAfterAdmissionClosed(t *testing.T) {
	c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/auth/me" {
			t.Error("account check for existing results must not require admission")
		}
		_, _ = io.WriteString(w, `{"email":"user@example.test"}`)
	})
	if owner, err := c.account(t.Context()); err != nil || owner != "user@example.test" {
		t.Fatal(owner, err)
	}
}

func TestFarmFilterCapability(t *testing.T) {
	for _, filtered := range []bool{false, true} {
		t.Run(fmt.Sprint(filtered), func(t *testing.T) {
			var calls atomic.Int32
			c := newFarmTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/auth/me":
					_, _ = io.WriteString(w, `{"userUUID":"`+gpuID+`","email":"user@example.test"}`)
				case machineAPI + "/capabilities":
					_, _ = fmt.Fprintf(w, `{"quote_filters":%t,%s`, filtered, largeCapsJSON[1:])
				case "/api/gpu":
					_, _ = io.WriteString(w, `{"currency":"eur","balance_micros":5000000,"available_micros":1234567}`)
				case machineAPI + "/quote":
					calls.Add(1)
					raw, _ := io.ReadAll(r.Body)
					body := `{"project_id":"` + gpuID + `","storage":"medium-v1","runtime":"blender-4.5-v1","minutes":120`
					if filtered {
						body += `,"gpu":"RTX 4090","region":"Europe"`
					}
					if !sameGPUJSON(string(raw), body+"}") {
						t.Error(string(raw))
					}
					w.WriteHeader(409)
					_, _ = io.WriteString(w, `{"error":"machine_no_match"}`)
				default:
					t.Error(r.URL.Path)
				}
			})
			pre, err := c.preflight(t.Context())
			if err != nil || pre.quoteFilters != filtered {
				t.Fatal(pre, err)
			}
			a := farmApproval{GPU: "RTX 4090", Region: "Europe"}
			_, err = c.quote(t.Context(), gpuID, gpuIsolatedBundleSHA, 120, pre.filters(a))
			if err == nil || gpuFailure(err).Code != "machine_no_match" || calls.Load() != 1 {
				t.Fatal(err, calls.Load())
			}
		})
	}
}

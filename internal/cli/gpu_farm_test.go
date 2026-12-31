package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

func TestFarmRanges(t *testing.T) {
	for _, tc := range []struct {
		n, workers int
		want       [][]int
	}{
		{7, 3, [][]int{{1, 2, 3}, {4, 5}, {6, 7}}}, {3, 2, [][]int{{1, 2}, {3}}}, {1, 1, [][]int{{1}}},
	} {
		got := farmSplit(farmFrames(1, tc.n), tc.workers)
		if !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("got %v", got)
		}
	}
	if !reflect.DeepEqual(farmSplit([]int{2, 4, 9, 13}, 2), [][]int{{2, 4}, {9, 13}}) {
		t.Fatal("sparse recovery")
	}
	for _, pair := range [][2]int{{0, 1}, {1, 0}, {9, 8}, {1, 2001}, {1, 1000000}} {
		if farmFrames(pair[0], pair[1]) != nil {
			t.Fatal(pair)
		}
	}
}

func TestFarmJournalExclusive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := openFarm(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = openFarm(dir); err == nil {
		t.Fatal("concurrent lock")
	}
	if err = j.write("test.json", 42); err != nil {
		t.Fatal(err)
	}
	if err = j.write("test.json", 99); err == nil {
		t.Fatal("overwrite")
	}
	j.close()
	j, err = openFarm(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	var v int
	if err = j.read("test.json", &v); err != nil || v != 42 {
		t.Fatal(v, err)
	}
	if err = os.Symlink("test.json", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if j.read("link", &v) == nil {
		t.Fatal("link")
	}
}

type farmStub struct {
	owner     string
	available int64
	counts    []string
	filters   []machineQuoteFilters
	supports  bool
	quoted    machineQuote
	history   []machineRun
	lose      bool
}

func (s *farmStub) preflight(context.Context) (farmPreflight, error) {
	return farmPreflight{owner: s.owner, available: s.available, quoteFilters: s.supports}, nil
}
func (s *farmStub) list(context.Context) ([]machineRun, error) { return s.history, nil }
func (s *farmStub) upload(context.Context, string, string) (string, error) {
	s.counts = append(s.counts, "upload")
	return "ab001000-1000-4000-8000-000000000001", nil
}

func (s *farmStub) quote(_ context.Context, _, sha string, _ int, filters machineQuoteFilters) (machineQuote, error) {
	s.filters = append(s.filters, filters)
	s.counts = append(s.counts, "quote")
	q := s.quoted
	q.SHA256 = sha
	q.QuoteID = fmt.Sprintf("ab001000-1000-4000-8000-%012d", len(s.counts))
	return q, nil
}

func (s *farmStub) start(_ context.Context, q machineQuote, _ bool) (string, error) {
	s.counts = append(s.counts, "start")
	id := fmt.Sprintf("cd001000-1000-4000-8000-%012d", len(s.counts))
	s.history = append(s.history, machineRun{ID: id, QuoteID: q.QuoteID, SHA256: q.SHA256, ProjectID: "ab001000-1000-4000-8000-000000000001", Status: "ready", Minutes: q.Minutes, Storage: q.Storage, MaxMicros: q.MaxMicros, GPU: q.GPU, Region: q.Region})
	if s.lose {
		return "", errors.New("response lost")
	}
	return id, nil
}

func (s *farmStub) get(_ context.Context, id string) (machineRun, error) {
	for _, r := range s.history {
		if r.ID == id {
			return r, nil
		}
	}
	return machineRun{}, errors.New("missing")
}

func (*farmStub) download(context.Context, string, string, string, *machineFile) error {
	return errors.New("no file")
}

func farmFixture(t *testing.T) (*farmJournal, farmPlan, *farmStub, farmApproval) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	j, err := openFarm(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(j.close)
	p := farmPlan{ID: strings.Repeat("a", 32), First: 1, Last: 4, Scene: strings.Repeat("d", 64)}
	for i, frames := range farmSplit(farmFrames(1, 4), 2) {
		spec := farmRange{Plan: p.ID, Index: i, Frames: frames, Width: 640, Height: 360, Samples: 16, Minutes: 73}
		path := j.archive(i)
		if err := os.WriteFile(path, []byte{byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
		sha, err := farmHash(path)
		if err != nil {
			t.Fatal(err)
		}
		p.Parts = append(p.Parts, farmPart{Spec: spec, SHA: sha})
	}
	s := &farmStub{owner: "demo@example.org", available: 5000000, quoted: machineQuote{CollectionSeconds: farmCollectionSeconds, Minutes: 73, HourlyMicros: 500000, MaxMicros: 1000000, Storage: machineMediumStorage, Runtime: machineBlenderRuntime, GPU: "RTX 3090", Region: "Europe", ExpiresAt: time.Now().Add(time.Minute).UTC().Format(time.RFC3339)}}
	a := farmApproval{Digest: p.digest(), Email: s.owner, External: true, Hourly: 500000, Budget: 2000000, GPU: "RTX 3090", Region: "Europe", Before: time.Now().Add(time.Hour)}
	return j, p, s, a
}

func TestFarmConsentBeforeSpend(t *testing.T) {
	for _, bad := range []string{"account", "balance", "price", "region", "gpu", "expired", "total", "external", "digest", "archive", "duplicate"} {
		t.Run(bad, func(t *testing.T) {
			j, p, s, a := farmFixture(t)
			switch bad {
			case "account":
				s.owner = "someone@example.org"
			case "balance":
				s.available = a.Budget - 1
			case "price":
				s.quoted.HourlyMicros++
			case "region":
				s.quoted.Region = "Asia"
			case "gpu":
				s.quoted.GPU = "RTX 4090"
			case "expired":
				a.Before = time.Now()
			case "total":
				a.Budget--
			case "external":
				a.External = false
			case "digest":
				p.Parts[0].Spec.Frames[0]++
			case "archive":
				if err := os.WriteFile(j.archive(1), []byte("altered"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "duplicate":
				s.history = []machineRun{{SHA256: p.Parts[0].SHA}}
			}
			if j.launch(t.Context(), p, a, s) == nil || slices.Contains(s.counts, "start") {
				t.Fatal(s.counts)
			}
		})
	}
}

func TestFarmOnceOnly(t *testing.T) {
	for _, lose := range []bool{false, true} {
		j, p, s, a := farmFixture(t)
		s.lose = lose
		err := j.launch(t.Context(), p, a, s)
		if (err != nil) != lose {
			t.Fatal(err, s.counts)
		}
		n := len(s.history)
		if n != 2 && !lose || n != 1 && lose {
			t.Fatal(s.counts)
		}
		if j.launch(t.Context(), p, a, s) == nil || len(s.history) != n {
			t.Fatal("repeat")
		}
		runs, err := j.runs(t.Context(), p, s)
		if err != nil || runs[0].ID != s.history[0].ID {
			t.Fatal(err)
		}
		if lose {
			s.history = nil
			if runs, err = j.runs(t.Context(), p, s); err != nil || runs[0].Status != "uncertain" {
				t.Fatal("ambiguous response")
			}
		}
	}
}

func TestFarmPendingAndSettlement(t *testing.T) {
	j, p, s, a := farmFixture(t)
	if err := j.launch(t.Context(), p, a, s); err != nil {
		t.Fatal(err)
	}
	if err := j.root.Mkdir("frames", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := j.write("plan.json", p); err != nil {
		t.Fatal(err)
	}
	loaded, err := j.load()
	if err != nil || loaded.digest() != p.digest() {
		t.Fatal(err)
	}
	v, err := j.inspect(t.Context(), p, s, false)
	if err != nil || v.Settled || v.Complete || len(v.Parts) != 2 {
		t.Fatal(v, err)
	}
	for i := range s.history {
		s.history[i].Status = "failed"
		s.history[i].CostMicros = 42
	}
	v, err = j.inspect(t.Context(), p, s, true)
	if err != nil || !v.Settled || v.Complete || v.Cost != 84 || len(v.Missing) != 4 || len(s.history) != 2 {
		t.Fatal(v, err)
	}
	s.history[0].ProjectID = s.history[1].ID
	if _, err = j.inspect(t.Context(), p, s, true); err == nil {
		t.Fatal("unrelated rental")
	}
}

func (s *farmStub) account(context.Context) (string, error) { return s.owner, nil }
func TestFarmOfflinePlan(t *testing.T) {
	dir := t.TempDir()
	scene, out := filepath.Join(dir, "scene.blend"), filepath.Join(dir, "plan")
	if err := os.WriteFile(scene, []byte("BLENDER-v405fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	result, err := runGPU(t, "", machineNoRequest(t), "machines", "farm", "plan", scene, "--out", out, "--first", "1", "--last", "144", "--json")
	if err != nil || !strings.Contains(result, "plan_sha256") {
		t.Fatal(result, err)
	}
	j, err := openFarm(out)
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	p, err := j.load()
	if err != nil || !strings.Contains(result, p.digest()) || len(p.Parts) != 2 {
		t.Fatal(result, err)
	}
	if p.Parts[0].Spec.Frames[71] != 72 || p.Parts[1].Spec.Frames[0] != 73 {
		t.Fatal("split")
	}
}

func TestFarmCollectUnionAndRetry(t *testing.T) {
	j, _, s, _ := farmFixture(t)
	if err := j.root.Mkdir("frames", 0o700); err != nil {
		t.Fatal(err)
	}
	spec, m, a, b := farmVerifyFixture(t)
	cache := func(kind string, entry farmTestEntry) *machineFile {
		path := farmVerifyArchive(t, "", m, entry)
		hash, err := farmHash(path)
		if err != nil {
			t.Fatal(err)
		}
		dest := j.path("0-" + kind + "-" + hash + ".zip")
		data, err := os.ReadFile(path)
		if err != nil || os.WriteFile(dest, data, 0o600) != nil {
			t.Fatal("cache")
		}
		return &machineFile{SHA256: hash, Bytes: int64(len(data))}
	}
	r := machineRun{Output: cache("output", a), Checkpoint: cache("checkpoint", b)}
	for range 2 {
		ns, err := j.collect(t.Context(), s, r, spec)
		if err != nil || !slices.Equal(ns, []int{9, 14}) {
			t.Fatal(ns, err)
		}
	}
	r.Output = nil
	r.Checkpoint = nil
	if ns, e := j.collect(t.Context(), s, r, spec); e != nil || !slices.Equal(ns, []int{9, 14}) {
		t.Fatal("expired remote metadata", ns, e)
	}
	r.Output = cache("output", a)
	if err := os.WriteFile(j.path("0-output-"+r.Output.SHA256+".zip"), []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.collect(t.Context(), s, r, spec); err == nil {
		t.Fatal("changed download")
	}
}

func TestFarmResumeOnlyMissing(t *testing.T) {
	j, p, _, _ := farmFixture(t)
	if err := j.root.Mkdir("frames", 0o700); err != nil {
		t.Fatal(err)
	}
	scene := j.path("studio.blend")
	if err := os.WriteFile(scene, []byte("BLENDER-v405fake"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.Scene, _ = farmHash(scene)
	p.Carried = map[int]string{}
	for _, n := range []int{1, 3} {
		f := filepath.Join(j.frames(), farmFrameName(n))
		if err := os.WriteFile(f, []byte("verified"), 0o600); err != nil {
			t.Fatal(err)
		}
		p.Carried[n], _ = farmHash(f)
	}
	out := filepath.Join(t.TempDir(), "next")
	q, err := farmPrepare(scene, out, p, p.Parts[0].Spec, 1, j)
	if err != nil || !slices.Equal(q.Parts[0].Spec.Frames, []int{2, 4}) || q.ID == p.ID {
		t.Fatal(q, err)
	}
	next, err := openFarm(out)
	if err != nil {
		t.Fatal(err)
	}
	defer next.close()
	if _, err = next.load(); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(next.frames(), farmFrameName(3)), []byte("tamper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = next.load(); err == nil {
		t.Fatal("changed inherited frame")
	}
}

func TestFarmAssembleRequiresVerifiedFrames(t *testing.T) {
	j, p, _, _ := farmFixture(t)
	target := j.path("movie.mp4")
	if j.assemble(t.Context(), p, target, 24) == nil {
		t.Fatal("missing verification")
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestFarmVideoOffline(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg not installed")
	}
	j, p, _, _ := farmFixture(t)
	if err := j.root.Mkdir("frames", 0o700); err != nil {
		t.Fatal(err)
	}
	spec, _, a, b := farmVerifyFixture(t)
	p.Parts[0].Spec.Width = spec.Width
	p.Parts[0].Spec.Height = spec.Height
	v := farmReport{Complete: true, hashes: make(map[int]string)}
	for i, data := range [][]byte{a.data, b.data, a.data, b.data} {
		path := filepath.Join(j.frames(), farmFrameName(i+1))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		v.hashes[i+1], _ = farmHash(path)
	}
	if err := j.saveVerified(p, v); err != nil {
		t.Fatal(err)
	}
	path := j.path("film.mp4")
	if err := j.assemble(t.Context(), p, path, 24); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Size() < 100 {
		t.Fatal(err)
	}
	if err := j.assemble(t.Context(), p, path, 24); err == nil {
		t.Fatal("overwrite")
	}
	if err := os.WriteFile(filepath.Join(j.frames(), farmFrameName(4)), a.data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := j.assemble(t.Context(), p, j.path("new.mp4"), 24); err == nil {
		t.Fatal("tampered frame")
	}
}

type declineSecond struct{ *farmStub }

func (s declineSecond) start(ctx context.Context, q machineQuote, b bool) (string, error) {
	if len(s.history) > 0 {
		return "", &farmRejected{cause: errors.New("402")}
	}
	return s.farmStub.start(ctx, q, b)
}

func TestFarmDeclinedReservation(t *testing.T) {
	j, p, s, a := farmFixture(t)
	err := j.launch(t.Context(), p, a, declineSecond{s})
	if err == nil || !strings.Contains(gpuFailure(err).Message, s.history[0].ID) {
		t.Fatal("expected decline with previous ID")
	}
	if len(s.history) != 1 {
		t.Fatal("expected one purchase")
	}
	runs, err := j.runs(t.Context(), p, s)
	if err != nil || runs[0].ID == "" || runs[1].ID != "" {
		t.Fatal(runs, err)
	}
}

func TestFarmCheckRegionBeforeUpload(t *testing.T) {
	j, p, s, a := farmFixture(t)
	a.Region = "Europ"
	if j.launch(t.Context(), p, a, s) == nil || len(s.counts) > 0 {
		t.Fatal("invalid region uploaded")
	}
}

func TestFarmIndependentRecovery(t *testing.T) {
	for _, scenario := range []string{"unknown", "corrupt", "checkpoint", "overlap"} {
		t.Run(scenario, func(t *testing.T) {
			j, p, s, a := farmFixture(t)
			for i := range p.Parts {
				p.Parts[i].Spec.Width = 96
				p.Parts[i].Spec.Height = 64
			}
			a.Digest = p.digest()
			if err := j.root.Mkdir("frames", 0o700); err != nil {
				t.Fatal(err)
			}
			var client farmAPI = s
			if scenario == "overlap" {
				client = &farmBootStub{s, `{"status":"provisioning","billing_started_at":"2026-01-01T01:00:00Z","bootstrap_slot_released":true}`}
				a.Before = time.Now().Add(5 * time.Second)
			}
			if err := j.launch(t.Context(), p, a, client); err != nil {
				t.Fatal(err)
			}
			_, _, pngA, pngB := farmVerifyFixture(t)
			save := func(i int, kind string, bad bool) *machineFile {
				part := p.Parts[i]
				raw, e := json.Marshal(part.Spec)
				if e != nil {
					t.Fatal(e)
				}
				pngA.name = farmFrameName(part.Spec.Frames[0])
				pngB.name = farmFrameName(part.Spec.Frames[1])
				fault := ""
				if bad {
					fault = "truncated"
				}
				path := farmVerifyArchive(t, fault, farmTestEntry{"manifest.json", raw}, pngA, pngB)
				data, _ := os.ReadFile(path)
				sha, _ := farmHash(path)
				name := fmt.Sprintf("%d-%s-%s.zip", i, kind, sha)
				if err := os.WriteFile(j.path(name), data, 0o600); err != nil {
					t.Fatal(err)
				}
				return &machineFile{SHA256: sha, Bytes: int64(len(data))}
			}
			for i := range s.history {
				s.history[i].Status = "stopped"
				s.history[i].Output = save(i, "output", i == 0 && scenario != "unknown")
			}
			if scenario == "overlap" {
				s.history[0].Status = "failed"
				s.history[0].FailureCode = "isolation_unavailable"
				s.history[0].Output = nil
			}
			if scenario == "checkpoint" {
				s.history[0].Checkpoint = save(0, "checkpoint", false)
			}
			if scenario == "unknown" {
				if err := j.root.Remove(farmReceiptName(1)); err != nil {
					t.Fatal(err)
				}
				s.history = s.history[:1]
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			v, err := j.wait(ctx, p, s)
			if err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "unknown":
				if v.Settled || v.Parts[1].Status != "uncertain" || v.Parts[0].Rental == "" || len(v.Parts[0].Verified) != 2 {
					t.Fatal(v)
				}
			case "overlap":
				if !v.Settled || v.Complete || len(s.history) != 2 || !slices.Equal(v.Parts[1].Verified, []int{3, 4}) || !slices.Equal(v.Missing, []int{1, 2}) {
					t.Fatal(v)
				}
			case "corrupt":
				next, e := v.resumePlan(p)
				if e != nil || !slices.Equal(next.Damaged, []int{0}) {
					t.Fatal("missing damaged range notice", next, e)
				}
				if !v.Settled || v.Complete || len(v.Parts[1].Verified) != 2 || len(v.Missing) != 2 {
					t.Fatal(v)
				}
			case "checkpoint":
				if !v.Complete || len(v.Parts[0].Verified) != 2 {
					t.Fatal(v)
				}
			}
		})
	}
}

type farmBusyRead struct {
	*farmStub
	failures int
	called   int
}

func (s *farmBusyRead) get(ctx context.Context, id string) (machineRun, error) {
	s.called++
	if s.failures > 0 {
		s.failures--
		return machineRun{}, &api.Error{Status: 503}
	}
	return s.farmStub.get(ctx, id)
}

func TestFarmWaitReadFailure(t *testing.T) {
	for _, failures := range []int{1, 99} {
		j, p, s, a := farmFixture(t)
		if err := j.launch(t.Context(), p, a, s); err != nil {
			t.Fatal(err)
		}
		for i := range s.history {
			s.history[i].Status = "stopped"
		}
		c := &farmBusyRead{s, failures, 0}
		v, err := j.wait(t.Context(), p, c)
		if failures == 1 && (err != nil || !v.Settled || c.called < 3) {
			t.Fatal(v, err, c.called)
		}
		if failures == 99 && (err == nil || v.Settled || c.called > 9) {
			t.Fatal(v, err, c.called)
		}
	}
}

func TestFarmResumeBlocksFailedDownload(t *testing.T) {
	j, p, s, a := farmFixture(t)
	if err := j.launch(t.Context(), p, a, s); err != nil {
		t.Fatal(err)
	}
	for i := range s.history {
		s.history[i].Status = "stopped"
	}
	s.history[0].Output = &machineFile{SHA256: strings.Repeat("a", 64), Bytes: 999}
	v, err := j.inspect(t.Context(), p, s, true)
	if err != nil || v.Parts[0].Collection == "" {
		t.Fatal(v, err)
	}
	if _, err = v.resumePlan(p); err == nil {
		t.Fatal("must recover uncollected data first")
	}
}

func TestFarmFiltersEveryQuoteAndChecksEveryResponse(t *testing.T) {
	for _, supported := range []bool{true, false} {
		for _, mismatch := range []bool{true, false} {
			j, p, s, a := farmFixture(t)
			s.supports = supported
			want := machineQuoteFilters{}
			if supported {
				want = machineQuoteFilters{GPU: a.GPU, Region: a.Region}
			}
			count := len(p.Parts)
			if mismatch {
				s.quoted.Region = "Asia"
				count = 1
			}
			err := j.launch(t.Context(), p, a, s)
			if (err != nil) != mismatch || len(s.filters) != count || mismatch && slices.Contains(s.counts, "start") {
				t.Fatal(err, s.filters, s.counts)
			}
			for _, f := range s.filters {
				if f != want {
					t.Fatal(f, want)
				}
			}
		}
	}
}

type busyFarmQuote struct{ *farmStub }

func (b busyFarmQuote) quote(context.Context, string, string, int, machineQuoteFilters) (machineQuote, error) {
	return machineQuote{}, errFarmBusy
}

func TestFarmBusyDoesNotAssumeBootstrapSlot(t *testing.T) {
	j, p, s, a := farmFixture(t)
	err := j.launch(t.Context(), p, a, busyFarmQuote{s})
	if err == nil || gpuFailure(err).Code != "farm_busy" || strings.Contains(gpuFailure(err).Message, "bootstrap") || slices.Contains(s.counts, "start") {
		t.Fatal(err, s.counts)
	}
}

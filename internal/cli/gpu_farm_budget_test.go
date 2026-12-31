package cli

import (
	"math"
	"os"
	"strings"
	"testing"
)

func TestFarmSharedBudget(t *testing.T) {
	// At 73 service minutes each maximum hold covers exactly two hours.
	for _, tc := range []struct {
		name                          string
		budget, available, secondRate int64
		starts                        int
		wantError                     string
	}{
		{"unused margin funds a dearer host", 2_500_000, 2_500_000, 750_000, 2, ""},
		{"first quote estimate too high", 1_999_999, 2_500_000, 300_000, 0, "farm_budget_exceeded"},
		{"no recycling savings after settlement", 2_499_999, 2_500_000, 750_000, 1, "farm_budget_exceeded"},
		{"hourly limit still binding", 2_900_000, 2_900_000, 750_001, 1, "farm_offer_changed"},
		{"preflight before upload", 2_500_000, 2_499_999, 750_000, 0, "invalid_arguments"},
		{"no budget", 0, math.MaxInt64, 750_000, 0, "invalid_arguments"},
		{"negative budget", math.MinInt64, math.MaxInt64, 750_000, 0, "invalid_arguments"},
		{"extra budget requires only maximum possible holds", math.MaxInt64, 3_000_000, 750_000, 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, p, s, a := farmFixture(t)
			a.SharedBudget, a.Budget, a.Hourly = true, tc.budget, 750_000
			s.available = tc.available
			a.notify = func(i int, _ string) {
				s.history[i].Status = "stopped"
				s.history[i].CostMicros = 1
				s.quoted.HourlyMicros, s.quoted.MaxMicros = tc.secondRate, 2*tc.secondRate
			}
			err := j.launch(t.Context(), p, a, s)
			if (err == nil) != (tc.wantError == "") || err != nil && gpuFailure(err).Code != tc.wantError || len(s.history) != tc.starts {
				t.Fatal(err, s.counts)
			}
			if tc.wantError == "farm_budget_exceeded" {
				msg := gpuFailure(err).Message
				if tc.starts == 0 {
					wantAll(t, "first quote", msg, "estimate", gpuEUR(2_000_000), gpuEUR(tc.budget), gpuEUR(499_999)+"/hour", "No rentals started")
				} else {
					wantAll(t, "later quote", msg, "range 2", gpuEUR(tc.budget), gpuEUR(1_499_999), gpuEUR(749_999)+"/hour", "No purchase attempted")
				}
			}
			if tc.wantError == "invalid_arguments" {
				if len(s.counts) > 0 {
					t.Fatal("preflight allowed upload")
				}
				return
			}
			if tc.starts < 2 && j.exists(farmQuoteName(tc.starts)) {
				t.Fatal("wrote an unapproved intent")
			}
			if tc.starts == 1 && !strings.Contains(gpuFailure(err).Message, s.history[0].ID) {
				t.Fatal("missing rental ID")
			}
			if j.launch(t.Context(), p, a, s) == nil || len(s.history) != tc.starts {
				t.Fatal("replayed purchase")
			}
			runs, err := j.runs(t.Context(), p, s)
			if err != nil {
				t.Fatal(err)
			}
			for i, r := range runs {
				if (r.ID != "") != (i < tc.starts) {
					t.Fatal(runs)
				}
			}
		})
	}
}

func TestFarmSharedBudgetJournal(t *testing.T) {
	j, p, s, a := farmFixture(t)
	a.SharedBudget, a.Hourly = true, 750_000
	if err := j.launch(t.Context(), p, a, s); err != nil {
		t.Fatal(err)
	}
	// Simulate damaged approval. Both holds fit individually but together
	// exceed the total by one micro.
	a.Owner = farmAccount(s.owner)
	a.Budget--
	if err := j.root.Remove("approval.json"); err != nil {
		t.Fatal(err)
	}
	if err := j.write("approval.json", a); err != nil {
		t.Fatal(err)
	}
	if _, err := j.runs(t.Context(), p, s); err == nil {
		t.Fatal("accepted over-budget journal")
	}
}

func TestFarmSharedBudgetRequiresOptIn(t *testing.T) {
	var g gpuCommands
	flag := g.farmStart().Flags().Lookup("shared-budget")
	if flag == nil || flag.DefValue != "false" {
		t.Fatal(flag)
	}
	j, p, s, a := farmFixture(t)
	a.Hourly = 750_000
	if j.launch(t.Context(), p, a, s) == nil || len(s.counts) != 0 {
		t.Fatal("default changed")
	}
	a.Budget = 3_000_000
	if err := j.launch(t.Context(), p, a, s); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(j.path("approval.json"))
	if err != nil || strings.Contains(string(raw), "shared_budget") {
		t.Fatal("changed legacy journal", err)
	}
	if _, err = j.runs(t.Context(), p, s); err != nil {
		t.Fatal(err)
	}
}

func TestFarmSharedBudgetCountsAllEarlierHolds(t *testing.T) {
	j, p, s, a := farmFixture(t)
	base := p.Parts[0].Spec
	p.Parts = nil
	for i := range 4 {
		base.Index = i
		base.Frames = []int{i + 1}
		if err := os.WriteFile(j.archive(i), []byte{byte(i)}, 0o600); err != nil {
			t.Fatal(err)
		}
		sha, err := farmHash(j.archive(i))
		if err != nil {
			t.Fatal(err)
		}
		p.Parts = append(p.Parts, farmPart{Spec: base, SHA: sha})
	}
	// The estimate fits at 4M micros. The first three holds total 3.4M
	// and leave exactly 1M for the last, whose maximum is 1.2M.
	a.Digest, a.SharedBudget, a.Hourly, a.Budget = p.digest(), true, 600_000, 4_400_000
	a.notify = func(_ int, _ string) {
		s.quoted.HourlyMicros, s.quoted.MaxMicros = 600_000, 1_200_000
	}
	err := j.launch(t.Context(), p, a, s)
	if err == nil || gpuFailure(err).Code != "farm_budget_exceeded" || len(s.history) != 3 || j.exists(farmQuoteName(3)) {
		t.Fatal(err, s.counts)
	}
	for _, run := range s.history {
		if !strings.Contains(gpuFailure(err).Message, run.ID) {
			t.Fatal("missing rental ID")
		}
	}
}

func TestFarmAffordableRate(t *testing.T) {
	for _, tc := range []struct {
		remaining        int64
		workers, minutes int
		want             string
	}{
		{0, 1, 90, "No positive hourly price fits"},
		{3_425_000, 2, 90, gpuEUR(750_000) + "/hour"},
		{3_424_999, 2, 90, gpuEUR(749_999) + "/hour"},
		{35_133_333_336, 4, 480, gpuEUR(1_000_000_000) + "/hour"},
	} {
		if got := farmAffordableRate(tc.remaining, tc.workers, tc.minutes); !strings.Contains(got, tc.want) {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

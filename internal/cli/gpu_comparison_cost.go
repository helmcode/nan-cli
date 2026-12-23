package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/spf13/cobra"
)

const comparisonSummaryLimit = 512 << 10

func (g gpuCommands) comparisonCost() *cobra.Command {
	var file string
	cmd := g.command("comparison-cost", "Check the rental cost of a paired comparison", cobra.NoArgs, func(a *app, c *cobra.Command, _ []string) error {
		if file == "" || strings.HasPrefix(file, "-") || strings.Contains(file, "://") || gpuCredential.MatchString(file) {
			return gpuInvalid("provide --summary with a local JSON file from nan gpu compare --paired")
		}
		raw, err := readGPURegularFile(file, comparisonSummaryLimit)
		var s compareSummary
		if err != nil || !compareJSON(raw, &s) || !s.validForCost() {
			return gpuInvalid("use the paired --json summary with evidence for both arms (up to 512 KiB). The --out JSONL file contains individual cases")
		}
		path := "/comparisons/" + s.Base.Evidence.RentalID + "/cost?comparison_id=" + s.ComparisonID
		var wire json.RawMessage
		if err := a.client.GPU(c.Context(), http.MethodGet, path, nil, &wire); err != nil {
			return err
		}
		var bill comparisonBill
		if !compareJSON(wire, &bill) || !bill.matches(s) {
			return gpuProblem("comparison_cost_mismatch", "could not verify the rental cost for this comparison", nil)
		}
		result := bill.result(s)
		if a.p.JSONMode() {
			return a.p.JSON(result)
		}
		result.print(a.p)
		return nil
	})
	cmd.Long = `Use the --json summary from nan gpu compare --paired. Only the rental and
comparison IDs go to NaN via your signed-in session. Check again after release
if settlement is pending. Averages include startup and release and require
a complete comparison with exclusive use of the rental. GPUs bill by time.`
	cmd.Flags().StringVar(&file, "summary", "", "local paired comparison JSON summary")
	return cmd
}

func (s compareSummary) validForCost() bool {
	a, b := s.Base, s.Variant
	x, y := a.Evidence, b.Evidence
	if s.SchemaVersion != 1 || !s.Paired || !validGPUID(s.ComparisonID) || s.ComparisonID[14] != '4' || !strings.ContainsRune("89ab", rune(s.ComparisonID[19])) ||
		!validGPUID(a.Endpoint) || a.Endpoint != b.Endpoint || b.Selector != "dedicated/"+a.Endpoint || a.Selector != b.Selector+":base" ||
		!validGPUID(x.RentalID) || x.RentalID != y.RentalID || x.Engine != "vllm" || y.Engine != "vllm" || x.Variant != "base" || y.Variant != "adapter" ||
		x.BaseRevision == nil || y.BaseRevision == nil || !revision40(*x.BaseRevision) || *x.BaseRevision != *y.BaseRevision || x.AdapterRevision != "" || !revision40(y.AdapterRevision) {
		return false
	}
	if s.Cases < 1 || s.Cases > 1024 || s.ValidPairs < 0 || s.ValidPairs > s.Cases || s.Skipped < 0 || s.Skipped > s.Cases ||
		s.ScoredPairs < 0 || s.ScoredPairs > s.ValidPairs || s.Wins < 0 || s.Losses < 0 || s.Wins > s.ScoredPairs-s.Losses {
		return false
	}
	// An unavailable base request also skips its adapter request.
	if a.Outcomes["skipped"] != s.Skipped || (b.Outcomes["skipped"] != s.Skipped && (s.Status != "stopped" || b.Outcomes["skipped"] != s.Skipped+1)) {
		return false
	}
	for _, arm := range []compareArm{a, b} {
		if arm.Valid < s.ValidPairs || arm.Valid != arm.Outcomes["valid"] || arm.Passed < 0 || arm.Passed > arm.Scored || arm.Scored < s.ScoredPairs || arm.Scored > arm.Valid {
			return false
		}
		remaining := s.Cases
		for _, count := range arm.Outcomes {
			if count < 1 || count > remaining {
				return false
			}
			remaining -= count
		}
		if remaining != 0 {
			return false
		}
	}
	if a.Valid+b.Valid > s.Cases-s.Skipped+s.ValidPairs {
		return false
	}
	switch s.Status {
	case "complete":
		return s.ValidPairs == s.Cases && s.StopReason == ""
	case "stopped":
		return s.ValidPairs < s.Cases && s.StopReason != ""
	case "partial":
		return s.ValidPairs < s.Cases && s.StopReason == "" && s.Skipped == 0
	}
	return false
}

type comparisonBill struct {
	RentalID       string `json:"rental_id"`
	EndpointID     string `json:"endpoint_id"`
	ComparisonID   string `json:"comparison_id"`
	Status         string `json:"status"`
	Currency       string `json:"currency"`
	Requests       *int   `json:"requests"`
	RentalRequests *int   `json:"rental_requests"`
	Cost           *int64 `json:"cost_micros"`
}

func (b comparisonBill) matches(s compareSummary) bool {
	if b.ComparisonID != s.ComparisonID || b.EndpointID != s.Base.Endpoint || b.RentalID != s.Base.Evidence.RentalID || b.Currency != "EUR" ||
		b.Requests == nil || b.RentalRequests == nil || *b.Requests < 0 || *b.Requests > *b.RentalRequests {
		return false
	}
	switch b.Status {
	case "pending", "shared":
		return b.Cost == nil
	case "settled":
		return b.Cost != nil && *b.Cost >= 0 && *b.Cost <= 9007199254740991/100
	}
	return false
}

type comparisonAverage struct {
	Numerator   int64 `json:"numerator_micros"`
	Denominator int   `json:"denominator"`
}

type comparisonCostResult struct {
	AllocationMethod string `json:"allocation_method,omitempty"`
	comparisonBill
	PerValid   *comparisonAverage `json:"average_per_valid"`
	PerHundred *comparisonAverage `json:"average_per_100_valid"`
	PerPair    *comparisonAverage `json:"average_per_pair"`
}

func (b comparisonBill) result(s compareSummary) comparisonCostResult {
	r := comparisonCostResult{comparisonBill: b}
	if b.Status == "settled" && s.Status == "complete" && *b.Requests == 2*s.Cases && *b.Requests == *b.RentalRequests {
		r.AllocationMethod = "exclusive_rental_equal_share"
		r.PerValid = &comparisonAverage{*b.Cost, 2 * s.Cases}
		r.PerHundred = &comparisonAverage{100 * *b.Cost, 2 * s.Cases}
		r.PerPair = &comparisonAverage{*b.Cost, s.Cases}
	}
	return r
}

func (r comparisonCostResult) print(p *Printer) {
	p.Line(fmt.Sprintf("Rental %s   %d/%d requests from this comparison", r.Status, *r.Requests, *r.RentalRequests))
	if r.Status == "pending" {
		p.Note("Check again after release and settlement.")
		return
	}
	if r.Status == "shared" {
		p.Note("Other activity on this rental prevents cost attribution.")
		return
	}
	p.Line("Whole rental including startup and release   " + gpuEUR(*r.Cost))
	if r.PerValid == nil {
		p.Note("No averages. Attribution requires a complete run matching all rental requests.")
		return
	}
	p.Note("Whole rental averages. GPUs bill by time.")
	for _, v := range []struct {
		name  string
		value *comparisonAverage
	}{{"Per valid response", r.PerValid}, {"Per 100 valid responses", r.PerHundred}, {"Per valid pair", r.PerPair}} {
		p.Line(fmt.Sprintf("%-24s %s / %d", v.name, gpuEUR(v.value.Numerator), v.value.Denominator))
	}
}

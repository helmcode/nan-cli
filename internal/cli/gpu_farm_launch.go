package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

// Each shard uses an ordinary detached Machine. The only purchase call in
// this coordinator is behind an exclusive, durable intent for its quote.
type farmAPI interface {
	account(context.Context) (string, error)
	preflight(context.Context) (farmPreflight, error)
	upload(context.Context, string, string) (string, error)
	quote(context.Context, string, string, int, machineQuoteFilters) (machineQuote, error)
	start(context.Context, machineQuote, bool) (string, error)
	list(context.Context) ([]machineRun, error)
	get(context.Context, string) (machineRun, error)
	download(context.Context, string, string, string, *machineFile) error
}
type farmPreflight struct {
	owner        string
	available    int64
	quoteFilters bool
}

// Older servers select globally. In either case launch still checks every
// returned offer against the entire approval before writing purchase intent.
func (p farmPreflight) filters(a farmApproval) machineQuoteFilters {
	if p.quoteFilters {
		return machineQuoteFilters{GPU: a.GPU, Region: a.Region}
	}
	return machineQuoteFilters{}
}

type farmApproval struct {
	notify    func(int, string)
	Digest    string    `json:"plan_sha256"`
	Email     string    `json:"-"`
	Owner     string    `json:"account_sha256"`
	External  bool      `json:"external"`
	Hourly    int64     `json:"hourly_micros"`
	Budget    int64     `json:"budget_micros"`
	GPU       string    `json:"gpu"`
	Region    string    `json:"region"`
	Before    time.Time `json:"buy_before"`
	Alternate bool      `json:"alternate_host"`
}
type farmIntent struct {
	Project string       `json:"project"`
	Quote   machineQuote `json:"quote"`
}

func farmAccount(email string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(email))) }
func (a farmApproval) maximum(p farmPlan) int64 {
	if !p.valid() || a.Hourly <= 0 || a.Hourly > 1_000_000_000 {
		return 0
	}
	return (a.Hourly*int64(p.Parts[0].Spec.Minutes+47) + 59) / 60
}

func (a farmApproval) valid(p farmPlan) bool {
	per := a.maximum(p)
	return per > 0 && a.External && a.Digest == p.digest() && a.Budget >= per*int64(len(p.Parts)) && machineGPU(a.GPU) && machineRegion(a.Region) && !a.Before.IsZero()
}

func (a farmApproval) matches(q machineQuote, part farmPart) bool {
	return validFarmQuote(q, part.SHA, part.Spec.Minutes) && q.GPU == a.GPU && q.Region == a.Region && q.HourlyMicros <= a.Hourly
}

func farmUncertain() error {
	return gpuProblem("farm_uncertain", "a rental may be billing. Check farm status and machines list. Do not copy the journal or start another farm until every purchase is accounted for", nil)
}
func farmQuoteName(i int) string     { return fmt.Sprintf("intent-%d.json", i) }
func farmReceiptName(i int) string   { return fmt.Sprintf("rental-%d.json", i) }
func farmTerminal(m machineRun) bool { return m.Status == "stopped" || m.Status == "failed" }

// Wait for our own previous boot only. Never queue on missing inventory or
// turn a rejected purchase into another request.
func farmAwaitBoot(ctx context.Context, c farmAPI, id string) error {
	for {
		r, err := farmRead(ctx, c, id)
		if err != nil {
			return err
		}
		if r.Status == "ready" || farmTerminal(r) {
			return nil
		}
		select {
		case <-ctx.Done():
			return gpuProblem("farm_deadline", "launch interrupted. Check farm status for running rentals", nil)
		case <-time.After(5 * time.Second):
		}
	}
}

func (j *farmJournal) launch(ctx context.Context, p farmPlan, a farmApproval, c farmAPI) (outcome error) {
	if !a.valid(p) || a.Email == "" || !time.Now().Before(a.Before) || j.exists("approval.json") {
		return gpuInvalid("approve a fresh plan, account, exact GPU, region, external upload, deadline and enough budget for every hold. For a previous launch use farm status")
	}
	for i, r := range p.Parts {
		if sha, err := farmHash(j.archive(i)); err != nil || sha != r.SHA || j.exists(farmQuoteName(i)) || j.exists(farmReceiptName(i)) {
			return farmInvalid()
		}
	}
	ctx, cancel := context.WithDeadline(ctx, a.Before)
	defer cancel()
	pre, err := c.preflight(ctx)
	if err != nil {
		return err
	}
	a.Owner = farmAccount(pre.owner)
	per := a.maximum(p)
	if pre.owner != a.Email || pre.available < per*int64(len(p.Parts)) {
		return gpuInvalid("check the signed-in account and available GPU balance for all holds")
	}
	history, err := c.list(ctx)
	if err != nil {
		return err
	}
	for _, r := range history {
		for _, part := range p.Parts {
			if r.SHA256 == part.SHA {
				return farmUncertain()
			}
		}
	}
	projects := make([]string, len(p.Parts))
	for i, r := range p.Parts {
		projects[i], err = c.upload(ctx, j.archive(i), r.SHA)
		if err != nil {
			return err
		}
	}
	if err = j.write("approval.json", a); err != nil {
		return err
	}
	started := make([]string, 0, len(p.Parts))
	defer func() {
		if outcome != nil && len(started) > 0 {
			d := gpuFailure(outcome)
			outcome = gpuProblem(d.Code, d.Message+". Started machine IDs "+strings.Join(started, ", ")+". Check farm status and run farm wait to collect confirmed results.", outcome)
		}
	}()
	var last string
	for i, r := range p.Parts {
		if last != "" {
			if err = farmAwaitBoot(ctx, c, last); err != nil {
				return err
			}
		}
		q, e := c.quote(ctx, projects[i], r.SHA, r.Spec.Minutes, pre.filters(a))
		if errors.Is(e, errFarmBusy) {
			return gpuProblem("farm_busy", "GPU capacity is busy. No purchase attempted for this range. Check existing ranges with farm status", nil)
		}
		if e != nil {
			return e
		}
		expires, e := time.Parse(time.RFC3339, q.ExpiresAt)
		if e != nil || !time.Now().Before(expires) || !a.matches(q, r) || q.MaxMicros > per {
			if validFarmQuote(q, r.SHA, r.Spec.Minutes) {
				return gpuProblem("farm_offer_changed", fmt.Sprintf("declined %s in %s at %s/hour outside approved terms or validity. Check farm status", q.GPU, q.Region, gpuEUR(q.HourlyMicros)), nil)
			}
			return gpuProblem("farm_offer_changed", "quote outside approved terms. Check farm status before planning missing frames", nil)
		}
		if ctx.Err() != nil || !time.Now().Before(a.Before) {
			return farmUncertain()
		}
		if err = j.write(farmQuoteName(i), farmIntent{Project: projects[i], Quote: q}); err != nil {
			return err
		}
		last, err = c.start(ctx, q, a.Alternate)
		var declined *farmRejected
		if errors.As(err, &declined) {
			if j.write(farmReceiptName(i), "declined:"+q.QuoteID) != nil {
				return farmUncertain()
			}
			return declined.cause
		}
		if err == nil && validGPUID(last) {
			started = append(started, last)
		}
		if err != nil || !validGPUID(last) || j.write(farmReceiptName(i), last) != nil {
			return farmUncertain()
		}
		if a.notify != nil {
			a.notify(i, last)
		}
	}
	return nil
}

// An absent entry in the last 50 rentals is not proof of failure. Never
// replay start to reconcile a lost response, even after expiry.
func (j *farmJournal) runs(ctx context.Context, p farmPlan, c farmAPI) ([]machineRun, error) {
	var a farmApproval
	if !j.exists("approval.json") {
		return nil, gpuInvalid("this farm has not been started")
	}
	if j.read("approval.json", &a) != nil || !a.valid(p) {
		return nil, farmInvalid()
	}
	owner, err := c.account(ctx)
	if err != nil {
		return nil, err
	}
	if a.Owner != farmAccount(owner) {
		return nil, gpuInvalid("sign in with the account that launched this farm")
	}
	runs := make([]machineRun, len(p.Parts))
	for i, r := range p.Parts {
		var id string
		var intent farmIntent
		if !j.exists(farmQuoteName(i)) {
			if j.exists(farmReceiptName(i)) {
				return nil, farmUncertain()
			}
			continue
		}
		if j.read(farmQuoteName(i), &intent) != nil || !a.matches(intent.Quote, r) {
			runs[i].Status = "uncertain"
			continue
		}
		receiptErr := j.read(farmReceiptName(i), &id)
		if receiptErr == nil && id == "declined:"+intent.Quote.QuoteID {
			continue
		}
		runs[i] = machineRun{QuoteID: intent.Quote.QuoteID, Status: "uncertain"}
		if receiptErr != nil || !validGPUID(id) {
			history, e := c.list(ctx)
			if e != nil {
				continue
			}
			id = ""
			for _, m := range history {
				if m.QuoteID == intent.Quote.QuoteID {
					if id != "" {
						return nil, farmUncertain()
					}
					id = m.ID
				}
			}
			if !validGPUID(id) {
				continue
			}
		}
		runs[i].ID = id
		m, e := farmRead(ctx, c, id)
		if e != nil {
			continue
		}
		q := intent.Quote
		if m.ID != id || m.QuoteID != q.QuoteID || m.ProjectID != intent.Project || m.SHA256 != q.SHA256 || m.MaxMicros != q.MaxMicros || m.Storage != q.Storage || m.Minutes != q.Minutes || m.Region != q.Region || m.GPU != q.GPU {
			return nil, farmUncertain()
		}
		runs[i] = m
	}
	return runs, nil
}

func farmRead(ctx context.Context, c farmAPI, id string) (machineRun, error) {
	for attempt := 0; ; attempt++ {
		m, err := c.get(ctx, id)
		if err == nil || !api.MachineReadTransient(err) || attempt >= 3 {
			return m, err
		}
		select {
		case <-ctx.Done():
			return machineRun{}, ctx.Err()
		case <-time.After(500 * time.Millisecond << attempt):
		}
	}
}

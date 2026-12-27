package pulse

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	catalog "github.com/helmcode/nan-cli/internal/models"
	"github.com/helmcode/nan-cli/internal/runs"
	"github.com/helmcode/nan-cli/internal/tools"
)

// snapshot is everything the dashboard knows, fetched together.
//
// One load, not one per area: Home is built from all of it at once - the
// session, the key, the tools, the usage - so a page that loaded piecemeal
// would spend its first seconds saying nothing needs you, and then change
// its mind.
type snapshot struct {
	me        *api.Me
	usage     *api.Usage
	keyStatus *api.KeyStatus
	// credits is the member's credits this period, and discord their
	// Discord link. Either can be missing: neither failing is worth a
	// signal, the area just shows less.
	credits *api.Credits
	discord *api.Discord
	models  []modelInfo
	// tools is every supported tool and its state on this machine, read
	// here rather than on every frame: it means reading their configs.
	tools []tools.Status

	// release is the newest CLI release, when it was asked for this load;
	// askedRelease says whether it was, since "no answer" is also one.
	release      *api.Release
	askedRelease bool

	// token is the session this load was made with, so a refusal that
	// arrives after a newer sign-in does not end the newer session.
	token string
	// expired is the platform refusing that session.
	expired bool
	// keyRefused is the cluster refusing the API key on this machine.
	keyRefused bool

	// err is the first thing that failed. Everything that did arrive is
	// still shown: a dashboard with no usage is more use than none.
	err error
}

// modelInfo is one model as Models lists it: its id, what kind it is, and
// what the platform says about it.
type modelInfo struct {
	id    string
	kind  string
	about catalog.Model
}

// listedModel is one entry of a model list, made safe to print.
func listedModel(a api.AgentModel) modelInfo {
	about := catalog.Describe(a)
	about.Name = runs.SanitizeLine(about.Name)
	return modelInfo{id: runs.SanitizeLine(a.Name), kind: runs.SanitizeLine(string(about.Kind)), about: about}
}

// listedModels reads either list the same way: a model the list reports no
// mode for is shown as unknown, worth showing rather than hiding, because that
// is how a model nobody described gets noticed.
func listedModels(list []api.AgentModel) []modelInfo {
	out := make([]modelInfo, 0, len(list))
	for _, m := range list {
		out = append(out, listedModel(m))
	}
	return out
}

type loadedMsg struct{ snap snapshot }

// load fetches the snapshot, every call at once. With no session it fetches
// what a key alone can: the models.
func load(ctx context.Context, c *api.Client, apiKey string, askRelease bool) snapshot {
	var (
		s    = snapshot{token: c.Token()}
		mu   sync.Mutex
		wg   sync.WaitGroup
		keep = func(err error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
			case errors.Is(err, api.ErrSessionExpired):
				s.expired = true
			case s.err == nil:
				s.err = err
			}
		}
	)
	run := func(f func()) {
		wg.Add(1)
		go func() { defer wg.Done(); f() }()
	}
	listModels := func() {
		models, refused, err := loadModels(ctx, c, apiKey)
		keep(err)
		s.models, s.keyRefused = models, refused
	}
	if c.Token() != "" {
		run(func() {
			// The account pin, checked once here: each call below would fail
			// on it, and ask nan.builders again when it could not be checked.
			if err := c.CheckAccount(ctx); err != nil {
				keep(err)
				return
			}
			run(func() { me, err := c.Me(ctx); keep(err); s.me = cleanMe(me) })
			run(func() { u, err := c.Usage(ctx); keep(err); s.usage = cleanUsage(u) })
			// The key's status only says where to find a key, so a failure to
			// read it is not worth saying.
			run(func() { k, _ := c.KeyStatus(ctx); s.keyStatus = k })
			run(func() { cr, _ := c.Credits(ctx); s.credits = cleanCredits(cr) })
			run(func() { d, _ := c.Discord(ctx); s.discord = cleanDiscord(d) })
			if apiKey == "" {
				run(listModels) // with the session, for want of a key
			}
		})
	}
	if apiKey != "" {
		run(listModels)
	}
	run(func() { s.tools = tools.Detect() })
	if askRelease {
		s.askedRelease = true
		run(func() { r, _ := api.LatestRelease(ctx); s.release = r })
	}
	wg.Wait()
	return s
}

// cleanUsage strips control characters from the model names in a usage
// report. They go into table cells through Truncate and Pad, which keep
// escape sequences on purpose, so a name carrying one would reach the
// terminal as a command.
func cleanUsage(u *api.Usage) *api.Usage {
	if u == nil {
		return nil
	}
	for _, p := range []*api.Period{&u.Last24h, &u.Last30d, &u.AllTime} {
		for i := range p.ByModel {
			p.ByModel[i].Model = runs.SanitizeLine(p.ByModel[i].Model)
		}
	}
	for i := range u.Daily {
		u.Daily[i].Model = runs.SanitizeLine(u.Daily[i].Model)
	}
	return u
}

// cleanCredits and cleanDiscord do the same for the names in those answers.
func cleanCredits(c *api.Credits) *api.Credits {
	if c == nil {
		return nil
	}
	for i := range c.Models {
		c.Models[i].Model = runs.SanitizeLine(c.Models[i].Model)
		c.Models[i].DisplayName = runs.SanitizeLine(c.Models[i].DisplayName)
	}
	return c
}

// cleanMe does it for the name and role the member typed on the web.
func cleanMe(me *api.Me) *api.Me {
	if me != nil && me.Profile != nil {
		p := me.Profile
		p.FullName = runs.SanitizeLine(p.FullName)
		p.JobRole = runs.SanitizeLine(p.JobRole)
		p.JobRoleOther = runs.SanitizeLine(p.JobRoleOther)
	}
	return me
}

func cleanDiscord(d *api.Discord) *api.Discord {
	if d != nil {
		d.Username = runs.SanitizeLine(d.Username)
	}
	return d
}

// chartDays is how far back the usage chart goes: what the platform sends.
const chartDays = 30

// daily is the tokens of each of the last chartDays days up to today (UTC,
// as the platform dates them), oldest first. A day with no traffic is zero
// rather than missing, so a quiet week shows as a gap in the chart.
func (s snapshot) daily(now time.Time) (dates []string, totals []float64) {
	if s.usage == nil {
		return nil, nil
	}
	sum := map[string]float64{}
	for _, d := range s.usage.Daily {
		sum[d.Date] += float64(d.InputTokens + d.OutputTokens)
	}
	today := now.UTC()
	for i := chartDays - 1; i >= 0; i-- {
		d := today.AddDate(0, 0, -i).Format("2006-01-02")
		dates = append(dates, d)
		totals = append(totals, sum[d])
	}
	return dates, totals
}

// loadModels asks the cluster which models the key can call - the list the
// docs call definitive - and falls back on the platform's own list when
// there is no key to ask with.
func loadModels(ctx context.Context, c *api.Client, apiKey string) ([]modelInfo, bool, error) {
	if apiKey != "" {
		list, err := api.ListModels(ctx, apiKey)
		if errors.Is(err, api.ErrKeyRefused) {
			return nil, true, err
		}
		if err != nil {
			return nil, false, err
		}
		return listedModels(list), false, nil
	}
	if c.Token() == "" {
		return nil, false, nil
	}
	list, err := c.AgentModels(ctx)
	if err != nil {
		return nil, false, err
	}
	return listedModels(list), false, nil
}

// model is what Models has on one id; an id it does not list is unknown.
func (s snapshot) model(id string) modelInfo {
	for _, m := range s.models {
		if m.id == id {
			return m
		}
	}
	return modelInfo{id: id, kind: string(catalog.Unknown)}
}

// ── derived views of the snapshot ────────────────────────────────────────

// periods are the usage windows, in the order they are shown.
func (s snapshot) periods() []namedPeriod {
	if s.usage == nil {
		return nil
	}
	return []namedPeriod{
		{"Last 24 hours", "24h", s.usage.Last24h},
		{"Last 30 days", "30 days", s.usage.Last30d},
		{"All time", "all time", s.usage.AllTime},
	}
}

type namedPeriod struct {
	title string
	short string
	api.Period
}

// tokens is one model's total in a period.
func tokensIn(p api.Period, model string) float64 {
	for _, m := range p.ByModel {
		if m.Model == model {
			return m.Total()
		}
	}
	return 0
}

// usedModels is every model with usage in any period, biggest over thirty
// days first, then by name.
func (s snapshot) usedModels() []string {
	if s.usage == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range []api.Period{s.usage.Last30d, s.usage.Last24h, s.usage.AllTime} {
		for _, m := range p.ByModel {
			if m.Model != "" && !seen[m.Model] {
				seen[m.Model] = true
				out = append(out, m.Model)
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool {
		ta, tb := tokensIn(s.usage.Last30d, out[a]), tokensIn(s.usage.Last30d, out[b])
		if ta != tb {
			return ta > tb
		}
		return out[a] < out[b]
	})
	return out
}

// sortedModels is Models' list: thirty days of usage first, then by name.
func (s snapshot) sortedModels() []modelInfo {
	out := append([]modelInfo(nil), s.models...)
	var last30 api.Period
	if s.usage != nil {
		last30 = s.usage.Last30d
	}
	sort.SliceStable(out, func(a, b int) bool {
		ta, tb := tokensIn(last30, out[a].id), tokensIn(last30, out[b].id)
		if ta != tb {
			return ta > tb
		}
		return out[a].id < out[b].id
	})
	return out
}

// modelIDs is every model the key can call, for spotting new ones.
func (s snapshot) modelIDs() []string {
	out := make([]string, 0, len(s.models))
	for _, m := range s.models {
		out = append(out, m.id)
	}
	return out
}

// installedTools is the supported tools found on this machine.
func (s snapshot) installedTools() []tools.Status { return tools.Installed(s.tools) }

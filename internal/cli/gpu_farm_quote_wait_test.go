package cli

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

type farmBusyQuoteStub struct {
	*farmStub
	calls int
	busy  int
	issue error
}

func (s *farmBusyQuoteStub) quote(ctx context.Context, project, sha string, minutes int, filters machineQuoteFilters) (machineQuote, error) {
	s.calls++
	if s.calls > 1 && s.calls <= 1+s.busy {
		return machineQuote{}, s.issue
	}
	return s.farmStub.quote(ctx, project, sha, minutes, filters)
}

func TestFarmQuoteWait(t *testing.T) {
	for _, tc := range []struct {
		name           string
		wait, deadline time.Duration
		busy           int
		issue          error
		quotes, starts int
	}{
		{"default", 0, time.Minute, 1, errFarmBusy, 2, 1},
		{"busy then available", 30 * time.Second, time.Minute, 1, errFarmBusy, 3, 2},
		{"stop at wait limit", 11 * time.Second, time.Minute, 20, errFarmBusy, 4, 1},
		{"stop at buy deadline", 30 * time.Second, 7 * time.Second, 3, errFarmBusy, 3, 1},
		{"other error", 30 * time.Second, time.Minute, 1, errors.New("inventory unavailable"), 2, 1},
		{"invalid negative", -time.Second, time.Minute, 1, errFarmBusy, 0, 0},
		{"invalid long", 121 * time.Second, time.Minute, 1, errFarmBusy, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				j, p, s, a := farmFixture(t)
				s.supports = true
				a.Before = time.Now().Add(tc.deadline)
				a.QuoteWait = tc.wait
				c := &farmBusyQuoteStub{farmStub: s, busy: tc.busy, issue: tc.issue}
				err := j.launch(t.Context(), p, a, c)
				if (err == nil) != (tc.starts == 2) || c.calls != tc.quotes || len(s.history) != tc.starts || j.exists(farmQuoteName(1)) != (tc.starts == 2) {
					t.Fatalf("error %v, %d quotes, %d starts", err, c.calls, len(s.history))
				}
			})
		})
	}
}

func TestFarmFirstQuoteNeverWaits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		j, p, s, a := farmFixture(t)
		a.QuoteWait = time.Minute
		now := time.Now()
		err := j.launch(t.Context(), p, a, busyFarmQuote{s})
		if err == nil || gpuFailure(err).Code != "farm_busy" || len(s.history) != 0 || time.Since(now) != 0 {
			t.Fatal(err, s.history)
		}
	})
}

func TestFarmPlanHoldEstimate(t *testing.T) {
	_, p, _, _ := farmFixture(t)
	var out bytes.Buffer
	if err := p.show(&Printer{out: &out, errOut: &out, width: 120}); err != nil {
		t.Fatal(err)
	}
	wantAll(t, "Hold per worker", out.String(), "120 minutes", "47 extra")
}

type slowBusyQuote struct {
	*farmStub
	calls int
}

func (s *slowBusyQuote) quote(ctx context.Context, _ string, _ string, _ int, _ machineQuoteFilters) (machineQuote, error) {
	s.calls++
	if s.calls == 1 {
		return machineQuote{}, errFarmBusy
	}
	<-ctx.Done()
	return machineQuote{}, ctx.Err()
}

func TestFarmBusyInFlightDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, p, s, _ := farmFixture(t)
		client := &slowBusyQuote{farmStub: s}
		_, err := farmRangeQuote(t.Context(), client, "", p.Parts[1], machineQuoteFilters{}, 6*time.Second)
		if !errors.Is(err, errFarmBusy) || client.calls != 2 {
			t.Fatal(err, client.calls)
		}
	})
}

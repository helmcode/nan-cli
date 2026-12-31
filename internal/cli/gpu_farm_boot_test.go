package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type farmBootStub struct {
	*farmStub
	response string
}

func (s *farmBootStub) get(ctx context.Context, id string) (machineRun, error) {
	m, err := s.farmStub.get(ctx, id)
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal([]byte(s.response), &m)
}

func TestFarmStartDuringSetup(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
		launches    int
	}{
		{"verified release", `"bootstrap_slot_released":true`, 2},
		{"legacy", `"phase":""`, 1},
		{"pending", `"bootstrap_slot_released":false`, 1},
		{"wrong quote", `"bootstrap_slot_released":true,"quote_id":"` + gpuID + `"`, 1},
		{"wrong archive", `"bootstrap_slot_released":true,"sha256":"` + gpuIsolatedBundleSHA + `"`, 1},
		{"unconfirmed", `"bootstrap_slot_released":true,"billing_started_at":null`, 1},
		{"stopping", `"bootstrap_slot_released":true,"status":"stopping"`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				j, p, s, a := farmFixture(t)
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				defer cancel()
				c := &farmBootStub{s, `{"status":"provisioning","billing_started_at":"2026-01-01T01:00:00Z",` + tc.patch + `}`}
				err := j.launch(ctx, p, a, c)
				if (err == nil) != (tc.launches == 2) || len(s.history) != tc.launches || len(s.filters) != tc.launches {
					t.Fatalf("calls %v, error %v", s.counts, err)
				}
			})
		})
	}
}

func TestFarmRejectsAmbiguousRelease(t *testing.T) {
	c := newFarmTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.TrimSuffix(machineJSON, "}")+`,"bootstrap_slot_released":false,"bootstrap_slot_released":true}`)
	})
	if _, err := c.get(t.Context(), gpuID); err == nil {
		t.Fatal("accepted duplicate release flags")
	}
}

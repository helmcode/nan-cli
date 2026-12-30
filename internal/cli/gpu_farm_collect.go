package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"time"
)

type farmResult struct {
	Quote      string `json:"quote_id,omitempty"`
	Collection string `json:"collection_error,omitempty"`
	Index      int    `json:"index"`
	Rental     string `json:"machine_id,omitempty"`
	Status     string `json:"status"`
	Phase      string `json:"phase,omitempty"`
	Failure    string `json:"failure_code,omitempty"`
	Cost       int64  `json:"cost_micros"`
	Expires    string `json:"expires_at,omitempty"`
	Verified   []int  `json:"verified,omitempty"`
}
type farmReport struct {
	active   bool
	Parts    []farmResult `json:"parts"`
	Cost     int64        `json:"cost_micros"`
	Settled  bool         `json:"settled"`
	Complete bool         `json:"complete"`
	Missing  []int        `json:"unverified,omitempty"`
	hashes   map[int]string
}

func (j *farmJournal) artifact(ctx context.Context, c farmAPI, r machineRun, s farmRange, kind string, remote *machineFile) ([]int, error) {
	receipt := fmt.Sprintf("saved-%d-%s.json", s.Index, kind)
	cached := j.exists(receipt)
	f := remote
	if cached {
		var recorded machineFile
		if j.read(receipt, &recorded) != nil || (f != nil && recorded.SHA256 != f.SHA256) {
			return nil, farmInvalid()
		}
		f = &recorded
	}
	if f == nil {
		return nil, nil
	}
	if f.Bytes > 256<<20 || !gpuIsolatedSHA.MatchString(f.SHA256) {
		return nil, farmInvalid()
	}
	name := fmt.Sprintf("%d-%s-%s.zip", s.Index, kind, f.SHA256)
	path := j.path(name)
	if !j.exists(name) {
		if remote == nil {
			return nil, farmInvalid()
		}
		if err := c.download(ctx, r.ID, kind, path, f); err != nil {
			return nil, err
		}
	}
	if sha, err := farmHash(path); err != nil || sha != f.SHA256 {
		return nil, farmInvalid()
	}
	frames, err := farmVerify(path, j.frames(), s)
	if err != nil {
		return nil, err
	}
	if !cached {
		if err = j.write(receipt, f); err != nil {
			return nil, err
		}
	}
	return frames, nil
}

func (j *farmJournal) collect(ctx context.Context, c farmAPI, r machineRun, s farmRange) ([]int, error) {
	var problem error
	verified := make(map[int]bool)
	for _, item := range []struct {
		kind string
		file *machineFile
	}{{"output", r.Output}, {"checkpoint", r.Checkpoint}} {
		frames, err := j.artifact(ctx, c, r, s, item.kind, item.file)
		if err != nil {
			if problem == nil || gpuFailure(problem).Code == "invalid_farm_capture" {
				problem = err
			}
			continue
		}
		for _, n := range frames {
			verified[n] = true
		}
		if len(verified) == len(s.Frames) {
			break
		}
	}
	out := make([]int, 0, len(verified))
	for _, n := range s.Frames {
		if verified[n] {
			out = append(out, n)
		}
	}
	return out, problem
}

func (j *farmJournal) inspect(ctx context.Context, p farmPlan, c farmAPI, download bool) (farmReport, error) {
	v := farmReport{Settled: true, hashes: make(map[int]string)}
	runs, err := j.runs(ctx, p, c)
	if err != nil {
		return v, err
	}
	for n, sha := range p.Carried {
		v.hashes[n] = sha
	}
	for i, m := range runs {
		part := farmResult{Index: i, Quote: m.QuoteID, Rental: m.ID, Status: m.Status, Phase: m.Phase, Failure: m.FailureCode, Cost: m.CostMicros}
		switch {
		case m.Status == "uncertain":
			v.Settled = false
		case m.ID == "":
			part.Status = "not_started"
		case !farmTerminal(m):
			v.active = true
			v.Settled = false
		default:
			if m.Output != nil {
				part.Expires = m.Output.ExpiresAt
			} else if m.Checkpoint != nil {
				part.Expires = m.Checkpoint.ExpiresAt
			}
			if !download {
				m.Output = nil
				m.Checkpoint = nil
			}
			part.Verified, err = j.collect(ctx, c, m, p.Parts[i].Spec)
			if err != nil {
				part.Collection = "retry_collection"
				if gpuFailure(err).Code == "invalid_farm_capture" {
					part.Collection = "damaged_archive"
				}
			}
			for _, n := range part.Verified {
				sha, e := farmHash(filepath.Join(j.frames(), farmFrameName(n)))
				if e != nil {
					return v, e
				}
				v.hashes[n] = sha
			}
		}
		v.Cost += m.CostMicros
		v.Parts = append(v.Parts, part)
	}
	for _, n := range farmFrames(p.First, p.Last) {
		if v.hashes[n] == "" {
			v.Missing = append(v.Missing, n)
		}
	}
	v.Complete = v.Settled && len(v.Missing) == 0
	return v, nil
}

func (v farmReport) resumePlan(p farmPlan) (farmPlan, error) {
	if !v.Settled || v.Complete {
		return p, gpuInvalid("resume requires settled rentals with missing frames")
	}
	p.Damaged = nil
	for _, part := range v.Parts {
		if part.Collection == "" || len(part.Verified) == len(p.Parts[part.Index].Spec.Frames) {
			continue
		}
		if part.Collection != "damaged_archive" {
			return p, gpuProblem("farm_collection_pending", "check local storage and use farm wait to retrieve saved frames before planning another purchase", nil)
		}
		p.Damaged = append(p.Damaged, part.Index)
	}
	p.Carried = v.hashes
	return p, nil
}

func (j *farmJournal) wait(ctx context.Context, p farmPlan, c farmAPI) (farmReport, error) {
	for {
		v, err := j.inspect(ctx, p, c, true)
		if err != nil {
			return v, err
		}
		for _, part := range v.Parts {
			if part.Status == "uncertain" && part.Rental != "" {
				return v, gpuProblem("farm_read_failed", "could not confirm release of "+part.Rental+". Other results were checked. This machine may still be billing. Run farm wait again", nil)
			}
		}
		if !v.active {
			return v, j.saveVerified(p, v)
		}
		select {
		case <-ctx.Done():
			return v, gpuProblem("farm_wait_interrupted", "rentals may still be billing. Run farm wait again or use machines stop with each machine ID", nil)
		case <-time.After(10 * time.Second):
		}
	}
}

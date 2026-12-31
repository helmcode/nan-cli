package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/mail"
	"os"
	"slices"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
)

const farmCollectionSeconds = 1908

var errFarmBusy = gpuProblem("capacity_busy", "GPU capacity is busy. Check existing rentals before quoting again", nil)

type farmClient struct {
	a       *app
	runtime farmRuntime
}

func (c farmClient) profile(ctx context.Context) (machineCapabilities, error) {
	caps, err := gpuMachineCaps(ctx, c.a)
	if err != nil {
		return machineCapabilities{}, err
	}
	p := caps.MediumStorage
	_, limit := machineFileLimits(machineMediumStorage)
	if !*caps.Available || p == nil || !slices.Contains(p.Runtimes, machineBlenderRuntime) || p.CollectionSeconds != farmCollectionSeconds || p.CheckpointBytes != limit {
		return machineCapabilities{}, gpuProblem("farm_unavailable", "Blender with medium-v1 storage is unavailable. Check nan gpu machines capabilities", nil)
	}
	if c.runtime != "" && (c.runtime != farmLeanRuntime || caps.FarmRuntime != c.runtime.name()) {
		return machineCapabilities{}, gpuProblem("farm_unavailable", "Lean Blender is unavailable. Check nan gpu machines capabilities. Changing runtime requires a new plan and approval", nil)
	}
	return caps, nil
}

func (c farmClient) account(ctx context.Context) (string, error) {
	me, err := c.a.client.Me(ctx)
	if err != nil {
		return "", err
	}
	addr, err := mail.ParseAddress(me.Email)
	if err != nil || addr.Address != me.Email {
		return "", machineInvalid()
	}
	return me.Email, nil
}

func (c farmClient) preflight(ctx context.Context) (farmPreflight, error) {
	email, err := c.account(ctx)
	if err != nil {
		return farmPreflight{}, err
	}
	caps, err := c.profile(ctx)
	if err != nil {
		return farmPreflight{}, err
	}
	// Automatic recharge settings are console-only. Never infer them from the balance.
	var wallet struct {
		Currency  string `json:"currency"`
		Available *int64 `json:"available_micros"`
		Balance   *int64 `json:"balance_micros"`
	}
	if err := c.a.machineRequest(ctx, http.MethodGet, "", nil, &wallet); err != nil {
		return farmPreflight{}, err
	}
	if wallet.Currency != "eur" || wallet.Available == nil || wallet.Balance == nil || *wallet.Available > *wallet.Balance {
		return farmPreflight{}, machineInvalid()
	}
	return farmPreflight{owner: email, available: *wallet.Available, quoteFilters: caps.QuoteFilters}, nil
}

func (c farmClient) upload(ctx context.Context, path, sha string) (string, error) {
	caps, err := c.profile(ctx)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "nan-farm-*")
	if err != nil {
		return "", machineProjectError()
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	size, err := snapshotMachine(path, sha, f, caps.MediumStorage.ProjectBytes)
	if err != nil {
		return "", err
	}
	project, err := uploadMachine(ctx, c.a, f, size, sha, "")
	if err != nil {
		return "", err
	}
	return project.ID, nil
}

type farmRejected struct{ cause error }

func (e *farmRejected) Error() string { return e.cause.Error() }
func (e *farmRejected) Unwrap() error { return e.cause }

func (r farmRuntime) validQuote(q machineQuote, sha string, minutes int) bool {
	return (r == "" || r == farmLeanRuntime) && validGPUID(q.QuoteID) && q.Storage == machineMediumStorage && q.Runtime == r.name() &&
		gpuIsolatedSHA.MatchString(sha) && q.SHA256 == sha && q.Minutes == minutes && q.CollectionSeconds == farmCollectionSeconds &&
		q.EditorSHA256 == "" && q.CheckpointSHA256 == "" && q.validHold() && minutes*60 >= farmCollectionSeconds+machineExtraReserve+8 &&
		machineGPU(q.GPU) && machineRegion(q.Region) &&
		machineTime(q.ExpiresAt)
}

func (c farmClient) quote(ctx context.Context, projectID, sha string, minutes int, filters machineQuoteFilters) (machineQuote, error) {
	var q machineQuote
	if !validGPUID(projectID) || !gpuIsolatedSHA.MatchString(sha) || minutes < 15 || minutes > 480 {
		return q, machineInvalid()
	}
	req := machineQuoteRequest{
		machineQuoteFilters: filters, ProjectID: projectID, Minutes: minutes,
		Storage: machineMediumStorage, Runtime: c.runtime.name(),
	}
	if err := c.a.machineRequest(ctx, http.MethodPost, machinePath+"/quote", req, &q); err != nil {
		var refusal *api.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.GPUCode == "capacity_busy" {
			return machineQuote{}, errFarmBusy
		}
		return machineQuote{}, err
	}
	expiry, err := time.Parse(time.RFC3339, q.ExpiresAt)
	if err != nil || !expiry.After(time.Now()) || !c.runtime.validQuote(q, sha, minutes) {
		return machineQuote{}, machineInvalid()
	}
	return q, nil
}

func (c farmClient) start(ctx context.Context, q machineQuote, alternate bool) (string, error) {
	req := machineStartRequest{QuoteID: q.QuoteID, MaxMicros: q.MaxMicros, AlternateHost: alternate}
	if err := req.checkSupport(ctx, c.a); err != nil {
		return "", &farmRejected{cause: err}
	}
	expiry, err := time.Parse(time.RFC3339, q.ExpiresAt)
	if err != nil || !expiry.After(time.Now()) || !c.runtime.validQuote(q, q.SHA256, q.Minutes) {
		return "", &farmRejected{cause: machineInvalid()}
	}
	var m machineRun
	err = c.a.machineRequest(ctx, http.MethodPost, machinePath+"/start", req, &m)
	if err != nil && !gpuOutcomeUnknown(err) {
		return "", &farmRejected{cause: err}
	}
	if err != nil || !m.valid() || m.QuoteID != q.QuoteID || m.MaxMicros != q.MaxMicros ||
		m.GPU != q.GPU || m.Region != q.Region || m.Storage != q.Storage || m.SHA256 != q.SHA256 || m.Minutes != q.Minutes {
		return "", gpuProblem("start_outcome_unknown", "check nan gpu machines list for quote "+q.QuoteID+" before taking further action", nil)
	}
	return m.ID, nil
}

func (c farmClient) list(ctx context.Context) ([]machineRun, error) {
	var response struct {
		Machines []machineRun `json:"machines"`
	}
	if err := c.a.machineRequest(ctx, http.MethodGet, machinePath, nil, &response); err != nil {
		return nil, err
	}
	rows := response.Machines
	if rows == nil || len(rows) > 50 {
		return nil, machineInvalid()
	}
	ids, quotes := make(map[string]bool, len(rows)), make(map[string]bool, len(rows))
	for _, m := range rows {
		if !m.valid() || ids[m.ID] || quotes[m.QuoteID] {
			return nil, machineInvalid()
		}
		ids[m.ID], quotes[m.QuoteID] = true, true
	}
	return rows, nil
}

func (c farmClient) get(ctx context.Context, id string) (machineRun, error) {
	if !validGPUID(id) {
		return machineRun{}, machineInvalid()
	}
	// A release signal can authorize quoting the next range. Apply the
	// same unambiguous JSON decoding as for quotes and start receipts.
	var m machineRun
	if err := c.a.machineRequest(ctx, http.MethodGet, machinePath+"/"+id, nil, &m); err != nil {
		return machineRun{}, err
	}
	if !m.valid() || m.ID != id {
		return machineRun{}, machineInvalid()
	}
	return m, nil
}

func (c farmClient) download(ctx context.Context, id, kind, dest string, file *machineFile) error {
	// Both outputs and checkpoints use the same bounded partial archive format.
	_, limit := machineFileLimits(machineMediumStorage)
	if !validGPUID(id) || (kind != "output" && kind != "checkpoint") || file == nil || !file.valid(limit) {
		return machineInvalid()
	}
	return gpuSave(dest, func(f *os.File) error {
		sum := sha256.New()
		if err := c.a.client.GPUMachineFile(ctx, id, file.ID, file.Bytes, io.MultiWriter(f, sum)); err != nil {
			return err
		}
		if hex.EncodeToString(sum.Sum(nil)) != file.SHA256 {
			return gpuProblem("digest_mismatch", "download integrity check failed", nil)
		}
		return f.Sync()
	})
}

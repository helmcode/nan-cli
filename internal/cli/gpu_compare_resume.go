package cli

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"
)

// A fresh private directory contains one authenticated run header and one
// numbered receipt per attempted pair. An empty/truncated reservation is
// deliberately not retryable: the provider may already have processed it.
type compareJournal struct {
	root *os.Root
	key  []byte
	id   string
	done int
}
type compareSeal struct {
	Payload json.RawMessage `json:"payload"`
	MAC     []byte          `json:"mac"`
}

func journalError() error {
	return gpuProblem("comparison_checkpoint_invalid", "use a new private --checkpoint directory or --resume with the same input, settings, endpoints and key. An incomplete or changed receipt cannot be retried safely", nil)
}

func (j *compareJournal) sign(name string, data []byte) []byte {
	mac := hmac.New(sha256.New, j.key)
	_, _ = mac.Write([]byte(name + "\x00"))
	_, _ = mac.Write(data)
	return mac.Sum(nil)
}

func (j *compareJournal) read(name string, target any) error {
	info, err := j.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 || info.Size() < 1 || info.Size() > 1<<20 {
		return journalError()
	}
	f, err := j.root.Open(name)
	if err != nil {
		return journalError()
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	var sealed compareSeal
	if err != nil || int64(len(raw)) != info.Size() || json.Unmarshal(raw, &sealed) != nil || !hmac.Equal(j.sign(name, sealed.Payload), sealed.MAC) || json.Unmarshal(sealed.Payload, target) != nil {
		return journalError()
	}
	return nil
}

func (j *compareJournal) reserve(name string) (*os.File, error) {
	f, err := j.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, journalError()
	}
	if runtime.GOOS != "windows" {
		d, e := j.root.Open(".")
		if e == nil {
			e = d.Sync()
			_ = d.Close()
		}
		if e != nil {
			_ = f.Close()
			return nil, journalError()
		}
	}
	return f, nil
}

func (j *compareJournal) save(f *os.File, name string, value any) error {
	payload, err := json.Marshal(value)
	if err == nil {
		err = json.NewEncoder(f).Encode(compareSeal{Payload: payload, MAC: j.sign(name, payload)})
	}
	if err == nil {
		err = f.Sync()
	}
	if err != nil {
		return gpuProblem("comparison_checkpoint_failed", "could not persist this pair. Do not retry an uncertain request", nil)
	}
	return nil
}

func (o compareOptions) openJournal(input []byte, key string, count int) (*compareJournal, error) {
	if !o.Resume {
		if err := os.Mkdir(o.Checkpoint, 0o700); err != nil {
			return nil, journalError()
		}
	}
	info, err := os.Lstat(o.Checkpoint)
	if err != nil || !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, journalError()
	}
	root, err := os.OpenRoot(o.Checkpoint)
	if err != nil {
		return nil, journalError()
	}
	j := &compareJournal{root: root}
	ok := false
	defer func() {
		if !ok {
			_ = root.Close()
		}
	}()
	binding := hmac.New(sha256.New, []byte(key))
	_, _ = fmt.Fprintf(binding, "NaN compare v1\n%s\n%s\n%s\n%d\n%t\n%t\n", o.Paired, o.Base, o.Variant, o.MaxTokens, o.Answers, o.Diagnostics)
	_, _ = binding.Write(input)
	j.key = binding.Sum(nil)
	const header = "run.json"
	if !o.Resume {
		j.id = newComparisonID()
		f, e := j.reserve(header)
		if e != nil {
			return nil, e
		}
		defer func() { _ = f.Close() }()
		if e = j.save(f, header, j.id); e != nil {
			return nil, e
		}
	} else {
		if j.read(header, &j.id) != nil || !validGPUID(j.id) {
			return nil, journalError()
		}
		dir, e := root.Open(".")
		if e != nil {
			return nil, journalError()
		}
		entries, e := dir.ReadDir(2*count + 2)
		_ = dir.Close()
		if e != nil || len(entries) < 1 || len(entries) > 2*count+1 || len(entries)%2 != 1 {
			return nil, journalError()
		}
		j.done = (len(entries) - 1) / 2
		for i := 1; i <= j.done; i++ {
			claim, err := root.Lstat(fmt.Sprintf("%04d.json.started", i))
			if err != nil || !claim.Mode().IsRegular() || claim.Size() != 0 {
				return nil, journalError()
			}
		}
	}
	// Receipts cannot be transplanted between runs with identical options.
	j.key = j.sign("receipts", []byte(j.id))
	ok = true
	return j, nil
}

func (o compareOptions) progress(completed, total int, reason string) {
	if o.Progress && o.progressOut != nil {
		event := map[string]any{"completed": completed, "pending": total - completed, "total": total, "rental_auto_stop_requested": false}
		if reason != "" {
			event["stop_reason"] = reason
		}
		if !o.deadline.IsZero() {
			event["rental_seconds_remaining"] = max(0, int(time.Until(o.deadline).Seconds()))
		}
		_ = json.NewEncoder(o.progressOut).Encode(event)
	}
}

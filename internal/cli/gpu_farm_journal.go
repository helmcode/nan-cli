package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type farmJournal struct {
	dir  *os.File
	root *os.Root
}

func farmInvalid() error {
	return gpuProblem("farm_invalid", "check the private farm directory and its original files. Never edit, duplicate or replay a purchase journal", nil)
}

func openFarm(path string) (*farmJournal, error) {
	path = filepath.Clean(path)
	i, err := os.Lstat(path)
	if err != nil || !i.IsDir() || i.Mode().Perm()&0o077 != 0 {
		return nil, farmInvalid()
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, farmInvalid()
	}
	j := &farmJournal{root: root}
	j.dir, err = root.Open(".")
	if err != nil {
		j.close()
		return nil, farmInvalid()
	}
	st, err := j.dir.Stat()
	if err != nil || !os.SameFile(st, i) {
		j.close()
		return nil, farmInvalid()
	}
	if err = farmLock(j.dir); err != nil {
		j.close()
		return nil, gpuProblem("farm_locked", "use one process per private farm on a local Linux or macOS filesystem", nil)
	}
	return j, nil
}

func (j *farmJournal) close() {
	if j.dir != nil {
		_ = j.dir.Close()
	}
	_ = j.root.Close()
}
func (j *farmJournal) path(name string) string { return filepath.Join(j.root.Name(), name) }
func (j *farmJournal) archive(i int) string    { return j.path(fmt.Sprintf("project-%d.tar", i)) }
func (j *farmJournal) exists(name string) bool {
	_, err := j.root.Lstat(name)
	return !errors.Is(err, os.ErrNotExist)
}

func (j *farmJournal) read(name string, dst any) error {
	st, err := j.root.Lstat(name)
	if err != nil || !st.Mode().IsRegular() || !machineSingleLink(st) || st.Mode().Perm()&0o077 != 0 || st.Size() > 1<<20 {
		return farmInvalid()
	}
	f, err := j.root.Open(name)
	if err != nil {
		return farmInvalid()
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	if err != nil || int64(len(data)) != st.Size() || !decodeGPUJSON(data, dst, false, true) {
		return farmInvalid()
	}
	return nil
}

func (j *farmJournal) write(name string, v any) error {
	f, err := j.root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return farmInvalid()
	}
	err = json.NewEncoder(f).Encode(v)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil || j.dir.Sync() != nil {
		return farmInvalid()
	}
	return nil
}

func farmHash(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || !machineSingleLink(info) {
		return "", farmInvalid()
	}
	f, err := os.Open(path) // #nosec G304 -- user-selected scene or fixed file inside the private journal
	if err != nil {
		return "", farmInvalid()
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || !os.SameFile(st, info) {
		return "", farmInvalid()
	}
	h := sha256.New()
	if n, e := io.Copy(h, f); e != nil || n != info.Size() {
		return "", farmInvalid()
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

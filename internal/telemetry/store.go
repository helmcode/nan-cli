package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/helmcode/nan-cli/internal/session"
)

const (
	installIDFile = "install_id"
	queueFile     = "telemetry-queue.json"
	// maxQueued is the platform's batch limit: the queue always fits in one
	// request, and a machine that never reaches the platform keeps the
	// newest events, not an ever-growing file.
	maxQueued = 100
	nilUUID   = "00000000-0000-0000-0000-000000000000"
	// The most a read takes from either file, so a FIFO or an endless file
	// left at the path cannot hang or exhaust the CLI: an id is 37 bytes, and
	// 100 events fit well inside a mebibyte.
	maxInstallIDBytes = 64
	maxQueueBytes     = 1 << 20
)

// errNotRegular is a path that holds something other than a regular file.
var errNotRegular = errors.New("not a regular file")

// readRegular reads at most limit bytes of the regular file at path, which
// may be a symlink to one (a dotfiles manager does that, and install.sh reads
// it the same way). What the path resolves to is checked before it is opened,
// since opening a FIFO blocks, and again on the opened file; a FIFO, a device
// or a directory is refused.
func readRegular(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	f, err := os.Open(path) //nolint:gosec // G304: a file at a path this program chose
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !opened.Mode().IsRegular() {
		return nil, errNotRegular
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// errNoInstallID is an install id that could not be kept: rather than send
// one the next run would not send again, nothing is sent.
var errNoInstallID = errors.New("no install id could be kept")

// queueMu keeps the background send and Finish from rewriting the queue
// over each other inside one process.
var queueMu sync.Mutex

// InstallID is this machine's random id, shared with install.sh: the id in
// ~/.config/nan/install_id when it is a valid UUID, a new one written there
// otherwise. A new id is created exclusively, the way install.sh creates it
// (a hard link that fails when the file exists), and then read back, so two
// first runs at once end up with the same id: the one that won.
func InstallID() (string, error) {
	path, err := file(installIDFile)
	if err != nil {
		return "", err
	}
	if id := readInstallID(path); id != "" {
		return id, nil
	}
	if err := createInstallID(path, newUUID()); err != nil {
		return "", err
	}
	if id := readInstallID(path); id != "" {
		return id, nil
	}
	return "", errNoInstallID
}

// readInstallID is the id in path, or "" when there is none or it is not a
// valid, non-nil, lowercase UUID.
func readInstallID(path string) string {
	data, err := readRegular(path, maxInstallIDBytes)
	if err != nil {
		return ""
	}
	if id := strings.TrimSpace(string(data)); uuidRe.MatchString(id) && id != nilUUID {
		return id
	}
	return ""
}

// createInstallID writes id to path unless another process got there first.
// A valid id already there is kept and an invalid one replaced; a missing
// file is created with a hard link, which fails instead of overwriting when
// a concurrent run already linked its own, and that run's id is the one kept.
func createInstallID(path, id string) error {
	data := []byte(id + "\n")
	if _, err := os.Lstat(path); err == nil {
		if readInstallID(path) != "" {
			return nil // another run created it meanwhile
		}
		return writeAtomic(path, data)
	}
	tmp, err := writeTemp(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	if err := os.Link(tmp, path); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return nil
}

func file(name string) (string, error) {
	d, err := session.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, name), nil
}

// ownerOf is what ties queued events to the session they were recorded
// under: a digest of the session token, so the queue file never holds the
// token itself. It stays on this machine and is never sent.
func ownerOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// queue is the file's content: the events and the session they belong to.
// Events are only ever sent with that session; under any other, they go.
type queue struct {
	Owner  string  `json:"owner"`
	Events []Event `json:"events"`
}

// readQueue returns the queue; a missing or unreadable one is empty.
func readQueue() (queue, error) {
	path, err := file(queueFile)
	if err != nil {
		return queue{}, err
	}
	data, err := readRegular(path, maxQueueBytes)
	if errors.Is(err, os.ErrNotExist) {
		return queue{}, nil
	}
	if errors.Is(err, errNotRegular) {
		return queue{}, nil // something else at the path: nothing queued
	}
	if err != nil {
		return queue{}, err
	}
	var q queue
	if err := json.Unmarshal(data, &q); err != nil || q.Owner == "" {
		return queue{}, nil //nolint:nilerr // a corrupt or ownerless queue is dropped, not fatal
	}
	return q, nil
}

func writeQueue(q queue) error {
	path, err := file(queueFile)
	if err != nil {
		return err
	}
	if len(q.Events) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(q)
	if err != nil {
		return err
	}
	return writeAtomic(path, data)
}

// pending returns the events queued under owner. Events queued under any
// other session are dropped on the spot: they will never be sent.
func pending(owner string) ([]Event, error) {
	queueMu.Lock()
	defer queueMu.Unlock()
	q, err := readQueue()
	if err != nil {
		return nil, err
	}
	if q.Owner != owner {
		return nil, writeQueue(queue{})
	}
	return q.Events, nil
}

// enqueue appends events recorded under owner, keeping the newest
// maxQueued. A queue left by another session is replaced, not appended to.
// The read-modify-write is guarded inside one process only: two nan
// processes running at once can each read the same queue, and the last
// rename wins, so the other's events are lost. The file is never corrupted
// (it is replaced whole), and losing a few usage events is accepted for
// best-effort telemetry; there is deliberately no cross-process lock.
func enqueue(owner string, events []Event) error {
	if len(events) == 0 {
		return nil
	}
	queueMu.Lock()
	defer queueMu.Unlock()
	q, err := readQueue()
	if err != nil {
		return err
	}
	if q.Owner != owner {
		q = queue{Owner: owner}
	}
	q.Events = append(q.Events, events...)
	if len(q.Events) > maxQueued {
		q.Events = q.Events[len(q.Events)-maxQueued:]
	}
	return writeQueue(q)
}

// forget removes sent events, keeping any queued while they were in flight.
func forget(sent []Event) error {
	queueMu.Lock()
	defer queueMu.Unlock()
	q, err := readQueue()
	if err != nil {
		return err
	}
	gone := make(map[string]bool, len(sent))
	for _, e := range sent {
		gone[e.ID] = true
	}
	kept := q.Events[:0]
	for _, e := range q.Events {
		if !gone[e.ID] {
			kept = append(kept, e)
		}
	}
	q.Events = kept
	return writeQueue(q)
}

func clearQueue() error {
	queueMu.Lock()
	defer queueMu.Unlock()
	return writeQueue(queue{})
}

// writeTemp writes data to a new 0600 file in dir, a 0700 directory like the
// session's, and returns its path.
func writeTemp(dir string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	return tmp.Name(), nil
}

// tempPrefix starts the name of every temporary file writeTemp creates.
const tempPrefix = ".telemetry-"

// orphanAge is how old a temporary file must be before removeOrphans takes
// it for one: far longer than any write takes, so a file another command is
// still writing is left alone.
const orphanAge = time.Minute

// removeOrphans removes the temporary files a process left behind when it
// exited in the middle of a write. Best effort: any error leaves them.
func removeOrphans() {
	dir, err := session.Dir()
	if err != nil {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < orphanAge {
			continue
		}
		_ = os.Remove(filepath.Join(dir, e.Name()))
	}
}

// writeAtomic writes data to path through a temporary file in the same
// directory, so a reader never sees half a file.
func writeAtomic(path string, data []byte) error {
	tmp, err := writeTemp(filepath.Dir(path), data)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp) }()
	return os.Rename(tmp, path)
}

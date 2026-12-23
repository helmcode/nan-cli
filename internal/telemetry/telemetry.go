// Package telemetry reports how the CLI is used: that it started, which
// command ran, how it ended and what kind of error it showed. Nothing a
// member typed or read goes out: command names come from a fixed list,
// error kinds from an enum, and the rest is numbers.
//
// Events are written to a queue file next to the session and sent from a
// goroutine at the start of the next command, so no command waits on the
// network for telemetry. The one exception is a sign-in, whose send the
// process waits for (Wait), a couple of seconds at most. Delivery is best
// effort: a short command can exit before its send completes, and what it
// queued goes out with a later command. It needs a session (the platform files events
// under the member), and NAN_TELEMETRY=0 or DO_NOT_TRACK=1 turns it off.
package telemetry

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/build"
	"github.com/helmcode/nan-cli/internal/session"
)

// flushTimeout bounds one send. The send runs beside the command and is
// abandoned when the process exits, so this only matters for long commands.
const flushTimeout = 5 * time.Second

// background runs the send beside the command. A variable so the tests can
// run it in line instead of racing it.
var background = func(f func()) { go f() }

// sends tracks every background send, and signIns the ones that follow a
// sign-in, which Wait holds the process for. Ordinary command flushes stay
// fire-and-forget.
var sends, signIns sync.WaitGroup

// Wait holds the process, for at most limit, until the sends that follow a
// sign-in are done, so a short `nan auth login` does not exit before its
// cli_start reaches the platform. It returns at once when none is pending.
func Wait(limit time.Duration) { waitFor(&signIns, limit) }

// Drain waits, at most flushTimeout, for every background send, the
// ordinary ones included. For tests, so that no send outlives them.
func Drain() { waitFor(&sends, flushTimeout+time.Second) }

func waitFor(wg *sync.WaitGroup, limit time.Duration) {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// Disabled reports whether the member opted out.
func Disabled() bool {
	return os.Getenv("NAN_TELEMETRY") == "0" || os.Getenv("DO_NOT_TRACK") == "1"
}

// Batch is the request body of POST /api/cli/telemetry.
type Batch struct {
	InstallID  string  `json:"install_id"`
	AppVersion string  `json:"app_version"`
	OS         string  `json:"os"`
	OSVersion  string  `json:"os_version"`
	Arch       string  `json:"arch"`
	Events     []Event `json:"events"`
}

// Event is one event in a batch.
type Event struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	TS        string         `json:"ts"`
	SessionID string         `json:"session_id"`
	Props     map[string]any `json:"props"`
}

// osFor maps GOOS to the platform's names; "" is a system it does not take.
func osFor(goos string) string {
	switch goos {
	case "darwin":
		return "macos"
	case "linux", "windows":
		return goos
	}
	return ""
}

// newUUID is a random (version 4) UUID, lowercase.
func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails since Go 1.24
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func timestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// Recorder collects one process's events. The zero value records nothing.
type Recorder struct {
	enabled   bool
	owner     string // ownerOf the session the events were recorded under
	sessionID string
	events    []Event
}

// signedIn is the session on this machine, if any.
func signedIn() (*session.Session, bool) {
	s, err := session.Load()
	if err != nil || !s.SignedIn() {
		return nil, false
	}
	return s, true
}

// off reports whether nothing may be recorded: the member opted out, or the
// platform does not take this system.
func off() bool {
	return Disabled() || osFor(runtime.GOOS) == ""
}

// Start records cli_start and sends what earlier commands queued, in the
// background. It records nothing when the member opted out, on a system the
// platform does not take, or without a session: a command that runs signed
// out is not reported, even when it signs in (SignedIn reports that).
// Whatever the case, it first removes the temporary files an earlier
// command left behind when it exited in the middle of a write.
func Start(ctx context.Context, now time.Time) *Recorder {
	removeOrphans()
	if off() {
		return &Recorder{}
	}
	s, ok := signedIn()
	if !ok {
		return &Recorder{}
	}
	r := &Recorder{enabled: true, owner: ownerOf(s.Token), sessionID: newUUID()}
	_ = enqueue(r.owner, []Event{r.event("cli_start", now, map[string]any{})})
	sendInBackground(ctx, false)
	return r
}

// SignedIn is called right after a sign-in saved a new session. It records
// cli_start under that session and sends it in the background, so a first
// sign-in links this install to the member when the sign-in completes
// (the process waits for it, see Wait) instead of on the next command. Nothing from before the sign-in is recorded.
func SignedIn(ctx context.Context, now time.Time) {
	if off() {
		return
	}
	s, ok := signedIn()
	if !ok {
		return
	}
	r := &Recorder{owner: ownerOf(s.Token), sessionID: newUUID()}
	_ = enqueue(r.owner, []Event{r.event("cli_start", now, map[string]any{})})
	sendInBackground(ctx, true)
}

func sendInBackground(ctx context.Context, signIn bool) {
	sends.Add(1)
	if signIn {
		signIns.Add(1)
	}
	background(func() {
		defer sends.Done()
		if signIn {
			defer signIns.Done()
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
		defer cancel()
		_ = Flush(ctx)
	})
}

func (r *Recorder) event(name string, now time.Time, props map[string]any) Event {
	return Event{ID: newUUID(), Name: name, TS: timestamp(now), SessionID: r.sessionID, Props: props}
}

// ErrorShown records that the command printed an error of this kind.
func (r *Recorder) ErrorShown(kind string) {
	if !r.enabled {
		return
	}
	r.events = append(r.events, r.event("error_shown", time.Now(), map[string]any{"kind": ErrorKind(kind)}))
}

// CommandRun records the command that ran, its exit status and how long it took.
func (r *Recorder) CommandRun(command string, exitStatus int, d time.Duration) {
	if !r.enabled {
		return
	}
	r.events = append(r.events, r.event("command_run", time.Now(), map[string]any{
		"command":     Command(command),
		"exit_status": exitStatus,
		"duration_ms": max(d.Milliseconds(), 0),
	}))
}

// Finish queues what was recorded for the next command to send. It never
// touches the network. Without a session (after `nan auth logout`) the
// queue goes, opted out or not, because the next session may be someone
// else's. Events recorded under a session that is no longer the one on this
// machine are dropped rather than queued under the new one.
func (r *Recorder) Finish() {
	s, ok := signedIn()
	if !ok {
		_ = clearQueue()
		return
	}
	events := r.events
	r.events = nil
	if !r.enabled || ownerOf(s.Token) != r.owner {
		return
	}
	_ = enqueue(r.owner, events)
}

// Flush sends the queued events in one batch, with the session they were
// recorded under; events from any other session are dropped unsent. They
// leave the queue once the platform took them (202) or refused them for good
// (400, 413); anything else, a redirect or a session the account pin blocks
// included, keeps them for the next try, which the platform deduplicates by
// event id.
func Flush(ctx context.Context) error {
	osName := osFor(runtime.GOOS)
	if Disabled() || osName == "" {
		return nil
	}
	s, ok := signedIn()
	if !ok {
		return nil
	}
	// Only what was queued under this very session is sent, and with it.
	events, err := pending(ownerOf(s.Token))
	if err != nil || len(events) == 0 {
		return err
	}
	installID, err := InstallID()
	if err != nil {
		return err
	}
	batch := Batch{
		InstallID:  installID,
		AppVersion: build.Version,
		OS:         osName,
		OSVersion:  osVersion(),
		Arch:       runtime.GOARCH,
		Events:     events,
	}
	err = api.New(s.Token, api.WithAccountPin(session.AccountPin)).SendCLITelemetry(ctx, batch)
	var refused *api.Error
	if err == nil || errors.As(err, &refused) &&
		(refused.Status == http.StatusBadRequest || refused.Status == http.StatusRequestEntityTooLarge) {
		return errors.Join(err, forget(events))
	}
	return err
}

package telemetry

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/helmcode/nan-cli/internal/session"
)

// platform is a fake /api/cli/telemetry that answers with status and keeps
// every body it was sent.
type platform struct {
	mu      sync.Mutex
	status  int
	bodies  []string
	cookies []string
	during  func() // runs while a batch is in flight, before the answer
}

func (p *platform) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	p.mu.Lock()
	defer p.mu.Unlock()
	if r.URL.Path == "/api/cli/telemetry" {
		p.bodies = append(p.bodies, string(raw))
		p.cookies = append(p.cookies, r.Header.Get("Cookie"))
		if p.during != nil {
			p.during()
		}
	}
	if p.status >= 300 && p.status < 400 {
		w.Header().Set("Location", "https://example.com/elsewhere")
	}
	w.WriteHeader(p.status)
	_, _ = w.Write([]byte(`{"error":"x"}`))
}

func (p *platform) sentWith() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.cookies...)
}

func (p *platform) sent() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.bodies...)
}

// setup gives the test its own HOME, no opt-out, a fake platform and, when
// signedIn, a session. The background send runs in line.
func setup(t *testing.T, signedIn bool, status int) *platform {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("NAN_TELEMETRY", "")
	t.Setenv("DO_NOT_TRACK", "")
	p := &platform{status: status}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	t.Setenv("NAN_API_URL", srv.URL)
	old := background
	background = func(f func()) { f() }
	t.Cleanup(func() { background = old })
	if signedIn {
		signIn(t, "session-token")
	}
	return p
}

func signIn(t *testing.T, token string) {
	t.Helper()
	if err := session.Save(&session.Session{Token: token}); err != nil {
		t.Fatal(err)
	}
}

// owner is the queue owner of the session setup saves.
var owner = ownerOf("session-token")

// queued is what the queue file holds, whoever it belongs to.
func queued(t *testing.T) []Event {
	t.Helper()
	q, err := readQueue()
	if err != nil {
		t.Fatal(err)
	}
	return q.Events
}

func TestOptOut(t *testing.T) {
	for _, tc := range []struct {
		nanTelemetry, doNotTrack string
		want                     bool
	}{
		{"", "", false},
		{"0", "", true},
		{"", "1", true},
		{"1", "", false},
		{"", "0", false},
	} {
		t.Setenv("NAN_TELEMETRY", tc.nanTelemetry)
		t.Setenv("DO_NOT_TRACK", tc.doNotTrack)
		if got := Disabled(); got != tc.want {
			t.Errorf("NAN_TELEMETRY=%q DO_NOT_TRACK=%q: Disabled() = %v", tc.nanTelemetry, tc.doNotTrack, got)
		}
	}
}

func TestOptOutRecordsAndSendsNothing(t *testing.T) {
	for _, env := range [][2]string{{"NAN_TELEMETRY", "0"}, {"DO_NOT_TRACK", "1"}} {
		p := setup(t, true, http.StatusAccepted)
		t.Setenv(env[0], env[1])
		r := Start(context.Background(), time.Now())
		r.ErrorShown("usage")
		r.CommandRun("me", 1, time.Second)
		r.Finish()
		if err := Flush(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(queued(t)) != 0 || len(p.sent()) != 0 {
			t.Errorf("%s=%s: queued %d, sent %d", env[0], env[1], len(queued(t)), len(p.sent()))
		}
	}
}

// The platform files events under the member, so without a session there
// is nothing to send them with and nothing is kept for later.
func TestWithoutASessionNothingIsRecorded(t *testing.T) {
	p := setup(t, false, http.StatusAccepted)
	r := Start(context.Background(), time.Now())
	r.CommandRun("auth login", 0, time.Second)
	r.Finish()
	if len(queued(t)) != 0 || len(p.sent()) != 0 {
		t.Error("recorded without a session")
	}
}

func TestOSNames(t *testing.T) {
	for goos, want := range map[string]string{"darwin": "macos", "linux": "linux", "windows": "windows", "freebsd": ""} {
		if got := osFor(goos); got != want {
			t.Errorf("osFor(%q) = %q, want %q", goos, got, want)
		}
	}
}

func TestNewUUIDIsARandomVersion4(t *testing.T) {
	a, b := newUUID(), newUUID()
	if !uuidRe.MatchString(a) || a == b {
		t.Fatalf("newUUID() = %q, %q", a, b)
	}
	if a[14] != '4' || !strings.ContainsRune("89ab", rune(a[19])) {
		t.Errorf("%q is not a version 4, RFC 4122 UUID", a)
	}
}

// install.sh and the CLI share the id: a reinstall or an update must not
// count as a new install.
func TestInstallIDIsCreatedOnceAndReused(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	first, err := InstallID()
	if err != nil {
		t.Fatal(err)
	}
	second, err := InstallID()
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Errorf("install id changed: %q then %q", first, second)
	}
	path, _ := file(installIDFile)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("install_id mode %v, want 0600", info.Mode().Perm())
	}
}

// The id install.sh wrote (lowercase, with a newline) is the one the CLI uses.
func TestInstallIDReusesTheOneInstallShWrote(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	const fromInstaller = "0f8fad5b-d9cb-469f-a165-70867728950e"
	if err := writeAtomic(mustFile(t, installIDFile), []byte(fromInstaller+"\n")); err != nil {
		t.Fatal(err)
	}
	if got, _ := InstallID(); got != fromInstaller {
		t.Errorf("InstallID() = %q, want the installer's %q", got, fromInstaller)
	}
}

func TestInstallIDReplacesAnInvalidOne(t *testing.T) {
	for _, bad := range []string{"", "not-a-uuid", nilUUID, "0F8FAD5B-D9CB-469F-A165-70867728950E", "/home/someone"} {
		setup(t, false, http.StatusAccepted)
		if err := writeAtomic(mustFile(t, installIDFile), []byte(bad)); err != nil {
			t.Fatal(err)
		}
		got, err := InstallID()
		if err != nil {
			t.Fatal(err)
		}
		if got == bad || !uuidRe.MatchString(got) {
			t.Errorf("kept invalid id %q as %q", bad, got)
		}
	}
}

// Something other than a regular file at either path is ignored without
// being opened (a FIFO would block) or read past its bound.
// A symlink to a regular file is read, as install.sh reads it; one to a
// device is refused and replaced, and nothing loops.
func TestInstallIDFollowsSymlinksToRegularFilesOnly(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	path := mustFile(t, installIDFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "id")
	const id = "0f8fad5b-d9cb-469f-a165-70867728950e"
	if err := os.WriteFile(target, []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if got, err := InstallID(); err != nil || got != id {
		t.Fatalf("InstallID() through a symlink = %q, %v; want %q", got, err, id)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.DevNull, path); err != nil {
		t.Fatal(err)
	}
	if got := readInstallID(path); got != "" {
		t.Errorf("read an id through a link to a device: %q", got)
	}
	got, err := InstallID()
	if err != nil || !uuidRe.MatchString(got) {
		t.Fatalf("InstallID() = %q, %v; want a new id replacing the link", got, err)
	}
}

func TestReadIsBounded(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	path := mustFile(t, installIDFile)
	if err := writeAtomic(path, []byte(newUUID()+strings.Repeat(" ", 1<<16))); err != nil {
		t.Fatal(err)
	}
	// The id fits in the first 64 bytes; the rest is never read.
	if readInstallID(path) == "" {
		t.Error("a valid id followed by padding was refused")
	}
	data, err := readRegular(path, 10)
	if err != nil || len(data) != 10 {
		t.Errorf("readRegular(limit 10) = %d bytes, %v", len(data), err)
	}
}

func mustFile(t *testing.T, name string) string {
	t.Helper()
	path, err := file(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestQueueKeepsTheNewest(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	for i := range maxQueued + 5 {
		if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", Props: map[string]any{"n": i}}}); err != nil {
			t.Fatal(err)
		}
	}
	events := queued(t)
	if len(events) != maxQueued {
		t.Fatalf("queued %d, want %d", len(events), maxQueued)
	}
	if n, _ := events[0].Props["n"].(float64); n != 5 {
		t.Errorf("oldest kept is %v, want 5", events[0].Props["n"])
	}
}

// A long command sends this run's cli_start while it runs; what it records
// at the end is queued for the next command.
func TestStartSendsAndFinishQueues(t *testing.T) {
	p := setup(t, true, http.StatusAccepted)
	r := Start(context.Background(), time.Now())
	if got := p.sent(); len(got) != 1 || !strings.Contains(got[0], `"cli_start"`) {
		t.Fatalf("Start sent %v", got)
	}
	r.ErrorShown("usage")
	r.CommandRun("runs ls", 64, 1500*time.Millisecond)
	r.Finish()
	events := queued(t)
	if len(events) != 2 || events[0].Name != "error_shown" || events[1].Name != "command_run" {
		t.Fatalf("queued %+v", events)
	}
	if events[0].SessionID != events[1].SessionID {
		t.Error("one process, two session ids")
	}
	props := events[1].Props
	if props["command"] != "runs ls" || props["exit_status"] != float64(64) || props["duration_ms"] != float64(1500) {
		t.Errorf("command_run props %v", props)
	}
}

// 202 is taken and 400 and 413 will never be, so the events go. Anything
// else stays for another try: 401, 404, 429, 5xx, a network error, and a
// 2xx that is not 202 or a redirect, which never reached the endpoint.
func TestFlushDropsOnlyWhatThePlatformWillNeverTake(t *testing.T) {
	for status, keep := range map[int]bool{
		http.StatusAccepted:              false,
		http.StatusOK:                    true,
		http.StatusNoContent:             true,
		http.StatusFound:                 true,
		http.StatusPermanentRedirect:     true,
		http.StatusNotFound:              true,
		http.StatusBadRequest:            false,
		http.StatusRequestEntityTooLarge: false,
		http.StatusUnauthorized:          true,
		http.StatusTooManyRequests:       true,
		http.StatusInternalServerError:   true,
	} {
		p := setup(t, true, status)
		if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", TS: timestamp(time.Now()), Props: map[string]any{}}}); err != nil {
			t.Fatal(err)
		}
		_ = Flush(context.Background())
		if len(p.sent()) != 1 {
			t.Fatalf("status %d: sent %d batches", status, len(p.sent()))
		}
		if got := len(queued(t)) == 1; got != keep {
			t.Errorf("status %d: kept = %v, want %v", status, got, keep)
		}
	}
}

func TestFlushOptedOutSendsNothing(t *testing.T) {
	p := setup(t, true, http.StatusAccepted)
	if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", Props: map[string]any{}}}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NAN_TELEMETRY", "0")
	if err := Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(p.sent()); n != 0 {
		t.Errorf("Flush sent %d batches while opted out", n)
	}
}

func TestFlushKeepsEventsWhenThePlatformIsUnreachable(t *testing.T) {
	setup(t, true, http.StatusAccepted)
	t.Setenv("NAN_API_URL", "http://127.0.0.1:1")
	if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", Props: map[string]any{}}}); err != nil {
		t.Fatal(err)
	}
	if err := Flush(context.Background()); err == nil {
		t.Error("Flush to nowhere reported success")
	}
	if len(queued(t)) != 1 {
		t.Error("lost the events on a network error")
	}
}

// After `nan auth logout` the queued events have no session to go with,
// and the next session may be someone else's.
func TestFinishAfterLogoutDropsTheQueue(t *testing.T) {
	setup(t, true, http.StatusInternalServerError)
	r := Start(context.Background(), time.Now())
	if err := session.Delete(); err != nil {
		t.Fatal(err)
	}
	r.CommandRun("auth logout", 0, time.Second)
	r.Finish()
	if n := len(queued(t)); n != 0 {
		t.Errorf("%d events kept after logout", n)
	}
}

// The batch passes every check the platform makes (nan-cloud-api
// internal/telemetry): these are its patterns and limits.
func TestTheBatchIsWhatThePlatformAccepts(t *testing.T) {
	p := setup(t, true, http.StatusInternalServerError)
	r := Start(context.Background(), time.Now())
	r.ErrorShown("unreachable")
	r.CommandRun("me", 1, 20*time.Millisecond)
	r.Finish()
	_ = Flush(context.Background())
	sent := p.sent()
	if len(sent) == 0 {
		t.Fatal("nothing sent")
	}
	var b struct {
		InstallID  string `json:"install_id"`
		AppVersion string `json:"app_version"`
		OS         string `json:"os"`
		OSVersion  string `json:"os_version"`
		Arch       string `json:"arch"`
		Events     []struct {
			ID        string                     `json:"id"`
			Name      string                     `json:"name"`
			TS        string                     `json:"ts"`
			SessionID string                     `json:"session_id"`
			Props     map[string]json.RawMessage `json:"props"`
		} `json:"events"`
	}
	last := sent[len(sent)-1]
	if err := json.Unmarshal([]byte(last), &b); err != nil {
		t.Fatal(err)
	}
	ident := regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	if !uuidRe.MatchString(b.InstallID) ||
		!regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`).MatchString(b.AppVersion) ||
		!map[string]bool{"macos": true, "linux": true, "windows": true}[b.OS] ||
		len(b.OSVersion) > 64 ||
		!regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,31}$`).MatchString(b.Arch) {
		t.Errorf("envelope rejected by the platform: %s", last)
	}
	if len(b.Events) != 3 || len(last) > 256<<10 {
		t.Fatalf("%d events, %d bytes", len(b.Events), len(last))
	}
	for _, e := range b.Events {
		if _, err := time.Parse(time.RFC3339Nano, e.TS); err != nil || !uuidRe.MatchString(e.ID) || !uuidRe.MatchString(e.SessionID) || !ident.MatchString(e.Name) {
			t.Errorf("event rejected by the platform: %+v", e)
		}
		if e.Props == nil || len(e.Props) > 32 {
			t.Errorf("props %v", e.Props)
		}
		for k := range e.Props {
			if !ident.MatchString(k) {
				t.Errorf("prop key %q", k)
			}
		}
	}
}

// Whatever a caller passes, only a listed command name or error kind goes
// out: an argument never reaches the wire through an event.
func TestNoArgumentReachesTheWire(t *testing.T) {
	canaries := []string{
		"https://canary.example/path?q=1", "/Users/canary/secret.txt",
		"sk-canary0123456789", "canary@example.com", "summarise canary prompt",
		"runs show 01J-canary", "auth login --api-token sk-canary",
	}
	p := setup(t, true, http.StatusAccepted)
	r := Start(context.Background(), time.Now())
	for _, c := range canaries {
		r.ErrorShown(c)
		r.CommandRun(c, 1, time.Second)
	}
	r.Finish()
	if err := Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(p.sent(), "\n")
	for _, c := range canaries {
		if strings.Contains(all, c) || strings.Contains(all, "canary") {
			t.Errorf("%q reached the wire", c)
		}
	}
	if strings.Contains(all, "session-token") {
		t.Error("the session token is in a body")
	}
	if !strings.Contains(all, `"command":"unknown"`) || !strings.Contains(all, `"kind":"other"`) {
		t.Errorf("unlisted values were not replaced: %s", all)
	}
}

func TestNamesComeFromTheLists(t *testing.T) {
	if Command("runs ls") != "runs ls" || Command("root") != "root" || Command("runs ls --json") != "unknown" || Command("") != "unknown" {
		t.Error("Command does not map to the list")
	}
	if ErrorKind("usage") != "usage" || ErrorKind("could not reach https://x") != "other" {
		t.Error("ErrorKind does not map to the enum")
	}
}

// Two first runs at once must not end up with two ids: whichever creates
// the file first wins, and the other reads its id back.
func TestInstallIDConcurrentFirstRunsAgree(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	const runs = 16
	ids := make([]string, runs)
	var wg sync.WaitGroup
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := InstallID()
			if err != nil {
				t.Error(err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	stored := readInstallID(mustFile(t, installIDFile))
	for _, id := range ids {
		if id != stored {
			t.Fatalf("ids %v, stored %q", ids, stored)
		}
	}
}

// A first sign-in links the install at once: cli_start goes under the new
// session, in the background. What the command did before it signed in is
// not recorded.
func TestFirstSignInIsReportedAtOnce(t *testing.T) {
	p := setup(t, false, http.StatusAccepted)
	r := Start(context.Background(), time.Now())
	signIn(t, "session-token")
	SignedIn(context.Background(), time.Now())
	sent := p.sent()
	if len(sent) != 1 || !strings.Contains(sent[0], `"cli_start"`) || strings.Contains(sent[0], `"command_run"`) {
		t.Fatalf("after sign-in sent %v", sent)
	}
	if !strings.Contains(p.sentWith()[0], "nan_session=session-token") {
		t.Errorf("sent with %q, not the new session", p.sentWith()[0])
	}
	r.CommandRun("auth login", 0, time.Second)
	r.Finish()
	if n := len(queued(t)); n != 0 {
		t.Errorf("queued %d events from before the sign-in", n)
	}
}

// The dashboard signs in without exiting: the same call is what it makes,
// and a platform that cannot be reached keeps cli_start for later.
func TestSignInWhileThePlatformIsDownIsKept(t *testing.T) {
	p := setup(t, false, http.StatusServiceUnavailable)
	signIn(t, "session-token")
	SignedIn(context.Background(), time.Now())
	if events := queued(t); len(p.sent()) != 1 || len(events) != 1 || events[0].Name != "cli_start" {
		t.Fatalf("sent %d, queued %+v", len(p.sent()), events)
	}
}

func TestSignedInRespectsTheOptOut(t *testing.T) {
	p := setup(t, true, http.StatusAccepted)
	t.Setenv("NAN_TELEMETRY", "0")
	SignedIn(context.Background(), time.Now())
	if len(p.sent()) != 0 || len(queued(t)) != 0 {
		t.Error("recorded a sign-in after opting out")
	}
}

// Events recorded under one member are never sent with another member's
// session: switching accounts without logging out drops them.
func TestEventsNeverGoWithAnotherSession(t *testing.T) {
	p := setup(t, true, http.StatusInternalServerError)
	r := Start(context.Background(), time.Now())
	r.CommandRun("me", 0, time.Second)
	r.Finish()
	if len(queued(t)) != 2 {
		t.Fatalf("queued %d, want cli_start and command_run", len(queued(t)))
	}
	signIn(t, "someone-else")
	p.mu.Lock()
	p.status, p.bodies, p.cookies = http.StatusAccepted, nil, nil
	p.mu.Unlock()
	if err := Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(p.sent()) != 0 || len(queued(t)) != 0 {
		t.Errorf("another member's events: sent %d, still queued %d", len(p.sent()), len(queued(t)))
	}
}

// A command that ends under a session other than the one it started under
// queues nothing: its events belong to the first one.
func TestSessionChangeDuringACommandDropsItsEvents(t *testing.T) {
	p := setup(t, true, http.StatusInternalServerError)
	r := Start(context.Background(), time.Now())
	signIn(t, "someone-else")
	r.ErrorShown("auth")
	r.CommandRun("me", 1, time.Second)
	r.Finish()
	p.mu.Lock()
	p.status = http.StatusAccepted
	p.mu.Unlock()
	if err := Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range p.sentWith()[1:] {
		t.Errorf("sent with %q after the switch", c)
	}
	if n := len(queued(t)); n != 0 {
		t.Errorf("%d events left", n)
	}
}

// A logout while opted out still drops the queue: the next session may be
// someone else's.
func TestLogoutWhileOptedOutDropsTheQueue(t *testing.T) {
	setup(t, true, http.StatusInternalServerError)
	r := Start(context.Background(), time.Now())
	r.CommandRun("me", 0, time.Second)
	r.Finish()
	t.Setenv("NAN_TELEMETRY", "0")
	r = Start(context.Background(), time.Now())
	if err := session.Delete(); err != nil {
		t.Fatal(err)
	}
	r.CommandRun("auth logout", 0, time.Second)
	r.Finish()
	if n := len(queued(t)); n != 0 {
		t.Errorf("%d events kept after an opted-out logout", n)
	}
	if path := mustFile(t, queueFile); fileExists(path) {
		t.Error("the queue file is still there")
	}
}

// A sign-in while a batch is in flight: the batch goes with the session it
// was recorded under, and what the new session queued meanwhile stays.
func TestASignInDuringASendKeepsEachSessionsEvents(t *testing.T) {
	p := setup(t, true, http.StatusAccepted)
	if err := enqueue(owner, []Event{{ID: newUUID(), Name: "cli_start", TS: timestamp(time.Now()), Props: map[string]any{}}}); err != nil {
		t.Fatal(err)
	}
	p.during = func() {
		signIn(t, "someone-else")
		if err := enqueue(ownerOf("someone-else"), []Event{{ID: newUUID(), Name: "cli_start", Props: map[string]any{}}}); err != nil {
			t.Error(err)
		}
	}
	if err := Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := p.sentWith(); len(got) != 1 || !strings.Contains(got[0], "nan_session=session-token") {
		t.Fatalf("sent with %v", got)
	}
	q, err := readQueue()
	if err != nil {
		t.Fatal(err)
	}
	if q.Owner != ownerOf("someone-else") || len(q.Events) != 1 {
		t.Errorf("queue after the send: %+v", q)
	}
}

// The queue ties events to a digest of the session, never the token itself.
func TestTheQueueFileNeverHoldsTheToken(t *testing.T) {
	setup(t, true, http.StatusInternalServerError)
	Start(context.Background(), time.Now()).Finish()
	data, err := os.ReadFile(mustFile(t, queueFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "session-token") {
		t.Error("the session token is in the queue file")
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A send cut short by the process exiting can leave a temporary file
// behind. Start removes the ones old enough to be orphans and leaves alone
// any another command may still be writing.
func TestStartRemovesOrphanedTemporaryFiles(t *testing.T) {
	setup(t, false, http.StatusAccepted)
	dir, err := session.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, ".telemetry-orphan")
	fresh := filepath.Join(dir, ".telemetry-in-flight")
	other := filepath.Join(dir, ".other-old")
	for _, f := range []string{old, fresh, other} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Minute)
	for _, f := range []string{old, other} {
		if err := os.Chtimes(f, past, past); err != nil {
			t.Fatal(err)
		}
	}
	Start(context.Background(), time.Now())
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the orphan is still there: %v", err)
	}
	for _, f := range []string{fresh, other} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s was removed: %v", filepath.Base(f), err)
		}
	}
}

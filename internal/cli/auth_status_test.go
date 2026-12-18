package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/helmcode/nan-cli/internal/session"
)

// Synthetic member data. None of it may ever reach the output of
// `nan auth status`, in JSON or for a person.
const (
	statusFakeEmail   = "synthetic.member.7f3a@example.invalid"
	statusFakeName    = "Synthetic Person Zq"
	statusFakeTier    = "tier-synthetic-q9"
	statusFakeState   = "state-synthetic-k4"
	statusSessionTok  = "sess-synthetic-SECRET-41"
	statusServerError = "upstream-detail-synthetic-88"
)

func statusMeBody(writeAPI bool) string {
	b, _ := json.Marshal(map[string]any{
		"email":   statusFakeEmail,
		"tier":    statusFakeTier,
		"state":   statusFakeState,
		"profile": map[string]any{"fullName": statusFakeName, "jobRole": statusFakeName},
		"features": map[string]any{
			"write_api":   writeAPI,
			"secrets":     true,
			"automations": true,
		},
	})
	return string(b)
}

// statusServer records every request it gets. Only GET /api/auth/me with the
// saved session is ever expected.
type statusServer struct {
	mu   sync.Mutex
	reqs []*http.Request
}

func (s *statusServer) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*http.Request(nil), s.reqs...)
}

type statusCase struct {
	session  string // session.json, "" for none
	nanToken string // NAN_TOKEN, "" for unset
	status   int    // what /api/auth/me answers; 0: the platform is unreachable
	body     string
	asJSON   bool
}

type statusRun struct {
	out      string
	srv      *statusServer
	sessPath string
	before   []byte
}

func runAuthStatusCase(t *testing.T, c statusCase) statusRun {
	t.Helper()
	home := fakeHome(t, c.session)
	if c.nanToken != "" {
		t.Setenv(tokenEnvVar, c.nanToken)
	}
	swap(t, &tokenFileFlag, "")
	srv := &statusServer{}
	if c.status == 0 {
		// Nothing listens on port 1.
		swap(t, &apiBaseURL, "http://127.0.0.1:1")
		swap(t, &runsBaseURL, "http://127.0.0.1:1")
	} else {
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			srv.mu.Lock()
			srv.reqs = append(srv.reqs, r.Clone(r.Context()))
			srv.mu.Unlock()
			if r.Method != http.MethodGet || r.URL.Path != "/api/auth/me" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(c.status)
			_, _ = io.WriteString(w, c.body)
		}))
		t.Cleanup(ts.Close)
		swap(t, &apiBaseURL, ts.URL)
		swap(t, &runsBaseURL, ts.URL)
	}

	sessPath := filepath.Join(home, ".config", "nan", "session.json")
	before, _ := os.ReadFile(sessPath)

	var out bytes.Buffer
	a := &app{
		session: session.LoadOrEmpty(),
		p:       &Printer{out: &out, errOut: &out, width: 100, asJSON: c.asJSON},
	}
	a.client = newAPIClient(a.session.Token)
	cmd := newAuthStatusCmd(func() *app { return a })
	cmd.SetArgs([]string{})
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	if err := cmd.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("nan auth status failed: %v\n%s", err, out.String())
	}
	return statusRun{out: out.String(), srv: srv, sessPath: sessPath, before: before}
}

type statusOpJSON struct {
	Status   string   `json:"status"`
	Source   string   `json:"source"`
	Reason   string   `json:"reason"`
	Commands []string `json:"commands"`
}

type statusJSON struct {
	SignedIn    bool   `json:"signed_in"`
	Session     string `json:"session"`
	Credentials struct {
		SavedSession       bool   `json:"saved_session"`
		SavedPlatformToken bool   `json:"saved_platform_token"`
		SavedAPIKey        bool   `json:"saved_api_key"`
		NANToken           string `json:"nan_token"`
	} `json:"credentials"`
	Operations map[string]statusOpJSON `json:"operations"`
}

func decodeStatus(t *testing.T, out string) statusJSON {
	t.Helper()
	var got statusJSON
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("not the documented JSON (%v):\n%s", err, out)
	}
	for _, op := range []string{"dashboard", "runs", "byok_runs", "setup", "write_api"} {
		o, ok := got.Operations[op]
		if !ok {
			t.Fatalf("operation %q missing:\n%s", op, out)
		}
		if len(o.Commands) == 0 {
			t.Errorf("operation %q names no commands", op)
		}
		switch o.Status {
		case statusAvailable, statusUnavailable, statusUnverified, statusServerDecides:
		default:
			t.Errorf("operation %q has unknown status %q", op, o.Status)
		}
		if o.Status != statusAvailable && o.Reason == "" {
			t.Errorf("operation %q is %s without a reason", op, o.Status)
		}
	}
	return got
}

// assertStatusOp checks one operation's status and source.
func assertStatusOp(t *testing.T, got statusJSON, op, status, source string) {
	t.Helper()
	o := got.Operations[op]
	if o.Status != status || o.Source != source {
		t.Errorf("%s: got status=%q source=%q (reason %q), want status=%q source=%q", op, o.Status, o.Source, o.Reason, status, source)
	}
}

// assertNoLeaks checks that nothing personal and nothing secret is printed.
func assertNoLeaks(t *testing.T, out string) {
	t.Helper()
	for _, s := range []string{
		statusFakeEmail, "example.invalid", statusFakeName, statusFakeTier, statusFakeState,
		statusSessionTok, testPAT, testKey, "SECRET", statusServerError, "127.0.0.1", "garbage-token-value",
	} {
		if strings.Contains(out, s) {
			t.Errorf("output contains %q:\n%s", s, out)
		}
	}
	for _, key := range []string{`"email"`, `"tier"`, `"state"`, `"account"`, `"profile"`} {
		if strings.Contains(out, key) {
			t.Errorf("output has field %s:\n%s", key, out)
		}
	}
}

// assertProbes checks that /api/auth/me was asked exactly want times, always
// with the saved session as its cookie and never with a token or a key.
func assertProbes(t *testing.T, r statusRun, want int) {
	t.Helper()
	reqs := r.srv.requests()
	if len(reqs) != want {
		t.Fatalf("got %d requests, want %d", len(reqs), want)
	}
	for _, req := range reqs {
		if req.Method != http.MethodGet || req.URL.Path != "/api/auth/me" {
			t.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
		}
		if h := req.Header.Get("Authorization"); h != "" {
			t.Errorf("a token or key was probed: Authorization %q", h)
		}
		c, err := req.Cookie("nan_session")
		if err != nil || c.Value != statusSessionTok {
			t.Errorf("/api/auth/me without the saved session cookie: %v", err)
		}
	}
}

// assertSessionUntouched checks the saved session is byte for byte what it was.
func assertSessionUntouched(t *testing.T, r statusRun) {
	t.Helper()
	after, err := os.ReadFile(r.sessPath)
	if r.before == nil {
		if err == nil {
			t.Errorf("status created a session file: %s", after)
		}
		return
	}
	if err != nil || !bytes.Equal(after, r.before) {
		t.Errorf("status changed the saved session: %v\nbefore %s\nafter  %s", err, r.before, after)
	}
}

func sessJSON(fields map[string]string) string {
	b, _ := json.Marshal(fields)
	return string(b)
}

var (
	statusOnlySession  = sessJSON(map[string]string{"token": statusSessionTok})
	statusSessionAndPT = sessJSON(map[string]string{"token": statusSessionTok, "platformToken": testPAT})
	statusAll          = sessJSON(map[string]string{"token": statusSessionTok, "platformToken": testPAT, "apiKey": testKey})
	statusSessionKey   = sessJSON(map[string]string{"token": statusSessionTok, "apiKey": testKey})
	statusOnlyPAT      = sessJSON(map[string]string{"token": "", "platformToken": testPAT})
	statusOnlyKey      = sessJSON(map[string]string{"token": "", "apiKey": testKey})
)

// --- session state: only a session /api/auth/me accepts is signed in ---

func TestAuthStatusMissingSession(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{status: http.StatusOK, body: statusMeBody(true), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 0)
	assertSessionUntouched(t, r)
	if got.SignedIn || got.Session != sessionMissing {
		t.Errorf("signed_in=%v session=%q, want false/missing", got.SignedIn, got.Session)
	}
	if got.Credentials.SavedSession || got.Credentials.SavedPlatformToken || got.Credentials.SavedAPIKey || got.Credentials.NANToken != nanTokenUnset {
		t.Errorf("credentials: %+v", got.Credentials)
	}
	for _, op := range []string{"dashboard", "runs", "byok_runs", "setup", "write_api"} {
		assertStatusOp(t, got, op, statusUnavailable, "")
	}
}

func TestAuthStatusActiveSession(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: statusOnlySession, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 1)
	assertSessionUntouched(t, r)
	assertNoLeaks(t, r.out)
	if !got.SignedIn || got.Session != sessionActive {
		t.Errorf("signed_in=%v session=%q, want true/active", got.SignedIn, got.Session)
	}
	assertStatusOp(t, got, "dashboard", statusAvailable, srcSession)
	assertStatusOp(t, got, "runs", statusAvailable, srcSession)
	assertStatusOp(t, got, "byok_runs", statusAvailable, srcSession)
	assertStatusOp(t, got, "write_api", statusAvailable, srcSession)
	assertStatusOp(t, got, "setup", statusUnavailable, "")
}

func TestAuthStatusExpiredSessionIsNotSignedIn(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{
		session: statusSessionKey, status: http.StatusUnauthorized,
		body: `{"error":"invalid session","message":"` + statusServerError + `"}`, asJSON: true,
	})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 1)
	assertSessionUntouched(t, r)
	assertNoLeaks(t, r.out)
	if got.SignedIn || got.Session != sessionExpired {
		t.Errorf("signed_in=%v session=%q, want false/expired", got.SignedIn, got.Session)
	}
	if !got.Credentials.SavedSession {
		t.Error("the expired session is still saved and should be reported as saved")
	}
	assertStatusOp(t, got, "dashboard", statusUnavailable, srcSession)
	// nan run uses the session before the saved API key, expired or not:
	// the key is never reached, so it must not be reported as the fallback.
	assertStatusOp(t, got, "runs", statusUnavailable, srcSession)
	assertStatusOp(t, got, "byok_runs", statusUnavailable, srcSession)
	assertStatusOp(t, got, "write_api", statusUnavailable, srcSession)
	assertStatusOp(t, got, "setup", statusServerDecides, srcSavedInference)
	if !strings.Contains(got.Operations["dashboard"].Reason, "nan auth login") {
		t.Errorf("expired reason should say how to sign in again: %q", got.Operations["dashboard"].Reason)
	}
}

func TestAuthStatusUnverifiedSession(t *testing.T) {
	for name, c := range map[string]statusCase{
		"server error": {session: statusOnlySession, status: http.StatusServiceUnavailable, body: `{"error":"` + statusServerError + `"}`, asJSON: true},
		"unreachable":  {session: statusOnlySession, status: 0, asJSON: true},
		"bad body":     {session: statusOnlySession, status: http.StatusOK, body: `not json ` + statusServerError, asJSON: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := runAuthStatusCase(t, c)
			got := decodeStatus(t, r.out)
			assertSessionUntouched(t, r)
			assertNoLeaks(t, r.out)
			if got.SignedIn || got.Session != sessionUnverified {
				t.Errorf("signed_in=%v session=%q, want false/unverified", got.SignedIn, got.Session)
			}
			assertStatusOp(t, got, "dashboard", statusUnverified, srcSession)
			assertStatusOp(t, got, "runs", statusUnverified, srcSession)
			assertStatusOp(t, got, "byok_runs", statusUnverified, srcSession)
			assertStatusOp(t, got, "write_api", statusUnverified, srcSession)
		})
	}
}

func TestAuthStatusUnreadableSession(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: `{not json ` + statusSessionTok, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 0)
	assertSessionUntouched(t, r)
	assertNoLeaks(t, r.out)
	if got.SignedIn || got.Session != sessionUnreadable {
		t.Errorf("signed_in=%v session=%q, want false/unreadable", got.SignedIn, got.Session)
	}
	for _, op := range []string{"dashboard", "runs", "byok_runs", "write_api"} {
		assertStatusOp(t, got, op, statusUnavailable, "")
	}
}

// --- write_api: the session's features.write_api decides, with no fallback ---

func TestAuthStatusWriteAPIDisabledForSession(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: statusSessionAndPT, status: http.StatusOK, body: statusMeBody(false), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 1)
	// The session goes before the saved platform token for writes, and a
	// session the platform does not take writes from is refused: the token
	// is not tried instead.
	assertStatusOp(t, got, "write_api", statusUnavailable, srcSession)
	if !strings.Contains(got.Operations["write_api"].Reason, "portal") {
		t.Errorf("write_api reason should point to the portal: %q", got.Operations["write_api"].Reason)
	}
	// nan run prefers the saved platform token over the session.
	assertStatusOp(t, got, "runs", statusServerDecides, srcSavedPlatformToken)
	assertStatusOp(t, got, "dashboard", statusAvailable, srcSession)
}

func TestAuthStatusSessionAndNANTokenTogether(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: statusAll, nanToken: testPAT, status: http.StatusOK, body: statusMeBody(false), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 1)
	assertNoLeaks(t, r.out)
	if got.Credentials.NANToken != nanTokenPlatform || !got.Credentials.SavedSession || !got.Credentials.SavedPlatformToken || !got.Credentials.SavedAPIKey {
		t.Errorf("credentials: %+v", got.Credentials)
	}
	// nan run: NAN_TOKEN first, never checked here.
	assertStatusOp(t, got, "runs", statusServerDecides, srcNANToken)
	// Writes: the session first; with write_api off, NAN_TOKEN is not used.
	assertStatusOp(t, got, "write_api", statusUnavailable, srcSession)
	// BYOK refuses to start when NAN_TOKEN is set, even with a session.
	assertStatusOp(t, got, "byok_runs", statusUnavailable, srcNANToken)
	if !strings.Contains(got.Operations["byok_runs"].Reason, tokenEnvVar) {
		t.Errorf("byok reason should name %s: %q", tokenEnvVar, got.Operations["byok_runs"].Reason)
	}
	assertStatusOp(t, got, "dashboard", statusAvailable, srcSession)
	assertStatusOp(t, got, "setup", statusServerDecides, srcSavedInference)
}

func TestAuthStatusTokenOnlyServerDecides(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{session: statusOnlyPAT, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 0) // a token is never probed
	assertSessionUntouched(t, r)
	assertNoLeaks(t, r.out)
	if got.SignedIn || got.Session != sessionMissing {
		t.Errorf("signed_in=%v session=%q, want false/missing", got.SignedIn, got.Session)
	}
	assertStatusOp(t, got, "dashboard", statusUnavailable, "")
	assertStatusOp(t, got, "runs", statusServerDecides, srcSavedPlatformToken)
	assertStatusOp(t, got, "write_api", statusServerDecides, srcSavedPlatformToken)
	assertStatusOp(t, got, "byok_runs", statusUnavailable, "")
	if reason := got.Operations["write_api"].Reason; !strings.Contains(reason, "not guaranteed") || !strings.Contains(reason, scopeSecretsWrite) {
		t.Errorf("write_api with a token should say access is not guaranteed and name the scopes: %q", reason)
	}
}

func TestAuthStatusNANTokenOnlyServerDecides(t *testing.T) {
	r := runAuthStatusCase(t, statusCase{nanToken: testPAT, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
	got := decodeStatus(t, r.out)
	assertProbes(t, r, 0)
	assertNoLeaks(t, r.out)
	assertStatusOp(t, got, "runs", statusServerDecides, srcNANToken)
	assertStatusOp(t, got, "write_api", statusServerDecides, srcNANToken)
	assertStatusOp(t, got, "dashboard", statusUnavailable, "")
}

func TestAuthStatusInvalidNANTokenIsNotUsable(t *testing.T) {
	for name, sess := range map[string]string{"alone": "", "with saved token": statusOnlyPAT} {
		t.Run(name, func(t *testing.T) {
			r := runAuthStatusCase(t, statusCase{session: sess, nanToken: "garbage-token-value", status: http.StatusOK, body: statusMeBody(true), asJSON: true})
			got := decodeStatus(t, r.out)
			assertProbes(t, r, 0)
			assertNoLeaks(t, r.out)
			if got.Credentials.NANToken != nanTokenInvalid {
				t.Errorf("nan_token=%q, want invalid", got.Credentials.NANToken)
			}
			// NAN_TOKEN goes first and is refused: nan run does not fall back.
			assertStatusOp(t, got, "runs", statusUnavailable, srcNANToken)
			assertStatusOp(t, got, "write_api", statusUnavailable, srcNANToken)
		})
	}
}

func TestAuthStatusAPIKeysNeverAuthorizeWriteAPI(t *testing.T) {
	t.Run("saved key", func(t *testing.T) {
		r := runAuthStatusCase(t, statusCase{session: statusOnlyKey, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
		got := decodeStatus(t, r.out)
		assertProbes(t, r, 0)
		assertNoLeaks(t, r.out)
		assertStatusOp(t, got, "runs", statusServerDecides, srcSavedInference)
		assertStatusOp(t, got, "setup", statusServerDecides, srcSavedInference)
		assertStatusOp(t, got, "write_api", statusUnavailable, "")
		assertStatusOp(t, got, "dashboard", statusUnavailable, "")
	})
	t.Run("NAN_TOKEN key", func(t *testing.T) {
		r := runAuthStatusCase(t, statusCase{nanToken: testKey, status: http.StatusOK, body: statusMeBody(true), asJSON: true})
		got := decodeStatus(t, r.out)
		assertProbes(t, r, 0)
		assertNoLeaks(t, r.out)
		if got.Credentials.NANToken != nanTokenAPIKey {
			t.Errorf("nan_token=%q, want api_key", got.Credentials.NANToken)
		}
		assertStatusOp(t, got, "runs", statusServerDecides, srcNANToken)
		assertStatusOp(t, got, "write_api", statusUnavailable, srcNANToken)
		if !strings.Contains(got.Operations["write_api"].Reason, "API key") {
			t.Errorf("write_api reason should say API keys cannot write: %q", got.Operations["write_api"].Reason)
		}
		// setup never reads NAN_TOKEN.
		assertStatusOp(t, got, "setup", statusUnavailable, "")
	})
}

// --- privacy and the human rendering ---

func TestAuthStatusNoPersonalDataJSONAndHuman(t *testing.T) {
	for _, asJSON := range []bool{true, false} {
		for name, c := range map[string]statusCase{
			"active":  {session: statusAll, status: http.StatusOK, body: statusMeBody(true)},
			"expired": {session: statusAll, status: http.StatusUnauthorized, body: `{"error":"` + statusServerError + `"}`},
			"offline": {session: statusAll, status: http.StatusBadGateway, body: statusServerError},
		} {
			c.asJSON = asJSON
			t.Run(name, func(t *testing.T) {
				r := runAuthStatusCase(t, c)
				assertNoLeaks(t, r.out)
				assertSessionUntouched(t, r)
			})
		}
	}
}

func TestAuthStatusHuman(t *testing.T) {
	for name, tc := range map[string]struct {
		c    statusCase
		want []string
	}{
		"active": {
			statusCase{session: statusOnlySession, status: http.StatusOK, body: statusMeBody(true)},
			[]string{"active", "signed in", "dashboard", "runs", "byok runs", "setup", "write api", "session"},
		},
		"expired": {
			statusCase{session: statusOnlySession, status: http.StatusUnauthorized, body: `{}`},
			[]string{"expired", "not signed in", "nan auth login"},
		},
		"offline": {
			statusCase{session: statusOnlySession, status: 0},
			[]string{"unverified", "not signed in", "could not"},
		},
		"missing": {
			statusCase{status: http.StatusOK},
			[]string{"missing", "not signed in", "nan auth login"},
		},
		"invalid NAN_TOKEN": {
			statusCase{nanToken: "garbage-token-value", status: http.StatusOK},
			[]string{"invalid", tokenEnvVar, "not a valid token"},
		},
		"token only": {
			statusCase{session: statusOnlyPAT, status: http.StatusOK},
			[]string{"server decides", "not guaranteed", "saved platform token"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := runAuthStatusCase(t, tc.c)
			assertNoLeaks(t, r.out)
			low := strings.ToLower(r.out)
			for _, w := range tc.want {
				if !strings.Contains(low, strings.ToLower(w)) {
					t.Errorf("human output lacks %q:\n%s", w, r.out)
				}
			}
			if strings.HasPrefix(strings.TrimSpace(r.out), "{") {
				t.Errorf("human output is JSON:\n%s", r.out)
			}
		})
	}
}

func TestAuthStatusHelpNamesOverrides(t *testing.T) {
	cmd := newAuthStatusCmd(func() *app { return nil })
	help := cmd.Long
	for _, want := range []string{"--token-file", "--key", tokenEnvVar, "/api/auth/me", "--byok-secret"} {
		if !strings.Contains(help, want) {
			t.Errorf("help lacks %q:\n%s", want, help)
		}
	}
	if cmd.Flags().HasFlags() {
		t.Errorf("status should add no flags of its own:\n%s", cmd.Flags().FlagUsages())
	}
}

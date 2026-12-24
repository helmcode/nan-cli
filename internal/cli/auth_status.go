package cli

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
	"github.com/helmcode/nan-cli/internal/ui"
)

// `nan auth status` says whether the saved session is one the platform still
// accepts, and which credential each kind of command would use. It is read
// only: the session file is never written, whatever the platform answers.
//
// Privacy: nothing about the member is printed (no email, tier, state, name
// or account), and never a token, key, cookie or the text of an error, which
// can carry what the platform or a proxy put in it.
//
// The only request it makes is GET /api/auth/me with the saved session.
// Platform tokens and API keys are never sent: what they can do is reported
// as "server_decides".

const authStatusLong = `Show whether you are signed in, and which credential each kind of
command would use. Nothing about your account is printed, and never a
token, key or cookie.

A saved session counts as signed in only when nan.builders accepts it: this
asks /api/auth/me once, with the saved session and nothing else. Platform
tokens and API keys are never sent anywhere by this command. An expired
session stays saved: this command never changes or deletes anything.

Session: active, expired, unverified (nan.builders could not be asked),
missing, or unreadable (the session file is damaged).

Each operation is one of:
  available       the credential it uses was checked just now and works
  unavailable     it would be refused; the reason says what to do
  unverified      it uses the session, which could not be checked
  server decides  it uses a token or key this command does not check, so
                  access is not guaranteed: the platform decides when the
                  command sends it (a platform token needs the right scopes)

Operations, and what they use, first match wins:
  dashboard   nan, nan me, nan metrics, nan gpu: the session only.
  runs        nan run, nan runs, nan automations ls/show/run/deliveries,
              nan approvals: ` + tokenEnvVar + `, a saved platform token, the
              session, a saved API key.
  byok runs   nan run --byok-secret: the session only; it refuses to start
              while ` + tokenEnvVar + ` is set.
  setup       nan setup: the saved API key.
  write api   nan secrets, nan notifications, automation changes and
              triggers: the session (if the platform enables CLI writes for
              your account), then ` + tokenEnvVar + `, then a saved platform token
              with the scope each command needs. API keys never work here.

Flags given to a command override what is shown here, for that command only:
  --token-file  nan run, nan runs, nan automations, nan approvals: used
                unless ` + tokenEnvVar + ` is set. nan secrets, nan notifications and
                automation changes: used before anything else.
                --byok-secret refuses it, as it refuses ` + tokenEnvVar + `.
  --key         nan setup: used instead of the saved API key.

With --json, the same as machine-readable JSON.`

func newAuthStatusCmd(get func() *app) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show whether you are signed in and which credential each command uses",
		Long:  authStatusLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runAuthStatus(cmd.Context(), get())
		},
	}
}

// What the saved session turned out to be.
const (
	sessionMissing    = "missing"
	sessionActive     = "active"
	sessionExpired    = "expired"
	sessionUnverified = "unverified"
	sessionUnreadable = "unreadable"
)

// What an operation would get.
const (
	statusAvailable     = "available"
	statusUnavailable   = "unavailable"
	statusUnverified    = "unverified"
	statusServerDecides = "server_decides"
)

// Where an operation's credential comes from.
const (
	srcSession            = "session"
	srcNANToken           = tokenEnvVar
	srcSavedPlatformToken = "saved_platform_token"
	srcSavedInference     = "saved_api_key"
)

// What NAN_TOKEN holds, by shape only.
const (
	nanTokenUnset    = "unset"
	nanTokenPlatform = "platform_token"
	nanTokenAPIKey   = "api_key"
	nanTokenInvalid  = "invalid"
)

// authStatusResult is the JSON of `nan auth status --json`. It has no field
// for anything about the member, on purpose.
type authStatusResult struct {
	SignedIn    bool              `json:"signed_in"`
	Session     string            `json:"session"`
	Credentials statusCredentials `json:"credentials"`
	Operations  statusOperations  `json:"operations"`
}

// statusCredentials is which credentials are present, never their values.
type statusCredentials struct {
	SavedSession       bool   `json:"saved_session"`
	SavedPlatformToken bool   `json:"saved_platform_token"`
	SavedAPIKey        bool   `json:"saved_api_key"`
	NANToken           string `json:"nan_token"`
}

type statusOperations struct {
	Dashboard opStatus `json:"dashboard"`
	Runs      opStatus `json:"runs"`
	BYOKRuns  opStatus `json:"byok_runs"`
	Setup     opStatus `json:"setup"`
	WriteAPI  opStatus `json:"write_api"`
}

// opStatus is what one kind of command would authenticate with.
type opStatus struct {
	Status   string   `json:"status"`
	Source   string   `json:"source,omitempty"`
	Reason   string   `json:"reason,omitempty"`
	Commands []string `json:"commands"`
}

var (
	dashboardCommands = []string{"nan", "nan me", "nan metrics", "nan gpu"}
	runsCommands      = []string{"nan run", "nan runs", "nan automations ls|show|run|deliveries", "nan approvals"}
	byokCommands      = []string{"nan run --byok-secret"}
	setupCommands     = []string{"nan setup"}
	writeCommands     = []string{"nan secrets", "nan notifications", "nan automations create|edit|enable|disable|rm|triggers"}
)

// statusInputs is everything the report is worked out from.
type statusInputs struct {
	sess     *session.Session // nil when missing or unreadable
	state    string
	features *api.Features // set only when the session is active
	envSet   bool          // NAN_TOKEN is set, even to something unusable
	nanToken string
	// pinReason is why the account pin blocks an active session, "" when it
	// does not. It never names an account.
	pinReason string
}

func runAuthStatus(ctx context.Context, a *app) error {
	in := gatherStatus(ctx)
	r := buildAuthStatus(in)
	if a.p.JSONMode() {
		return a.p.JSON(r)
	}
	printAuthStatusHuman(a.p, r)
	return nil
}

// gatherStatus reads the session the same way the commands do, and asks
// /api/auth/me about it once. The session file is read, never written: an
// expired session is reported, not cleared.
func gatherStatus(ctx context.Context) statusInputs {
	env := os.Getenv(tokenEnvVar)
	in := statusInputs{envSet: env != "", nanToken: nanTokenKind(env)}

	sess, err := session.Load()
	switch {
	case errors.Is(err, session.ErrNotLoggedIn):
		in.state = sessionMissing
		return in
	case err != nil:
		in.state = sessionUnreadable
		return in
	}
	in.sess = sess
	if !sess.SignedIn() {
		in.state = sessionMissing
		return in
	}

	// The same request, through the same client, that the write commands
	// make to read features.write_api (requireWriteAPI): one call tells
	// both whether the session is accepted and whether it may write, and
	// whether it is of the pinned account.
	f, id, err := credential{kind: credSession, session: sess.Token}.client().FeaturesAndAccount(ctx)
	switch {
	case err == nil:
		in.state, in.features, in.pinReason = sessionActive, f, pinReason(id)
	case errors.Is(err, api.ErrSessionExpired):
		in.state = sessionExpired
	default:
		// Unreachable, a server error, an answer this version cannot read:
		// none of them says anything about the session.
		in.state = sessionUnverified
	}
	return in
}

// pinReason is why the commands would refuse to send a session of account
// id ("" when the platform named none), or "" when they would not.
func pinReason(id string) string {
	pin, err := session.AccountPin()
	switch {
	case err != nil:
		return "the account pinned for this profile could not be read: check ~/.config/nan/config.json"
	case pin == "" || pin == id:
		return ""
	case id == "":
		return "an account is pinned for this profile and nan.builders did not confirm the account ID of this session: try again later"
	}
	return "this session is not the account pinned for this profile: sign in with the pinned account, or review the pin with nan config inspect account"
}

// nanTokenKind is what NAN_TOKEN holds, by the shape the commands check
// before sending it.
func nanTokenKind(v string) string {
	if v == "" {
		return nanTokenUnset
	}
	tok := strings.TrimSpace(v)
	switch {
	case !validTokenShape(tok):
		return nanTokenInvalid
	case strings.HasPrefix(tok, "sk-"):
		return nanTokenAPIKey
	}
	return nanTokenPlatform
}

func buildAuthStatus(in statusInputs) authStatusResult {
	r := authStatusResult{
		SignedIn: in.state == sessionActive,
		Session:  in.state,
		Credentials: statusCredentials{
			SavedSession: in.sess.SignedIn(),
			NANToken:     in.nanToken,
		},
	}
	if in.sess != nil {
		r.Credentials.SavedPlatformToken = in.sess.PlatformToken != ""
		r.Credentials.SavedAPIKey = in.sess.APIKey != ""
	}
	r.Operations = statusOperations{
		Dashboard: dashboardStatus(in),
		Runs:      runsStatus(in),
		BYOKRuns:  byokStatus(in),
		Setup:     setupStatus(in),
		WriteAPI:  writeAPIStatus(in),
	}
	return r
}

// Reasons shared by several operations. None of them repeats a value or an
// error's text.
const (
	reasonNotSignedIn = "not signed in: run nan auth login"
	reasonUnreadable  = "the saved session file is damaged: run nan auth login"
	reasonExpired     = "the saved session has expired: run nan auth login"
	reasonUnverified  = "nan.builders did not confirm the saved session (no connection, or trouble on its side): try again later, no need to sign in again"
	reasonEnvInvalid  = tokenEnvVar + " is set but is not a valid token (nan_pat_... or sk-...); it is used first and " +
		"nothing else is tried: fix or unset it"
)

// viaSession is an operation that would send the saved session, by what
// /api/auth/me made of it. after, when set, is said of an expired session:
// what the command does NOT fall back to.
func viaSession(in statusInputs, cmds []string, after string) opStatus {
	op := opStatus{Source: srcSession, Commands: cmds}
	switch in.state {
	case sessionActive:
		if in.pinReason != "" {
			return unavailable(cmds, srcSession, in.pinReason)
		}
		op.Status = statusAvailable
	case sessionExpired:
		op.Status, op.Reason = statusUnavailable, reasonExpired+after
	default:
		op.Status, op.Reason = statusUnverified, reasonUnverified
	}
	return op
}

func unavailable(cmds []string, source, reason string) opStatus {
	return opStatus{Status: statusUnavailable, Source: source, Reason: reason, Commands: cmds}
}

// dashboardStatus: the dashboard, nan me, nan metrics and nan gpu send the
// session and nothing else (requireSession, app).
func dashboardStatus(in statusInputs) opStatus {
	switch {
	case in.state == sessionUnreadable:
		return unavailable(dashboardCommands, "", reasonUnreadable)
	case in.sess.SignedIn():
		return viaSession(in, dashboardCommands, "")
	case in.envSet || (in.sess != nil && (in.sess.PlatformToken != "" || in.sess.APIKey != "")):
		return unavailable(dashboardCommands, "", "these need a session from nan auth login: platform tokens and API keys do not work here")
	}
	return unavailable(dashboardCommands, "", reasonNotSignedIn)
}

// runsStatus is what resolveCredential, the run commands' own choice, picks.
func runsStatus(in statusInputs) opStatus {
	cred, err := resolveCredential(os.Getenv, "")
	if err != nil {
		switch {
		case in.envSet:
			return unavailable(runsCommands, srcNANToken, reasonEnvInvalid)
		case in.state == sessionUnreadable:
			return unavailable(runsCommands, "", reasonUnreadable)
		}
		return unavailable(runsCommands, "", "not signed in: run nan auth login, or set "+tokenEnvVar+" to a platform token or an API key")
	}
	switch cred.kind {
	case credEnv:
		return serverDecides(runsCommands, srcNANToken, tokenEnvVar+" is used first")
	case credStoredToken:
		return serverDecides(runsCommands, srcSavedPlatformToken, "the saved platform token is used before the session")
	case credStoredKey:
		return serverDecides(runsCommands, srcSavedInference, "the saved API key is used, as nothing else is saved")
	}
	after := ""
	if in.sess != nil && in.sess.APIKey != "" {
		after = "; the session is used before the saved API key, so the key is not tried while the session is saved"
	}
	return viaSession(in, runsCommands, after)
}

// byokStatus is what byokCredential accepts: the session, and only when
// NAN_TOKEN is not set.
func byokStatus(in statusInputs) opStatus {
	if _, err := byokCredential(os.Getenv, ""); err != nil {
		switch {
		case in.envSet:
			return unavailable(byokCommands, srcNANToken, tokenEnvVar+" is set: runs with your own provider key refuse to start "+
				"while it is; unset it to use your session")
		case in.state == sessionUnreadable:
			return unavailable(byokCommands, "", reasonUnreadable)
		}
		return unavailable(byokCommands, "", "runs with your own provider key need your session: run nan auth login "+
			"(platform tokens and API keys cannot start them)")
	}
	return viaSession(in, byokCommands, "")
}

// setupStatus: nan setup writes the saved API key into the coding tools
// unless --key gives another; it never reads NAN_TOKEN.
func setupStatus(in statusInputs) opStatus {
	if in.sess != nil && in.sess.APIKey != "" {
		return serverDecides(setupCommands, srcSavedInference, "nan setup checks the key against the cluster before writing it")
	}
	return unavailable(setupCommands, "", "no saved API key: "+saveKeyHint)
}

// writeAPIStatus is what newWriteEnv, the write commands' own choice, picks,
// and for a session what features.write_api says, as requireWriteAPI reads
// it. A session the platform does not take writes from is refused: the
// write commands do not fall back to a token.
func writeAPIStatus(in statusInputs) opStatus {
	env, err := newWriteEnv()
	if err != nil {
		// The write commands skip a NAN_TOKEN that is only blanks.
		envUsed := strings.TrimSpace(os.Getenv(tokenEnvVar)) != ""
		switch {
		case in.state == sessionUnreadable:
			return unavailable(writeCommands, "", reasonUnreadable)
		case envUsed && in.nanToken == nanTokenInvalid:
			return unavailable(writeCommands, srcNANToken, reasonEnvInvalid)
		case envUsed && in.nanToken == nanTokenAPIKey:
			return unavailable(writeCommands, srcNANToken, tokenEnvVar+" holds an API key (sk-): API keys never read or write "+
				"secrets and never change automations; use nan auth login or a platform token with the scopes you need")
		case !envUsed && in.sess != nil && in.sess.PlatformToken != "":
			// Only an sk- key saved as the platform token gets here.
			return unavailable(writeCommands, srcSavedPlatformToken, "the saved platform token is an API key (sk-), and API keys never work here")
		}
		return unavailable(writeCommands, "", "not signed in: run nan auth login, or set "+tokenEnvVar+
			" to a platform token with the scopes you need (a saved API key never works here)")
	}
	switch env.cred.kind {
	case credEnv:
		return serverDecides(writeCommands, srcNANToken, writeTokenNote)
	case credStoredToken:
		return serverDecides(writeCommands, srcSavedPlatformToken, writeTokenNote)
	}
	if in.state == sessionActive && in.pinReason == "" && !in.features.WriteAPI {
		return unavailable(writeCommands, srcSession, "the platform does not take writes from the CLI for your account yet: "+
			"use the portal; while a session is saved, "+tokenEnvVar+" and a saved platform token are not tried")
	}
	return viaSession(in, writeCommands, "; while it is saved, "+tokenEnvVar+" and a saved platform token are not tried "+
		"(--token-file overrides it)")
}

//nolint:gosec // G101: names scopes, not a credential
const writeTokenNote = "a platform token needs the scope of each command (" +
	scopeSecretsRead + ", " + scopeSecretsWrite + ", " + scopeAutomationsWrite + "), added in the portal only"

func serverDecides(cmds []string, source, why string) opStatus {
	return opStatus{
		Status:   statusServerDecides,
		Source:   source,
		Reason:   why + "; not checked here, so effective access is not guaranteed: the platform decides when a command sends it",
		Commands: cmds,
	}
}

// --- for a person ---

var statusOpLabels = []string{"dashboard", "runs", "byok runs", "setup", "write api"}

func printAuthStatusHuman(p *Printer, r authStatusResult) {
	p.Section("session")
	sessTag := ui.Tag(r.Session, ui.TagWarn)
	if r.SignedIn {
		sessTag = ui.Tag(r.Session, ui.TagOK)
	}
	p.KV([][2]string{{"Session", sessTag}})
	switch r.Session {
	case sessionActive:
		p.Note("%s", "Signed in: nan.builders accepted the saved session.")
	case sessionExpired:
		p.Note("%s", "Not signed in: the saved session has expired. Run: nan auth login")
	case sessionUnverified:
		p.Note("%s", "Not signed in, as far as can be told: could not reach nan.builders to check the saved session.")
	case sessionUnreadable:
		p.Note("%s", "Not signed in: the saved session file is damaged. Run: nan auth login")
	default:
		p.Note("%s", "Not signed in. Run: nan auth login")
	}

	p.Section("credentials")
	p.KV([][2]string{
		{"Saved session", presentLabel(r.Credentials.SavedSession)},
		{"Saved platform token", presentLabel(r.Credentials.SavedPlatformToken)},
		{"Saved API key", presentLabel(r.Credentials.SavedAPIKey)},
		{tokenEnvVar, nanTokenLabel(r.Credentials.NANToken)},
	})

	p.Section("credential per operation")
	ops := []opStatus{r.Operations.Dashboard, r.Operations.Runs, r.Operations.BYOKRuns, r.Operations.Setup, r.Operations.WriteAPI}
	rows := make([][2]string, 0, len(ops)*3)
	for i, op := range ops {
		value := opStatusTag(op.Status)
		if op.Source != "" {
			value += " " + ui.Faint("via") + " " + ui.Mono(sourceLabel(op.Source))
		}
		rows = append(rows, [2]string{statusOpLabels[i], value})
		rows = append(rows, [2]string{"", ui.Faint(strings.Join(op.Commands, ", "))})
		if op.Reason != "" {
			rows = append(rows, [2]string{"", op.Reason})
		}
	}
	p.KV(rows)
	p.Blank()
}

func presentLabel(v bool) string {
	if v {
		return ui.Tag("saved", ui.TagOK)
	}
	return ui.Faint("none")
}

func nanTokenLabel(kind string) string {
	switch kind {
	case nanTokenPlatform:
		return ui.Tag("platform token", ui.TagOK)
	case nanTokenAPIKey:
		return ui.Tag("API key", ui.TagOK)
	case nanTokenInvalid:
		return ui.Tag("invalid", ui.TagDanger) + " " + ui.Faint("set, but not a valid token")
	}
	return ui.Faint("unset")
}

func opStatusTag(s string) string {
	switch s {
	case statusAvailable:
		return ui.Tag("available", ui.TagOK)
	case statusServerDecides:
		return ui.Tag("server decides", ui.TagNeutral)
	case statusUnverified:
		return ui.Tag("unverified", ui.TagWarn)
	}
	return ui.Tag("unavailable", ui.TagDanger)
}

func sourceLabel(src string) string {
	switch src {
	case srcSavedPlatformToken:
		return "saved platform token"
	case srcSavedInference:
		return "saved API key"
	}
	return src
}

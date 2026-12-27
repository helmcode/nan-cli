package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

const (
	marketplaceSpace       = `[{"id":42,"slug":"demo","status":"active","tier":"basic","ownerEmail":"sensitive"}]`
	marketplaceEntry       = `{"kind":"postgres-pgvector","displayName":"PostgreSQL + pgvector","defaultVersion":"17","protocol":"tcp","supportsPublic":true,"defaults":{"cpu":"500m","memory":"512Mi","storage":"10Gi"},"bounds":{"min":{"cpu":"250m","memory":"256Mi","storage":"1Gi"},"max":{"cpu":"1","memory":"1Gi","storage":"12Gi"}},"unknown":"sensitive"}`
	marketplaceRow         = `{"id":7,"spaceId":42,"name":"postgres","kind":"postgres-pgvector","status":"running","version":"17","exposePublic":false,"cpuRequest":"500m","memRequest":"512Mi","storageSize":"10Gi","connectionSecretName":"sensitive","connection":{"password":"sensitive"}}`
	marketplaceListPath    = "/api/spaces/42/marketplace"
	marketplaceCatalogPath = "/api/marketplace/catalog?space_id=42"
)

type marketplaceFixture struct {
	spaces, catalog, installed, reply string
	status                            int
	writes                            []string
}

func (f *marketplaceFixture) run(t *testing.T, token string, args ...string) (string, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" || r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("marketplace must use the signed-in session")
		}
		w.Header().Set("Content-Type", "application/json")
		var body string
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /api/spaces":
			body = cmp.Or(f.spaces, marketplaceSpace)
		case "GET /api/marketplace/catalog":
			if len(args) > 1 && strings.Contains(strings.Join(args, " "), "--space") {
				t.Error("requested a global catalog for a Space")
			}
			body = cmp.Or(f.catalog, "["+marketplaceEntry+"]")
		case "GET " + marketplaceCatalogPath:
			body = cmp.Or(f.catalog, "["+marketplaceEntry+"]")
		case "GET " + marketplaceListPath:
			body = cmp.Or(f.installed, "[]")
		case "POST " + marketplaceListPath:
			b, err := io.ReadAll(r.Body)
			if err != nil || r.Header.Get("Content-Type") != "application/json" {
				t.Error("invalid install request")
			}
			f.writes = append(f.writes, string(b))
			if f.status == 0 {
				w.WriteHeader(http.StatusCreated)
			} else {
				w.WriteHeader(f.status)
			}
			body = cmp.Or(f.reply, marketplaceRow)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	var out bytes.Buffer
	a := &app{session: &session.Session{Token: token, APIKey: "ignored"}, client: api.New(token, api.WithBaseURL(srv.URL)), p: &Printer{out: &out, errOut: &out, width: 112}}
	cmd := newMarketplaceCmd(func() *app { return a })
	cmd.PersistentFlags().BoolVar(&a.p.asJSON, "json", false, "")
	cmd.SetArgs(args)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(t.Context())
	if strings.Contains(out.String()+fmt.Sprint(err), "sensitive") {
		t.Fatal("private response fields printed")
	}
	return out.String(), err
}

func TestMarketplaceLists(t *testing.T) {
	for _, tc := range []struct {
		args string
		want []string
	}{
		{"ls", []string{"postgres-pgvector", "17", "500m", "512Mi", "10Gi", "250m", "256Mi", "1Gi"}},
		{"ls --space demo", []string{"postgres-pgvector", "12Gi"}},
		{"installed --space 42", []string{"postgres", "running", "7", "private"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			f := &marketplaceFixture{installed: "[" + marketplaceRow + "]"}
			args := strings.Fields(tc.args)
			out, err := f.run(t, "session", args...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.args, out, tc.want...)
			out, err = f.run(t, "session", append(args, "--json")...)
			if err != nil || !json.Valid([]byte(out)) || !strings.Contains(out, "postgres-pgvector") || len(f.writes) != 0 {
				t.Errorf("JSON %q, err %v, writes %v", out, err, f.writes)
			}
		})
	}
	f := &marketplaceFixture{catalog: "[]"}
	for _, args := range [][]string{{"ls"}, {"installed", "--space", "demo"}} {
		out, err := f.run(t, "session", args...)
		if err != nil || !strings.Contains(out, "No ") {
			t.Errorf("empty list %q, err %v", out, err)
		}
		out, err = f.run(t, "session", append(args, "--json")...)
		if err != nil || strings.TrimSpace(out) != "[]" {
			t.Errorf("empty JSON %q, err %v", out, err)
		}
	}
}

func TestMarketplaceInstall(t *testing.T) {
	for _, tc := range []struct {
		kind, input, name, flags, cpu, memory, storage string
		public                                         bool
	}{
		{"postgres-pgvector", "postgres", "postgres", "", "500m", "512Mi", "10Gi", false},
		{"postgres-pgvector", "postgres-pgvector", "db", "--name db --storage 2Gi", "500m", "512Mi", "2Gi", false},
		{"qdrant", "qdrant", "vectors", "--name vectors --cpu 1 --memory 1Gi --storage 1024Mi --public", "1", "1Gi", "1024Mi", true},
		{"chromadb", "chromadb", "chromadb", "--cpu 250m --memory 256Mi --storage 1Gi", "250m", "256Mi", "1Gi", false},
		{"mongodb", "mongodb", "mongodb", "", "500m", "512Mi", "10Gi", false},
		{"new-kind", "new-kind", "new-kind", "--storage 12Gi", "500m", "512Mi", "12Gi", false},
	} {
		t.Run(tc.input, func(t *testing.T) {
			entry := strings.ReplaceAll(marketplaceEntry, "postgres-pgvector", tc.kind)
			if tc.kind == "qdrant" || tc.kind == "chromadb" {
				entry = strings.ReplaceAll(entry, "tcp", "http")
			}
			if tc.kind == "mongodb" {
				entry = strings.ReplaceAll(entry, "true", "false")
			}
			reply := fmt.Sprintf(`{"id":7,"spaceId":42,"name":%q,"kind":%q,"status":"running","version":"17","exposePublic":%t,"cpuRequest":%q,"memRequest":%q,"storageSize":%q,"connectionSecretName":"sensitive"}`, tc.name, tc.kind, tc.public, tc.cpu, tc.memory, tc.storage)
			f := &marketplaceFixture{catalog: "[" + entry + "]", reply: reply}
			args := strings.Fields("install " + tc.input + " --space demo " + tc.flags)
			want := fmt.Sprintf(`{"kind":%q,"name":%q,"cpu":%q,"memory":%q,"storage":%q,"expose_public":%t}`, tc.kind, tc.name, tc.cpu, tc.memory, tc.storage, tc.public)
			out, err := f.run(t, "session", append(args, "--dry-run", "--json")...)
			var preview struct {
				DryRun  bool            `json:"dry_run"`
				SpaceID int64           `json:"spaceId"`
				Request json.RawMessage `json:"request"`
			}
			if err != nil || json.Unmarshal([]byte(out), &preview) != nil || !preview.DryRun || preview.SpaceID != 42 || !sameGPUJSON(string(preview.Request), want) || len(f.writes) != 0 {
				t.Fatalf("preview %q, err %v, writes %v", out, err, f.writes)
			}
			out, err = f.run(t, "session", append(args, "--dry-run")...)
			if err != nil || len(f.writes) != 0 {
				t.Fatal("preview was not read-only", err)
			}
			access := "private"
			if tc.public {
				access = "public"
			}
			wantAll(t, "preview", out, "demo", tc.kind, tc.name, tc.cpu, tc.memory, tc.storage, access, "--dry-run")
			out, err = f.run(t, "session", append(args, "--json")...)
			if err == nil || !strings.Contains(err.Error(), "--yes") || len(f.writes) != 0 || out != "" {
				t.Fatalf("unconfirmed %q, err %v, writes %v", out, err, f.writes)
			}
			out, err = f.run(t, "session", append(args, "--yes", "--json")...)
			if err != nil || len(f.writes) != 1 || !sameGPUJSON(f.writes[0], want) || !json.Valid([]byte(out)) || !strings.Contains(out, tc.name) {
				t.Fatalf("installed %q, err %v, writes %v", out, err, f.writes)
			}
		})
	}
	f := &marketplaceFixture{}
	out, err := f.run(t, "session", "install", "postgres", "--space", "42", "--yes")
	if err != nil || len(f.writes) != 1 {
		t.Fatalf("install: %v, %v", err, f.writes)
	}
	wantAll(t, "install", out, "postgres", "7", "nan marketplace installed --space demo")
}

func TestMarketplaceInstallRejectsUnsafeInput(t *testing.T) {
	for _, tc := range []struct {
		args, hint string
		f          marketplaceFixture
	}{
		{"unknown --json", "--help", marketplaceFixture{}},
		{"install postgres --space demo --name bad-", "--name", marketplaceFixture{}},
		{"install postgres --space --dry-run --space demo --json", "--space", marketplaceFixture{}},
		{"install postgres --space demo --name --dry-run --name safe", "--name", marketplaceFixture{}},
		{"install postgres", "--space", marketplaceFixture{}},
		{"installed", "--space", marketplaceFixture{}},
		{"install postgres --space wrong", "", marketplaceFixture{}},
		{"install postgres --space demo --name bad/name", "--name", marketplaceFixture{}},
		{"install postgres --space demo --name " + strings.Repeat("x", 41), "--name", marketplaceFixture{}},
		{"install postgres --space demo --name=", "--name", marketplaceFixture{}},
		{"install postgres --space demo --cpu=", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo --cpu 0", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo --cpu NaN", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo --cpu 249m", "250m", marketplaceFixture{}},
		{"install postgres --space demo --cpu 1001m", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo --memory 255Mi", "256Mi", marketplaceFixture{}},
		{"install postgres --space demo --memory 1025Mi", "1Gi", marketplaceFixture{}},
		{"install postgres --space demo --storage 0Gi", "--storage", marketplaceFixture{}},
		{"install postgres --space demo --storage 13Gi", "12Gi", marketplaceFixture{}},
		{"install postgres --space demo --storage 1MB", "--storage", marketplaceFixture{}},
		{"install postgres --space demo --storage 999999999999999999Gi", "--storage", marketplaceFixture{}},
		{"install postgres --space demo --cpu 999999999999999999", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo --storage 1", "--storage", marketplaceFixture{}},
		{"install postgres --space demo --memory 500m", "--memory", marketplaceFixture{}},
		{"install postgres --space demo --cpu 1Gi", "--cpu", marketplaceFixture{}},
		{"install postgres --space demo", "", marketplaceFixture{catalog: "[" + strings.ReplaceAll(marketplaceEntry, "12Gi", "malformed") + "]"}},
		{"install postgres --space demo", "", marketplaceFixture{installed: "[" + strings.ReplaceAll(marketplaceRow, `"spaceId":42`, `"spaceId":43`) + "]"}},
		{"install postgres --space demo", "", marketplaceFixture{installed: "null"}},
		{"install postgres --space demo", "", marketplaceFixture{catalog: "null"}},
		{"install postgres --space demo --public", "--public", marketplaceFixture{}},
		{"install postgres --space demo --public", "--public", marketplaceFixture{catalog: "[" + strings.NewReplacer("true", "false", "tcp", "http").Replace(marketplaceEntry) + "]"}},
		{"install unknown --space demo", "nan marketplace ls", marketplaceFixture{}},
		{"install postgres --space demo", "active", marketplaceFixture{spaces: strings.ReplaceAll(marketplaceSpace, "active", "suspended")}},
		{"install postgres --space demo", "--name", marketplaceFixture{installed: "[" + marketplaceRow + "]"}},
		{"install postgres --space demo", "", marketplaceFixture{catalog: "[" + marketplaceEntry + "," + marketplaceEntry + "]"}},
		{"install postgres --space demo", "", marketplaceFixture{catalog: "[" + strings.ReplaceAll(marketplaceEntry, "500m", `500m\n\u001b[31m`) + "]"}},
		{"install postgres --space demo", "", marketplaceFixture{catalog: "[" + strings.ReplaceAll(marketplaceEntry, "12Gi", "0") + "]"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := strings.Fields(tc.args)
			if args[0] == "install" {
				args = append(args, "--yes")
			}
			_, err := tc.f.run(t, "session", args...)
			if err == nil || !strings.Contains(err.Error(), tc.hint) || len(tc.f.writes) != 0 {
				t.Errorf("error %v, want %q, writes %v", err, tc.hint, tc.f.writes)
			}
		})
	}
}

func TestMarketplaceSafety(t *testing.T) {
	t.Setenv("NAN_TOKEN", "ignored")
	for _, args := range []string{"ls", "installed --space demo", "install postgres --space demo --yes"} {
		f := &marketplaceFixture{}
		if _, err := f.run(t, "", strings.Fields(args)...); err == nil || !strings.Contains(err.Error(), "auth login") {
			t.Errorf("missing session %v", err)
		}
	}
	for _, tc := range []struct {
		status int
		reply  string
	}{
		{409, `{"error":"quota_exceeded","fit":{"message":"sensitive"}}`},
		{500, `{"error":"sensitive"}`},
		{201, `{}`},
		{201, strings.Replace(marketplaceRow, "10Gi", "20Gi", 1)},
		{201, strings.Replace(marketplaceRow, "running", "failed", 1)},
		{201, strings.Replace(marketplaceRow, `"spaceId":42`, `"spaceId":43`, 1)},
		{201, strings.Replace(marketplaceRow, `"exposePublic":false`, `"exposePublic":true`, 1)},
	} {
		f := &marketplaceFixture{reply: tc.reply, status: tc.status}
		out, err := f.run(t, "session", "install", "postgres", "--space", "demo", "--yes", "--json")
		if err == nil || out != "" || len(f.writes) != 1 || !strings.Contains(err.Error(), "nan marketplace installed") {
			t.Errorf("install %d out %q, err %v, writes %v", tc.status, out, err, f.writes)
		}
	}
	f := &marketplaceFixture{
		catalog:   "[" + strings.ReplaceAll(marketplaceEntry, `"17"`, `"17\u001b[31m\n\u202e"`) + "]",
		installed: "[" + strings.ReplaceAll(marketplaceRow, "running", `running\u001b[31m\n\u202e`) + "]",
	}
	for _, args := range []string{"ls", "installed --space demo"} {
		out, err := f.run(t, "session", strings.Fields(args)...)
		if err != nil || strings.Contains(out, "\u202e") || strings.Contains(out, "[31m") {
			t.Errorf("terminal controls %q, err %v", out, err)
		}
	}
}

func TestMarketplaceWithoutCapacityEstimate(t *testing.T) {
	f := &marketplaceFixture{catalog: "[" + strings.Replace(marketplaceEntry, `"max":{"cpu":"1","memory":"1Gi","storage":"12Gi"}`, `"max":{"cpu":"","memory":"","storage":""}`, 1) + "]"}
	out, err := f.run(t, "session", "ls", "--space", "demo")
	if err != nil || !strings.Contains(out, "unavailable") {
		t.Fatalf("missing capacity: %q, err %v", out, err)
	}
	out, err = f.run(t, "session", "install", "postgres", "--space", "demo", "--dry-run", "--yes")
	if err != nil || len(f.writes) != 0 || !strings.Contains(out, "--dry-run") {
		t.Fatalf("preview with missing capacity: %q, err %v", out, err)
	}
}

func TestMarketplacePermissionPreview(t *testing.T) {
	entry := strings.NewReplacer("postgres-pgvector", "qdrant", "tcp", "http").Replace(marketplaceEntry)
	f := &marketplaceFixture{catalog: "[" + entry + "]"}
	for _, mode := range []string{"", "--json"} {
		out, err := f.run(t, "session", strings.Fields("install qdrant --space demo --public "+mode)...)
		if out != "" || err == nil || len(f.writes) != 0 {
			t.Fatalf("unconfirmed install: %s %v", out, err)
		}
		wantAll(t, "confirmation", err.Error(), "--yes", "public", "qdrant", "demo", "512Mi")
	}
	entry = strings.Replace(entry, `"supportsPublic":true`, `"supportsPublic":false`, 1)
	f.catalog = "[" + entry + "]"
	_, err := f.run(t, "session", "install", "qdrant", "--space", "demo", "--public", "--yes")
	if err == nil || !strings.Contains(err.Error(), "--public") || len(f.writes) != 0 {
		t.Fatalf("catalog refusal: %v", err)
	}
}

func TestMarketplaceListErrorsAndAccess(t *testing.T) {
	f := &marketplaceFixture{catalog: "null", installed: "null"}
	for _, args := range []string{"ls --space unknown", "ls", "installed --space demo"} {
		if out, err := f.run(t, "session", strings.Fields(args)...); err == nil || out != "" {
			t.Errorf("%s unexpectedly returned %q, err %v", args, out, err)
		}
	}
	f.catalog = "[" + strings.NewReplacer("postgres-pgvector", "qdrant", "tcp", "http", "1Gi", "1048576Ki").Replace(marketplaceEntry) + "]"
	out, err := f.run(t, "session", "ls", "--space", "demo")
	if err != nil || !strings.Contains(out, "yes") {
		t.Fatalf("public eligible HTTP service: %q, err %v", out, err)
	}
	pg := strings.Replace(marketplaceRow, "false", "true", 1)
	httpService := strings.NewReplacer("postgres-pgvector", "qdrant", "postgres", "test", `"id":7`, `"id":8`).Replace(pg)
	f.installed = "[" + pg + "," + httpService + "]"
	out, err = f.run(t, "session", "installed", "--space", "demo")
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "installed", out, "SSH tunnel", "public")
	out, err = f.run(t, "session", "install", "qdrant", "--space", "demo", "--dry-run")
	if err != nil || !strings.Contains(out, "private") {
		t.Fatalf("quantity in Ki: %q err %v", out, err)
	}
}

func TestMarketplaceAmountOverflows(t *testing.T) {
	for _, bad := range []string{"9999999999999999999m", "9223372036854775808m", "999999999999999999Mi"} {
		if _, ok := marketplaceAmount(bad, strings.HasSuffix(bad, "m"), false); ok {
			t.Errorf("accepted amount %s", bad)
		}
	}
}

func TestMarketplaceRootRefusesUnknownCommand(t *testing.T) {
	fakeHome(t, "")
	if code, _ := execute(t, "marketplace", "unknown", "--json"); code == 0 {
		t.Fatal("unknown subcommand succeeded")
	}
}

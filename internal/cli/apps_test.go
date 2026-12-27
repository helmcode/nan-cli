package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

const (
	appFixture      = `{"id":11,"name":"web","spaceId":7,"repoFullName":"example/web","branch":"main","status":"running","ownerEmail":"hidden-owner","currentImage":"hidden-image","exposed":true,"containerPort":3000,"persistent":true,"persistSize":"1Gi","unexpected":"hidden-field"}`
	appSpaceFixture = `{"id":7,"slug":"demo","status":"active","tier":"basic","namespace":"space-builder-demo","ownerEmail":"hidden-owner"}`
	appInstalls     = `[{"installation_id":8,"account_login":"Example","owner_email":"hidden-owner"}]`
)

type appRequest struct {
	request, body string
	status        int
	response      string
}

func appGET(path, response string) appRequest {
	return appRequest{"GET " + path, "", http.StatusOK, response}
}

// Each command may use only the planned calls, in order. Dry runs and errors
// use the same fixture, so a stray write fails even if the CLI ignores it.
func appServer(t *testing.T, want ...appRequest) {
	t.Helper()
	fakeHome(t, cliSession)
	t.Setenv("NAN_NO_UPDATE_CHECK", "1")
	swap(t, &writeStdinTTY, func() bool { return false })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		request := r.Method + " " + r.URL.RequestURI()
		if i >= len(want) || request != want[i].request {
			t.Errorf("unexpected request %d: %s", i, request)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		spec := want[i]
		if r.Header.Get("Authorization") != "Bearer sess-cli" {
			t.Error("missing session")
		}
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if spec.body == "" {
			if len(got) > 0 {
				t.Error("unexpected request body")
			}
		} else {
			var actual, expected any
			if json.Unmarshal(got, &actual) != nil || json.Unmarshal([]byte(spec.body), &expected) != nil || !reflect.DeepEqual(actual, expected) {
				t.Errorf("wrong JSON for %s", request)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(spec.status)
		_, _ = io.WriteString(w, spec.response)
	}))
	t.Cleanup(func() {
		srv.Close()
		if int(calls.Load()) != len(want) {
			t.Errorf("got %d requests, want %d", calls.Load(), len(want))
		}
	})
	swap(t, &apiBaseURL, srv.URL)
}

func appOutput(t *testing.T, args ...string) string {
	t.Helper()
	code, msg, out := runCaptured(t, args...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, msg)
	}
	assertNoLeak(t, out+msg, "hidden-", "space-builder-demo", "\x1b", "\u202e")
	return out
}

func TestAppsReadCommands(t *testing.T) {
	all := appGET("/api/apps", "["+appFixture+"]")
	space := appGET("/api/spaces", "["+appSpaceFixture+"]")
	detail := appGET("/api/apps/11", appFixture)
	host := appGET("/api/spaces/7", appSpaceFixture)
	for _, tc := range []struct {
		command  string
		want     string
		requests []appRequest
	}{
		{"apps ls", "web", []appRequest{all}},
		{"apps ls --space demo --json", `"spaceId": 7`, []appRequest{space, appGET("/api/spaces/7/apps", "["+appFixture+"]")}},
		{"apps ls --json", "[]", []appRequest{appGET("/api/apps", "[]")}},
		{"apps show web", "https://web-builder-demo.apps.nan.builders", []appRequest{all, host}},
		{"apps show 11 --json", `"url": "https://web-builder-demo.apps.nan.builders"`, []appRequest{detail, host}},
		{"apps builds 11 --json", `"commitSha": "abcd"`, []appRequest{detail, appGET("/api/apps/11/builds", `[{"id":42,"appId":11,"commitSha":"abcd","status":"success","logExcerpt":"hidden-logs","image":"hidden-image"}]`)}},
		{"apps env list web --json", `"name": "MODE"`, []appRequest{all, appGET("/api/apps/11/env?scope=runtime", `[{"name":"MODE","value":"hidden-value"}]`)}},
		{"apps env list 11 --scope build", "MODE", []appRequest{detail, appGET("/api/apps/11/env?scope=build", `[{"name":"MODE","value":"hidden-value"}]`)}},
		{"apps ls", "web", []appRequest{appGET("/api/apps", `[{"id":11,"spaceId":7,"name":"web","status":"ok\u001b[0m\n\u202e"}]`)}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			appServer(t, tc.requests...)
			out := appOutput(t, strings.Fields(tc.command)...)
			if strings.Contains(tc.command, "--json") {
				assertOneJSONDocument(t, out)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("want %q, got %q", tc.want, out)
			}
		})
	}
}

func TestAppsWorkerHasNoURL(t *testing.T) {
	appServer(t, appGET("/api/apps/11", `{"id":11,"spaceId":7,"name":"jobs","exposed":false,"url":"https://untrusted.invalid"}`))
	out := appOutput(t, "apps", "show", "11", "--json")
	assertNoLeak(t, out, "https://")
}

func TestAppsAddressTrimsOwner(t *testing.T) {
	owner := strings.Repeat("a", 29)
	space := strings.Replace(appSpaceFixture, "builder", owner+"-", 1)
	appServer(t, appGET("/api/apps/11", appFixture), appGET("/api/spaces/7", space))
	if out := appOutput(t, "apps", "show", "11"); !strings.Contains(out, "https://web-"+owner+"-demo.apps.nan.builders") {
		t.Fatalf("wrong address: %s", out)
	}
}

func TestAppsWrite(t *testing.T) {
	for _, tc := range []struct {
		command, action string
		write           appRequest
	}{
		{"apps restart 11", "restart", appRequest{"POST /api/apps/11/restart", "", 202, ""}},
		{"apps rm 11", "delete", appRequest{"DELETE /api/apps/11", "", 204, ""}},
		{"deploy 11", "redeploy", appRequest{"POST /api/apps/11/deploy", "", 202, ""}},
		{"apps env rm 11 MODE --scope build", "remove", appRequest{"DELETE /api/apps/11/env/MODE?scope=build", "", 204, ""}},
		{"apps env set 11 MODE --value-stdin", "set", appRequest{"PUT /api/apps/11/env?scope=runtime", `{"name":"MODE","value":"hidden-value"}`, 204, ""}},
	} {
		for _, flag := range []string{"--yes", "--dry-run", ""} {
			t.Run(tc.command+"/"+flag, func(t *testing.T) {
				requests := []appRequest{appGET("/api/apps/11", appFixture)}
				if tc.action == "redeploy" || strings.Contains(tc.command, "--scope build") {
					requests = append(requests, appGET("/api/spaces/7/apps", "["+appFixture+"]"))
				}
				if flag == "--yes" {
					requests = append(requests, tc.write)
				}
				appServer(t, requests...)
				swap(t, &writeStdin, io.Reader(strings.NewReader("hidden-value\n")))
				args := strings.Fields(tc.command + " --json " + flag)
				if flag == "" {
					code, msg, out := runCaptured(t, args...)
					if code == 0 || !strings.Contains(msg, "--yes") || out != "" {
						t.Fatalf("unconfirmed: %d %q %q", code, msg, out)
					}
					assertNoLeak(t, msg, "hidden-")
					return
				}
				out := appOutput(t, args...)
				assertOneJSONDocument(t, out)
				if tc.action == "delete" && (!strings.Contains(out, "variables") || !strings.Contains(out, "warning")) {
					t.Errorf("missing variable retention warning: %s", out)
				}
				if !strings.Contains(out, tc.action) || strings.Contains(out, `"dry_run": true`) != (flag == "--dry-run") {
					t.Errorf("wrong action: %s", out)
				}
			})
		}
	}
}

func TestAppsEnvSetFile(t *testing.T) {
	appServer(t, appGET("/api/apps/11", appFixture), appGET("/api/spaces/7/apps", "["+appFixture+"]"), appRequest{"PUT /api/apps/11/env?scope=build", `{"name":"PUBLIC_MODE","value":"example"}`, 204, ""})
	out := appOutput(t, "apps", "env", "set", "11", "PUBLIC_MODE", "--scope", "build", "--public", "--yes", "--value-file", writeValueFile(t, "example\r\n"))
	if !strings.Contains(out, "nan deploy 11") {
		t.Fatalf("no rebuild hint: %s", out)
	}
}

func TestAppsProtectLegacyPairs(t *testing.T) {
	const legacy = `{"id":12,"spaceId":7,"name":"web-build"}`
	for _, action := range []string{"deploy 11 --yes", "deploy 11 --dry-run", "apps env set 11 MODE --scope build --public --value-stdin --yes", "apps env rm 11 MODE --scope build --yes"} {
		t.Run(action, func(t *testing.T) {
			appServer(t, appGET("/api/apps/11", appFixture), appGET("/api/spaces/7/apps", "["+appFixture+","+legacy+"]"))
			swap(t, &writeStdin, io.Reader(strings.NewReader("hidden-value\n")))
			code, msg, out := runCaptured(t, strings.Fields(action+" --json")...)
			if code == 0 || !strings.Contains(msg, "legacy") || out != "" {
				t.Fatalf("exit %d: %s %s", code, msg, out)
			}
			assertNoLeak(t, msg, "hidden-")
		})
	}
	t.Run("create", func(t *testing.T) {
		appServer(t, appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "["+legacy+"]"))
		code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--repo", "example/web", "--yes")
		if code == 0 || !strings.Contains(msg, "legacy") || out != "" {
			t.Fatalf("exit %d: %q %q", code, msg, out)
		}
	})
	t.Run("remove runtime variable with warning", func(t *testing.T) {
		appServer(t, appGET("/api/apps/12", legacy), appRequest{"DELETE /api/apps/12/env/MODE?scope=runtime", "", 204, ""})
		if out := appOutput(t, "apps", "env", "rm", "12", "MODE", "--yes", "--json"); !strings.Contains(out, "warning") {
			t.Errorf("missing legacy warning: %s", out)
		}
	})
}

func TestAppsRefuseAmbiguousAndUnsafeTargets(t *testing.T) {
	for _, tc := range []struct {
		command  string
		requests []appRequest
	}{
		{"apps rm web --yes", []appRequest{appGET("/api/apps", "["+appFixture+`,{"id":12,"spaceId":8,"name":"web"}]`)}},
		{"apps rm 11 --space demo --yes", []appRequest{appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/apps/11", `{"id":11,"spaceId":8,"name":"web"}`)}},
		{"apps restart 11 --yes", []appRequest{appGET("/api/apps/11", `{"id":12,"spaceId":7,"name":"web"}`)}},
		{"apps rm web --yes", []appRequest{appGET("/api/apps", `[{"id":-1,"spaceId":7,"name":"web"}]`)}},
		{"apps restart missing --yes", []appRequest{appGET("/api/apps", "[]")}},
		{"apps env list 11 --scope invalid", nil},
		{"apps rm web --space --dry-run --space demo --yes", nil},
		{"deploy --space demo --repo --dry-run --repo example/web --yes", nil},
		{"apps env set 11 MODE --scope invalid --value-stdin --yes", nil},
		{"apps env set 11 MODE --yes", nil},
		{"apps env set 11 MODE --dry-run", []appRequest{appGET("/api/apps/11", strings.Replace(appFixture, "web", "web-build", 1))}},
		{"apps env set 11 MODE --yes --value-stdin", []appRequest{appGET("/api/apps/11", strings.Replace(appFixture, "web", "web-build", 1))}},
		{"apps env set 11 MODE --value-stdin --value-file path --yes", nil},
		{"apps unknown", nil},
		{"deploy --yes", nil},
		{"apps show ../web", nil},
		{"apps builds ../web", nil},
		{"apps logs ../web", nil},
		{"apps env list ../web", nil},
		{"apps env rm ../web MODE --yes", nil},
		{"deploy ../web --yes", nil},
		{"apps env set 11 MODE --scope build --value-stdin --yes", nil},
		{"apps env set 11 bad-name --value-stdin --yes", nil},
		{"apps env set 11 MODE hidden-argument --yes", nil},
		{"apps env rm 11 A/../B --yes", nil},
		{"apps rm ../11 --yes", nil},
		{"apps rm 0 --yes", nil},
		{"apps rm web --space= --yes", nil},
		{"apps logs web --build -1", nil},
		{"apps domains add web example.invalid", nil},
		{"deploy web --branch main --yes", nil},
	} {
		t.Run(tc.command, func(t *testing.T) {
			appServer(t, tc.requests...)
			swap(t, &writeStdin, io.Reader(strings.NewReader("hidden-value\n")))
			code, msg, out := runCaptured(t, strings.Fields(tc.command+" --json")...)
			if code == 0 || out != "" {
				t.Fatalf("exit %d: %q %q", code, msg, out)
			}
			assertNoLeak(t, msg, "hidden-")
		})
	}
}

func TestAppsNoSession(t *testing.T) {
	appServer(t)
	fakeHome(t, "")
	t.Setenv("NAN_TOKEN", testPAT)
	for _, command := range []string{"apps ls", "deploy --space demo --repo example/web --yes"} {
		code, msg, out := runCaptured(t, strings.Fields(command)...)
		if code == 0 || out != "" || !strings.Contains(msg, "nan auth login") {
			t.Fatalf("exit %d: %q %q", code, msg, out)
		}
	}
}

func TestAppsEnvRefusalDoesNotEchoValue(t *testing.T) {
	appServer(t, appGET("/api/apps/11", appFixture), appRequest{"PUT /api/apps/11/env?scope=runtime", `{"name":"MODE","value":"hidden-value"}`, 400, `{"error":"hidden-value"}`})
	swap(t, &writeStdin, io.Reader(strings.NewReader("hidden-value\n")))
	code, msg, out := runCaptured(t, "apps", "env", "set", "11", "MODE", "--value-stdin", "--yes", "--json")
	if code == 0 || out != "" {
		t.Fatalf("exit %d, stdout %q", code, out)
	}
	assertNoLeak(t, msg, "hidden-")
}

func TestAppsLogsEndpoints(t *testing.T) {
	for _, tc := range []struct {
		option, path string
	}{
		{"", "/api/apps/11/logs"},
		{"--build 38", "/api/apps/11/builds/38/logs"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			appServer(t, appGET("/api/apps/11", appFixture), appRequest{"GET " + tc.path, "", 404, `{"error":"hidden-error"}`})
			code, msg, out := runCaptured(t, strings.Fields("apps logs 11 --json "+tc.option)...)
			if code == 0 || out != "" {
				t.Fatalf("exit %d, stdout %q", code, out)
			}
			assertNoLeak(t, msg, "hidden-")
		})
	}
}

func TestDeployFromGitHub(t *testing.T) {
	const custom = " --name api --branch feature/a --context service --dockerfile Serverfile --port 8080 --auto-deploy --cpu 250m --memory 512Mi --storage 1Gi --worker"
	for _, tc := range []struct {
		flags, request string
	}{
		{"", `{"spaceId":7,"name":"web","repoFullName":"example/web","branch":"main","dockerfilePath":"Dockerfile","buildContext":".","installationId":8,"containerPort":3000,"replicas":1,"autoDeploy":false,"persistent":false,"exposed":true}`},
		{custom, `{"spaceId":7,"name":"api","repoFullName":"example/web","branch":"feature/a","dockerfilePath":"Serverfile","buildContext":"service","installationId":8,"containerPort":8080,"replicas":1,"autoDeploy":true,"persistent":true,"persistSize":"1Gi","exposed":false,"cpu":"250m","memory":"512Mi"}`},
	} {
		for _, flag := range []string{"--dry-run", "--yes", ""} {
			t.Run(tc.flags+"/"+flag, func(t *testing.T) {
				expected := []appRequest{appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]")}
				ref := "main"
				if tc.flags != "" {
					ref = "feature%2Fa"
					expected = append(expected,
						appGET("/api/github/installations/8/repos", `[{"full_name":"example/web"}]`),
						appGET("/api/github/installations/8/repos/example/web/refs", `[{"type":"branch","name":"feature/a"}]`))
				}
				expected = append(expected, appGET("/api/github/installations/8/repos/example/web/dockerfiles?ref="+ref, `["Dockerfile"]`))
				if flag == "--yes" {
					created := `{"id":11,"name":"web","status":"pending","spaceId":7,"exposed":true,"ownerEmail":"hidden-owner"}`
					if tc.flags != "" {
						created = strings.Replace(created, "web", "api", 1)
						created = strings.Replace(created, `"exposed":true`, `"exposed":false`, 1)
					}
					expected = append(expected, appRequest{"POST /api/apps", tc.request, 201, created})
				}
				appServer(t, expected...)
				args := strings.Fields("deploy --space demo --repo example/web --json " + flag + tc.flags)
				if flag == "" {
					if code, msg, out := runCaptured(t, args...); code == 0 || out != "" || !strings.Contains(msg, "--yes") {
						t.Fatalf("unconfirmed: %d %q %q", code, msg, out)
					}
					return
				}
				out := appOutput(t, args...)
				assertOneJSONDocument(t, out)
				if flag == "--dry-run" && (!strings.Contains(out, `"dry_run": true`) || !strings.Contains(out, "example/web") || !strings.Contains(out, "variables")) {
					t.Errorf("incomplete preview: %s", out)
				}
				if flag == "--yes" && !strings.Contains(out, "pending") {
					t.Errorf("no state: %s", out)
				}
			})
		}
	}
}

func TestDeployAutoNeedsExactBranchAndRepository(t *testing.T) {
	const root = "/api/github/installations/8/repos"
	for _, checks := range [][]appRequest{
		{appGET(root, `[{"full_name":"Example/web"}]`)},
		{appGET(root, `[{"full_name":"example/web"}]`), appGET(root+"/example/web/refs", `[{"type":"tag","name":"main"},{"type":"branch","name":"Main"}]`)},
	} {
		t.Run("refused", func(t *testing.T) {
			steps := []appRequest{appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]")}
			appServer(t, append(steps, checks...)...)
			code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--repo", "example/web", "--auto-deploy", "--yes", "--json")
			if code == 0 || !strings.Contains(msg, "--auto-deploy") || out != "" {
				t.Fatalf("exit %d: %s, %s", code, msg, out)
			}
		})
	}
}

func TestDeployWorkerNeedsConfirmedVisibility(t *testing.T) {
	const body = `{"spaceId":7,"name":"web","repoFullName":"example/web","branch":"main","dockerfilePath":"Dockerfile","buildContext":".","installationId":8,"containerPort":3000,"replicas":1,"autoDeploy":false,"persistent":false,"exposed":false}`
	for _, reply := range []string{appFixture, strings.Replace(appFixture, `"exposed":true,`, "", 1)} {
		t.Run("refused", func(t *testing.T) {
			appServer(t, appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]"),
				appGET("/api/github/installations/8/repos/example/web/dockerfiles?ref=main", `["Dockerfile"]`), appRequest{"POST /api/apps", body, 201, reply})
			code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--repo", "example/web", "--worker", "--yes", "--json")
			if code == 0 || !strings.Contains(msg, "visibility") || !strings.Contains(msg, "nan apps ls") || out != "" {
				t.Fatalf("exit %d: %s, %s", code, msg, out)
			}
		})
	}
}

func TestDeployReadsGitOriginLocally(t *testing.T) {
	repo := t.TempDir()
	t.Chdir(repo)
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_COMMON_DIR", filepath.Join(repo, ".git"))
	t.Setenv("GIT_WORK_TREE", repo)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(repo, "empty"))
	git := func(args ...string) {
		t.Helper()
		if err := exec.CommandContext(t.Context(), "git", args...).Run(); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-b", "feature/worker")
	git("remote", "add", "origin", "git@github.com:example/web.git")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--allow-empty", "-m", "fixture")
	// A tag with the same name must not change the selected branch.
	git("update-ref", "refs/tags/feature/worker", "HEAD")
	appServer(t, appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]"), appGET("/api/github/installations/8/repos/example/web/dockerfiles?ref=feature%2Fworker", `["Dockerfile"]`))
	out := appOutput(t, "deploy", "--space", "demo", "--dry-run", "--json")
	if !strings.Contains(out, "feature/worker") || !strings.Contains(out, "example/web") {
		t.Fatalf("wrong source: %s", out)
	}
	git("checkout", "--detach", "HEAD")
	code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--yes")
	if code == 0 || !strings.Contains(msg, "--branch") || out != "" {
		t.Fatalf("detached HEAD: %d %q %q", code, msg, out)
	}
	git("remote", "set-url", "origin", "https://hidden-user@github.com/example/web.git")
	code, msg, out = runCaptured(t, "deploy", "--space", "demo", "--branch", "main", "--yes")
	if code == 0 || !strings.Contains(msg, "--repo") || out != "" {
		t.Fatalf("invalid origin: %d %q %q", code, msg, out)
	}
	assertNoLeak(t, msg, "hidden-")
}

func TestDeployRejectsUnsafeInput(t *testing.T) {
	for _, flags := range []string{"--repo https://hidden-user@github.com/example/web", "--repo example/..", "--repo ../web", "--branch ../main", "--installation-id 0", "--branch foo.lock", "--name -invalid", "--name job-build", "--name=", "--dockerfile ../Dockerfile", "--context /", "--port 65536", "--replicas 4", "--storage 0Gi", "--cpu 1Ki", "--memory 100m", "--branch --yes"} {
		t.Run(flags, func(t *testing.T) {
			appServer(t)
			code, msg, out := runCaptured(t, strings.Fields("deploy --space demo --repo example/web --yes "+flags)...)
			if code == 0 || out != "" {
				t.Fatalf("exit %d: %q %q", code, msg, out)
			}
			assertNoLeak(t, msg, "hidden-")
		})
	}
}

func TestDeployNeedsActiveSpaceAndMatchingInstallation(t *testing.T) {
	space := appGET("/api/spaces", "["+appSpaceFixture+"]")
	for _, requests := range [][]appRequest{
		{appGET("/api/spaces", `[{"id":7,"slug":"demo","status":"suspended","tier":"basic"}]`)},
		{appGET("/api/spaces", "[]")},
		{space, {"GET /api/github/installations", "", 403, ""}},
		{space, appGET("/api/github/installations", appInstalls), {"GET /api/spaces/7/apps", "", 403, ""}},
		{space, appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]"), {"GET /api/github/installations/8/repos/example/web/dockerfiles?ref=main", "", 404, ""}},
		{space, appGET("/api/github/installations", "[]")},
		{space, appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "["+appFixture+"]")},
		{space, appGET("/api/github/installations", appInstalls), appGET("/api/spaces/7/apps", "[]"), appGET("/api/github/installations/8/repos/example/web/dockerfiles?ref=main", "[]")},
		{space, appGET("/api/github/installations", `[{"installation_id":9,"account_login":"other"}]`)},
		{space, appGET("/api/github/installations", `[{"installation_id":8,"account_login":"example"},{"installation_id":9,"account_login":"example"}]`)},
	} {
		t.Run("refused", func(t *testing.T) {
			appServer(t, requests...)
			code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--repo", "example/web", "--yes")
			if code == 0 || msg == "" || out != "" {
				t.Fatalf("exit %d: %q %q", code, msg, out)
			}
		})
	}
}

func TestAppsMalformedOrRefusedReplies(t *testing.T) {
	detail := appGET("/api/apps/11", appFixture)
	for _, tc := range []struct {
		command  string
		requests []appRequest
	}{
		{"apps show 11", []appRequest{detail, appGET("/api/spaces/7", `{"id":7,"slug":"demo","namespace":"space-untrusted.invalid/demo"}`)}},
		{"apps show 11", []appRequest{detail, appGET("/api/spaces/7", `{"id":8,"slug":"demo","namespace":"space-builder-demo"}`)}},
		{"apps show 11", []appRequest{detail, {"GET /api/spaces/7", "", 404, `{"error":"hidden-source"}`}}},
		{"apps builds 11", []appRequest{detail, appGET("/api/apps/11/builds", `[{"id":42,"appId":12}]`)}},
		{"apps builds 11", []appRequest{detail, {"GET /api/apps/11/builds", "", 403, "hidden-source"}}},
		{"apps ls", []appRequest{appGET("/api/apps", "null")}},
		{"apps restart web --yes", []appRequest{appGET("/api/apps", "["+appFixture+`,{"id":11,"name":"jobs","spaceId":8}]`)}},
		{"apps restart 11 --yes", []appRequest{detail, {"POST /api/apps/11/restart", "", 409, `{"error":"space_not_active"}`}}},
		{"apps rm 11 --yes", []appRequest{{"GET /api/apps/11", "", 404, "hidden-source"}}},
		{"apps env list 11", []appRequest{detail, appGET("/api/apps/11/env?scope=runtime", `[{"name":"BAD\nNAME","value":"hidden-value"}]`)}},
		{"apps env list 11", []appRequest{detail, {"GET /api/apps/11/env?scope=runtime", "", 500, "hidden-source"}}},
		{"apps ls --space missing", []appRequest{appGET("/api/spaces", "[]")}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			appServer(t, tc.requests...)
			code, msg, out := runCaptured(t, strings.Fields(tc.command+" --json")...)
			if code == 0 || out != "" {
				t.Fatalf("exit %d: %q %q", code, msg, out)
			}
			assertNoLeak(t, msg, "hidden-", "untrusted.invalid")
		})
	}
}

func TestAppsTargetedPreview(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{"apps rm web --space demo --dry-run --json", `"deletes_persistent_data": true`},
		{"apps rm web --space 7 --dry-run", "permanently remove"},
		{"apps rm web --space 7 --dry-run", "variables"},
		{"deploy web --space 7 --dry-run --json", `"repoFullName": "example/web"`},
		{"apps env set web MODE --space demo --dry-run", "overwrites"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			req := []appRequest{appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/spaces/7/apps", "["+appFixture+"]")}
			if strings.HasPrefix(tc.command, "deploy ") {
				req = append(req, appGET("/api/spaces/7/apps", "["+appFixture+"]"))
			}
			appServer(t, req...)
			out := appOutput(t, strings.Fields(tc.command)...)
			if !strings.Contains(out, tc.want) {
				t.Fatalf("missing preview: %q", out)
			}
		})
	}
}

func TestAppsEnvRejectsBadValues(t *testing.T) {
	for _, value := range []string{"", "hidden-value\x00other", strings.Repeat("x", maxSecretValue+1)} {
		t.Run("bad input", func(t *testing.T) {
			appServer(t, appGET("/api/apps/11", appFixture))
			swap(t, &writeStdin, io.Reader(strings.NewReader(value)))
			code, msg, out := runCaptured(t, "apps", "env", "set", "11", "MODE", "--value-stdin", "--yes")
			if code == 0 || out != "" {
				t.Fatalf("exit %d: %q %q", code, msg, out)
			}
			assertNoLeak(t, msg, "hidden-")
		})
	}
}

func TestAppsHumanOutput(t *testing.T) {
	for _, tc := range []struct {
		command, want string
		extra         appRequest
	}{
		{"apps env list 11", "ALPHA\nBETA", appGET("/api/apps/11/env?scope=runtime", `[{"name":"BETA","value":"hidden-value"},{"name":"ALPHA","value":"hidden-value"}]`)},
		{"apps builds 11", "No builds", appGET("/api/apps/11/builds", "[]")},
		{"apps env list 11", "No runtime variables", appGET("/api/apps/11/env?scope=runtime", "[]")},
		{"apps env rm 11 MODE --yes", "nan apps restart 11", appRequest{"DELETE /api/apps/11/env/MODE?scope=runtime", "", 204, ""}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			appServer(t, appGET("/api/apps/11", appFixture), tc.extra)
			if out := appOutput(t, strings.Fields(tc.command)...); !strings.Contains(out, tc.want) {
				t.Fatalf("wrong output: %q", out)
			}
		})
	}
}

func TestDeployPublicPreviewAndOutcome(t *testing.T) {
	const body = `{"spaceId":7,"name":"web","repoFullName":"example/web","branch":"main","dockerfilePath":"Dockerfile","buildContext":".","installationId":8,"containerPort":3000,"replicas":1,"autoDeploy":false,"persistent":true,"persistSize":"1Gi","exposed":true,"cpu":"250m","memory":"512Mi"}`
	for _, tc := range []struct {
		flag   string
		status int
		reply  string
		want   []string
	}{
		{"--dry-run", 0, "", []string{"public app", "example/web", "250m", "512Mi", "1Gi", "variables"}},
		{"--yes", 201, `{"id":11,"spaceId":7,"name":"web","status":"pending","exposed":false}`, nil},
		{"--yes", 201, appFixture, []string{"Created web", "nan apps builds 11", "nan apps show 11"}},
		{"--yes", 201, `{"id":11,"spaceId":8,"name":"web","status":"pending"}`, nil},
		{"--yes", 500, `{"error":"hidden-error"}`, nil},
	} {
		t.Run(tc.flag, func(t *testing.T) {
			requests := []appRequest{appGET("/api/spaces", "["+appSpaceFixture+"]"), appGET("/api/github/installations", `[{"installation_id":8,"account_login":"example"},{"installation_id":9,"account_login":"Example"}]`), appGET("/api/spaces/7/apps", "[]"), appGET("/api/github/installations/8/repos/example/web/dockerfiles?ref=main", `["Dockerfile"]`)}
			if tc.status != 0 {
				requests = append(requests, appRequest{"POST /api/apps", body, tc.status, tc.reply})
			}
			appServer(t, requests...)
			code, msg, out := runCaptured(t, "deploy", "--space", "demo", "--repo", "example/web", "--installation-id", "8", "--storage", "1Gi", "--cpu", "250m", "--memory", "512Mi", tc.flag)
			if tc.want == nil {
				if code == 0 || out != "" || !strings.Contains(msg, "nan apps ls") {
					t.Fatalf("missing recovery advice: %d %q %q", code, msg, out)
				}
				assertNoLeak(t, msg, "hidden-")
				return
			}
			if code != 0 {
				t.Fatalf("exit %d: %s", code, msg)
			}
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Errorf("missing %s: %q", want, out)
				}
			}
		})
	}
}

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
	"github.com/helmcode/nan-cli/internal/session"
)

const (
	demoSpace    = `{"id":42,"slug":"demo","tier":"basic","status":"active","inferenceDiscountAttached":true,"allowPersistence":true,"createdAt":"2026-02-01T10:00:00Z","ownerEmail":"hidden-sentinel","namespace":"hidden-sentinel","stripeSubId":"hidden-sentinel"}`
	demoTier     = `{"id":"medium","displayName":"Medium","cpuLimit":"4","memoryLimit":"8Gi","storage":"40Gi","maxPods":10,"maxIngresses":5,"prettyPrice":"€12/mo","purchasable":true,"extra":"hidden-sentinel"}`
	demoQuota    = `{"cpuUsed":"500m","cpuHard":"2","memoryUsed":"1Gi","memoryHard":"4Gi","storageUsed":"4Gi","storageHard":"20Gi","podsUsed":2,"podsHard":5,"pvcsUsed":1,"pvcsHard":5,"appsLive":1,"percentMaxOf":40,"extra":"hidden-sentinel"}`
	demoCheckout = `{"spaceId":43,"checkoutUrl":"https://checkout.stripe.com/c/pay/cs_test_example#fragment","extra":"hidden-sentinel"}`
)

type spaceExchange struct {
	request, body string
	status        int
	answer        string
}

var (
	spaceList    = spaceExchange{"GET /api/spaces", "", 200, "[" + demoSpace + "]"}
	spaceCatalog = spaceExchange{"GET /api/spaces/catalog", "", 200, "[" + demoTier + "]"}
)

func runSpaces(t *testing.T, token, input string, want ...spaceExchange) (string, error) {
	t.Helper()
	t.Setenv("NAN_TOKEN", "nan_pat_unused")
	swap(t, &writeStdinTTY, func() bool { return false })
	var count atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(count.Add(1)) - 1
		got := r.Method + " " + r.URL.RequestURI()
		if i >= len(want) || want[i].request != got {
			t.Errorf("unexpected request %d: %s", i, got)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("Authorization") != "Bearer session" || r.Header.Get("Cookie") != "" {
			t.Error("Spaces must use the signed-in session only")
		}
		step := want[i]
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if step.body == "" {
			if len(b) != 0 {
				t.Errorf("unexpected body %s", b)
			}
		} else {
			var left, right any
			if json.Unmarshal(b, &left) != nil || json.Unmarshal([]byte(step.body), &right) != nil || !reflect.DeepEqual(left, right) || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("got body %s, want %s", b, step.body)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(step.status)
		if step.answer != "" {
			_, _ = io.WriteString(w, step.answer)
		}
	}))
	defer srv.Close()
	var stdout, stderr bytes.Buffer
	a := &app{client: api.New(token, api.WithBaseURL(srv.URL)), session: &session.Session{Token: token, APIKey: "unused"}, p: &Printer{out: &stdout, errOut: &stderr, width: 100}}
	cmd := newSpacesCmd(func() *app { return a })
	cmd.PersistentFlags().BoolVar(&a.p.asJSON, "json", false, "")
	cmd.SetArgs(strings.Fields(input))
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	err := cmd.ExecuteContext(t.Context())
	if int(count.Load()) != len(want) {
		t.Errorf("%s made %d requests, want %d, error %v", input, count.Load(), len(want), err)
	}
	out := stdout.String()
	if strings.Contains(out+stderr.String()+fmt.Sprint(err), "hidden-sentinel") {
		t.Fatal("private or unexpected data in output")
	}
	if strings.Contains(input, "--json") && err == nil && !json.Valid(stdout.Bytes()) {
		t.Errorf("%s returned invalid JSON: %s", input, out)
	}
	if err != nil && out != "" {
		t.Errorf("%s wrote stdout on error: %s", input, out)
	}
	return out, err
}

func TestSpacesCommands(t *testing.T) {
	for _, tc := range []struct {
		args       string
		requests   []spaceExchange
		text, json []string
	}{
		{"ls", []spaceExchange{spaceList}, []string{"demo", "basic", "42", "active"}, []string{`"id": 42`, `"slug": "demo"`}},
		{"list", []spaceExchange{{"GET /api/spaces", "", 200, "[]"}}, []string{"nan spaces create"}, []string{"[]"}},
		{"catalog", []spaceExchange{spaceCatalog}, []string{"medium", "€12/mo", "8Gi", "40Gi"}, []string{`"maxIngresses": 5`, `"purchasable": true`}},
		{"show demo", []spaceExchange{spaceList, {"GET /api/spaces/42", "", 200, demoSpace}}, []string{"demo", "42", "basic", "active", "2026-02-01", "discount"}, []string{`"inferenceDiscountAttached": true`}},
		{"usage 42", []spaceExchange{spaceList, {"GET /api/spaces/42/usage", "", 200, demoQuota}}, []string{"demo", "500m", "4Gi", "20Gi", "40%"}, []string{`"pvcsUsed": 1`, `"appsLive": 1`}},
		{"create demo --free --yes", []spaceExchange{{"POST /api/spaces/free", `{"slug":"demo"}`, 201, demoSpace}}, []string{"demo", "active", "basic"}, []string{`"id": 42`}},
		{"create next --tier medium --yes", []spaceExchange{spaceList, spaceCatalog, {"POST /api/spaces/checkout", `{"slug":"next","tier":"medium"}`, 200, demoCheckout}}, []string{"€12/mo", "checkout.stripe.com", "private", "payment"}, []string{`"spaceId": 43`, `"checkoutUrl": "https://checkout.stripe.com/c/pay/cs_test_example#fragment"`}},
		{"resize demo --tier medium --yes", []spaceExchange{spaceList, spaceCatalog, {"PATCH /api/spaces/42/tier", `{"tier":"medium"}`, 204, ""}}, []string{"demo", "medium", "€12/mo"}, []string{`"id": 42`, `"tier": "medium"`}},
		{"rm 42 --yes", []spaceExchange{spaceList, {"DELETE /api/spaces/42", "", 204, ""}}, []string{"demo", "Deleted"}, []string{`"id": 42`, `"deleted": true`}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			out, err := runSpaces(t, "session", tc.args, tc.requests...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.args, out, tc.text...)
			out, err = runSpaces(t, "session", tc.args+" --json", tc.requests...)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tc.args, out, tc.json...)
		})
	}
}

func TestSpacesPreviewAndConsent(t *testing.T) {
	for _, tc := range []struct {
		args     string
		requests []spaceExchange
		impact   []string
	}{
		{"create demo --free", nil, []string{"demo", "Basic", "eligible"}},
		{"create next --tier medium", []spaceExchange{spaceList, spaceCatalog}, []string{"next", "medium", "€12/mo", "checkout"}},
		{"resize demo --tier medium", []spaceExchange{spaceList, spaceCatalog}, []string{"demo", "medium", "basic", "€12/mo", "prorat", "immediate", "discount"}},
		{"rm 42", []spaceExchange{spaceList}, []string{"demo", "42", "immediate", "data", "refund"}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			for _, suffix := range []string{" --dry-run", " --dry-run --yes --json"} {
				out, err := runSpaces(t, "session", tc.args+suffix, tc.requests...)
				if err != nil {
					t.Fatal(err)
				}
				wantAll(t, tc.args, out, tc.impact...)
				if strings.Contains(suffix, "--json") {
					wantAll(t, tc.args, out, `"dry_run": true`)
				}
			}
			for _, suffix := range []string{"", " --json"} {
				_, err := runSpaces(t, "session", tc.args+suffix, tc.requests...)
				if err == nil || !strings.Contains(err.Error(), "--yes") {
					t.Fatalf("expected consent request, got %v", err)
				}
			}
		})
	}
}

func TestSpacesNoUnsafeRequests(t *testing.T) {
	for _, args := range []string{
		"create demo- --free --yes", "create next --tier --dry-run --tier medium --yes", "resize demo --tier --dry-run --tier medium --yes --json",
		"create missing", "create demo --tier=", "create demo --free --tier basic", "create demo --free --tier=", "create demo --tier --dry-run --yes",
		"create Demo --free", "create abcdefghijklmnopqrstu --free", "create 123 --tier basic",
		"create bad_slug --free", "create a --tier pro", "create a --tier --json",
		"create ../foo --free", "create --free", "resize demo", "resize demo --tier huge",
		"rm", "delete demo", "rm demo extra", "ls unexpected", "catalog foo",
	} {
		t.Run(args, func(t *testing.T) {
			if _, err := runSpaces(t, "session", args); err == nil {
				t.Error("expected a usage error")
			}
		})
	}
	for _, args := range []string{"ls", "catalog", "usage demo", "show demo", "create demo --free --yes", "create demo --tier medium --yes", "resize demo --tier medium --yes", "rm demo --yes"} {
		if _, err := runSpaces(t, "", args); err == nil || !strings.Contains(err.Error(), "auth login") {
			t.Errorf("%s without a session: %v", args, err)
		}
	}
}

func TestSpacesRefusals(t *testing.T) {
	canceled := spaceList
	canceled.answer = strings.ReplaceAll(canceled.answer, "active", "canceled")
	inactive := spaceCatalog
	inactive.answer = strings.ReplaceAll(inactive.answer, "true", "false")
	badPrice := spaceCatalog
	badPrice.answer = strings.ReplaceAll(badPrice.answer, "€12/mo", `\u001b[0m€12/mo`)
	for _, tc := range []struct {
		args     string
		requests []spaceExchange
	}{
		{"create demo --tier medium", []spaceExchange{spaceList}},
		{"create demo --tier medium", []spaceExchange{canceled}},
		{"create next --tier medium", []spaceExchange{spaceList, inactive}},
		{"create next --tier basic", []spaceExchange{spaceList, spaceCatalog}},
		{"resize demo --tier medium", []spaceExchange{canceled}},
		{"resize demo --tier basic", []spaceExchange{spaceList}},
		{"resize demo --tier medium", []spaceExchange{spaceList, badPrice}},
		{"resize demo --tier medium", []spaceExchange{spaceList, inactive}},
		{"resize demo --tier medium", []spaceExchange{spaceList, spaceCatalog, {"PATCH /api/spaces/42/tier", `{"tier":"medium"}`, 409, `{"error":"size_change_in_progress"}`}}},
		{"resize demo --tier medium", []spaceExchange{spaceList, spaceCatalog, {"PATCH /api/spaces/42/tier", `{"tier":"medium"}`, 500, `{"error":"hidden-sentinel"}`}}},
		{"create demo --free", []spaceExchange{{"POST /api/spaces/free", `{"slug":"demo"}`, 409, `{"error":"free Basic already claimed"}`}}},
		{"create demo --free", []spaceExchange{{"POST /api/spaces/free", `{"slug":"demo"}`, 201, "{}"}}},
		{"create demo --free", []spaceExchange{{"POST /api/spaces/free", `{"slug":"demo"}`, 201, strings.ReplaceAll(demoSpace, "demo", "other")}}},
		{"show demo", []spaceExchange{spaceList, {"GET /api/spaces/42", "", 200, strings.ReplaceAll(demoSpace, "42", "43")}}},
		{"usage demo", []spaceExchange{spaceList, {"GET /api/spaces/42/usage", "", 200, "{}"}}},
		{"rm demo", []spaceExchange{spaceList, {"DELETE /api/spaces/42", "", 200, "{}"}}},
		{"resize demo --tier medium", []spaceExchange{spaceList, spaceCatalog, {"PATCH /api/spaces/42/tier", `{"tier":"medium"}`, 202, ""}}},
		{"rm demo", []spaceExchange{spaceList, {"DELETE /api/spaces/42", "", 403, `{"error":"forbidden"}`}}},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := tc.args
			if !strings.HasPrefix(args, "show ") && !strings.HasPrefix(args, "usage ") {
				args += " --yes"
			}
			if _, err := runSpaces(t, "session", args+" --json", tc.requests...); err == nil {
				t.Error("expected refusal")
			}
		})
	}
}

func TestSpacesPendingCheckout(t *testing.T) {
	pending := spaceList
	pending.answer = strings.ReplaceAll(pending.answer, "active", "pending")
	if _, err := runSpaces(t, "session", "create demo --tier basic --yes", pending); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Errorf("pending: %v", err)
	}
}

func TestSpacesReactivation(t *testing.T) {
	canceled := spaceList
	canceled.answer = strings.NewReplacer("active", "canceled", "basic", "medium").Replace(canceled.answer)
	args := "create demo --tier medium"
	out, err := runSpaces(t, "session", args+" --dry-run", canceled, spaceCatalog)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, args, out, "reactivate", "demo", "42")
	step := spaceExchange{"POST /api/spaces/checkout", `{"tier":"medium","slug":"demo"}`, 200, demoCheckout}
	if _, err = runSpaces(t, "session", args+" --yes --json", canceled, spaceCatalog, step); err == nil {
		t.Fatal("returned a link for a different Space")
	}
	step.answer = strings.ReplaceAll(step.answer, "43", "42")
	if _, err = runSpaces(t, "session", args+" --yes --json", canceled, spaceCatalog, step); err != nil {
		t.Fatal(err)
	}
}

func TestSpacesRejectUntrustedCheckout(t *testing.T) {
	for _, link := range []string{
		"http://checkout.stripe.com/c/pay/cs_hidden_sentinel?hidden-sentinel",
		"https://checkout.stripe.com.attacker.invalid/c/pay/cs_hidden_sentinel?hidden-sentinel",
		"https://hidden-sentinel@checkout.stripe.com/c/pay/cs_example",
		"https://checkout.stripe.com@evil.invalid/c/pay/cs_hidden_sentinel?hidden-sentinel",
		"https://checkout.stripe.com:8123/c/pay/cs_hidden_sentinel?hidden-sentinel",
		"https://checkout.stripe.com/c/pay/cs_hidden_sentinel?hidden-sentinel\nhttps://evil.invalid/",
		"https://checkout.stripe.com/c/pay/cs_hidden_sentinel?hidden-sentinel#\u202e",
		"https://checkout.stripe.com/c/pay/cs_hidden_sentinel?hidden-sentinel evil.invalid/",
		"https://checkout.stripe.com/c/pay/cs_hidden_sentinel?hidden-sentinel\\evil",
		"https://checkout.stripe.com/other/hidden-sentinel",
		"",
	} {
		b, err := json.Marshal(map[string]any{"spaceId": 43, "checkoutUrl": link})
		if err != nil {
			t.Fatal(err)
		}
		step := spaceExchange{"POST /api/spaces/checkout", `{"slug":"next","tier":"medium"}`, 200, string(b)}
		if _, err := runSpaces(t, "session", "create next --tier medium --yes --json", spaceList, spaceCatalog, step); err == nil {
			t.Errorf("accepted %q", link)
		}
	}
}

func TestSpacesReadsFailClosed(t *testing.T) {
	for _, args := range []string{"ls", "show demo", "usage demo", "create next --tier medium --yes", "resize demo --tier medium --yes", "rm demo --yes"} {
		_, err := runSpaces(t, "session", args, spaceExchange{"GET /api/spaces", "", 401, `{"error":"hidden-sentinel"}`})
		if err == nil || !strings.Contains(err.Error(), "auth login") {
			t.Errorf("%s: %v", args, err)
		}
	}
	for _, tc := range []struct {
		args     string
		requests []spaceExchange
	}{
		{"catalog", []spaceExchange{{"GET /api/spaces/catalog", "", 500, "hidden-sentinel"}}},
		{"catalog", []spaceExchange{{"GET /api/spaces/catalog", "", 200, "null"}}},
		{"show 42", []spaceExchange{spaceList, {"GET /api/spaces/42", "", 404, "hidden-sentinel"}}},
		{"usage demo", []spaceExchange{spaceList, {"GET /api/spaces/42/usage", "", 503, "hidden-sentinel"}}},
		{"create next --tier medium --yes", []spaceExchange{spaceList, spaceCatalog, {"POST /api/spaces/checkout", `{"slug":"next","tier":"medium"}`, 502, "hidden-sentinel"}}},
		{"resize demo --tier medium --yes", []spaceExchange{spaceList, {"GET /api/spaces/catalog", "", 200, "[" + demoTier + "," + demoTier + "]"}}},
	} {
		if _, err := runSpaces(t, "session", tc.args, tc.requests...); err == nil {
			t.Errorf("%s should fail", tc.args)
		}
	}
}

func TestSpacesTerminalSafety(t *testing.T) {
	tier := spaceCatalog
	tier.answer = strings.NewReplacer("true", "false", "8Gi", `8Gi\u001b[31m\n\u202e`).Replace(tier.answer)
	out, err := runSpaces(t, "session", "catalog", tier)
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "catalog", out, "unavailable", "8Gi")
	if strings.Contains(out, "\x1b[31m") || strings.Contains(out, "\u202e") {
		t.Error("unexpected control sequence")
	}
	detail := strings.Replace(demoSpace, `"status":"active"`, `"status":"canceled","cancelAtPeriodEnd":true,"graceUntil":"2026-03-01T10:00:00Z"`, 1)
	out, err = runSpaces(t, "session", "show demo", spaceList, spaceExchange{"GET /api/spaces/42", "", 200, detail})
	if err != nil {
		t.Fatal(err)
	}
	wantAll(t, "show demo", out, "canceled", "Grace until", "2026-03-01")
}

func TestSpacesHelp(t *testing.T) {
	home := fakeHome(t, "")
	before := snapshot(t, home)
	for _, tc := range []struct {
		args  string
		hints []string
	}{
		{"spaces", []string{"nan auth login", "NAN_TOKEN", "--dry-run", "--yes", "--json"}},
		{"spaces create --help", []string{"--free", "--tier basic", "paid", "private", "payment"}},
		{"spaces resize --help", []string{"prorated", "discount", "usage"}},
		{"spaces rm --help", []string{"immediately", "refund", "Billing"}},
	} {
		code, out := execute(t, strings.Fields(tc.args)...)
		if code != 0 {
			t.Fatalf("%s: %s", tc.args, out)
		}
		wantAll(t, tc.args, out, tc.hints...)
	}
	if code, _ := execute(t, "spaces", "delete", "demo"); code == 0 {
		t.Fatal("unknown subcommand succeeded")
	}
	assertUntouched(t, before, home)
}

func TestSpacesPaidBasicAndLarge(t *testing.T) {
	for _, tier := range []string{"basic", "large"} {
		t.Run(tier, func(t *testing.T) {
			offer := spaceCatalog
			offer.answer = strings.ReplaceAll(offer.answer, "medium", tier)
			step := spaceExchange{"POST /api/spaces/checkout", fmt.Sprintf(`{"slug":"next","tier":%q}`, tier), 200, demoCheckout}
			out, err := runSpaces(t, "session", "create next --tier "+tier+" --yes --json", spaceList, offer, step)
			if err != nil {
				t.Fatal(err)
			}
			wantAll(t, tier, out, "checkoutUrl", "spaceId")
		})
	}
}

func TestSpacesCannotQuoteUnreadablePrices(t *testing.T) {
	for _, price := range []string{"", `\u001b[0m€12/mo`, "free", "€0/mo"} {
		offer := spaceCatalog
		offer.answer = strings.ReplaceAll(offer.answer, "€12/mo", price)
		out, err := runSpaces(t, "session", "catalog", offer)
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, "catalog", out, "unavailable")
		out, err = runSpaces(t, "session", "catalog --json", offer)
		if err != nil {
			t.Fatal(err)
		}
		wantAll(t, "catalog --json", out, `"purchasable": false`, `"prettyPrice": ""`)
		if _, err := runSpaces(t, "session", "create next --tier medium --yes", spaceList, offer); err == nil {
			t.Fatal("unreadable price accepted")
		}
	}
}

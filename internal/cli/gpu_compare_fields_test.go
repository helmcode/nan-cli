package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func cmpFieldCase(t *testing.T, rules string) compareCase {
	t.Helper()
	rows, err := compareRead([]byte(`{"id":"a","messages":[{"role":"user","content":"q"}],` + rules + `}`))
	if err != nil {
		t.Fatal(err)
	}
	return rows[0]
}

func TestGPUCompareFieldStrictAlways(t *testing.T) {
	c := cmpFieldCase(t, `"fields":{"ok":true},"aliases":{"ok":"alternative"}`)
	for _, text := range []string{"null", "[]", "```json\n{}\n```", `{"alternative":true}`, `{"ok":true}`} {
		primary := c.score(text)
		got := c.scoreWithDiagnostics(text, false)
		d := got.FieldDiagnostics
		got.FieldDiagnostics = nil
		if !reflect.DeepEqual(got, primary) || d == nil || d.Fenced || d.AliasFound != 0 || d.ValidObject != (text[0] == '{') {
			t.Fatalf("invalid strict reporting %+v", d)
		}
		if d.StrictMatch != (text == `{"ok":true}`) {
			t.Fatal("diagnostics affected scoring")
		}
	}
}

func TestGPUCompareFieldDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		name, rules, answer string
		want                compareFieldDiagnostics
		pass                bool
	}{
		{
			name: "strict exact object", rules: `"fields":{"ok":true,"n":2}`, answer: `{"ok":true,"n":2}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExactSchema: true, StrictMatch: true, ExpectedFields: 2, Correct: 2}, pass: true,
		},
		{
			name: "extra key stays a subset pass", rules: `"fields":{"ok":true,"n":2}`, answer: `{"ok":true,"n":2,"x":1}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 2, Correct: 2, Extra: 1}, pass: true,
		},
		{
			name: "missing key", rules: `"fields":{"ok":true,"n":2}`, answer: `{"ok":true}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 2, Correct: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "wrong value", rules: `"fields":{"n":2}`, answer: `{"n":3}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExactSchema: true, ExpectedFields: 1, Wrong: 1}, pass: false,
		},
		{
			name: "expected null got non-null", rules: `"fields":{"n":null}`, answer: `{"n":1}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExactSchema: true, ExpectedFields: 1, FalseAttribution: 1}, pass: false,
		},
		{
			name: "predicted null where non-null expected", rules: `"fields":{"n":2}`, answer: `{"n":null}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExactSchema: true, ExpectedFields: 1, NullPredictions: 1, Omissions: 1}, pass: false,
		},
		{
			name: "null matches null", rules: `"fields":{"n":null}`, answer: `{"n":null}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExactSchema: true, StrictMatch: true, ExpectedFields: 1, Correct: 1}, pass: true,
		},
		{
			name: "invalid json", rules: `"fields":{"ok":true,"n":2}`, answer: "no",
			want: compareFieldDiagnostics{ExpectedFields: 2, Missing: 2, Omissions: 2}, pass: false,
		},
		{
			name: "valid json but not an object", rules: `"fields":{"ok":true,"n":2}`, answer: "7",
			want: compareFieldDiagnostics{ValidJSON: true, ExpectedFields: 2, Missing: 2, Omissions: 2}, pass: false,
		},
		{
			name: "duplicate keys are invalid", rules: `"fields":{"n":2}`, answer: `{"n":1,"n":2}`,
			want: compareFieldDiagnostics{ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "whole fenced markdown", rules: `"fields":{"n":2}`, answer: "```json\n{\"n\":2}\n```",
			want: compareFieldDiagnostics{Fenced: true, ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "fence without language tag", rules: `"fields":{"n":2}`, answer: "```\n{\"n\":2}\n```",
			want: compareFieldDiagnostics{Fenced: true, ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "two fences", rules: `"fields":{"n":2}`, answer: "```json\n{\"n\":2}\n```\n```json\n{}\n```",
			want: compareFieldDiagnostics{ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "text around the fence", rules: `"fields":{"n":2}`, answer: "Result: ```json\n{\"n\":2}\n```",
			want: compareFieldDiagnostics{ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "closing fence on the payload line", rules: `"fields":{"n":2}`, answer: "```json\n{\"n\":2}```",
			want: compareFieldDiagnostics{ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
		{
			name: "alias hit", rules: `"fields":{"total":2},"aliases":{"total":"sum"}`, answer: `{"sum":2}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 1, Missing: 1, Omissions: 1, Extra: 1, AliasFound: 1, AliasMatch: 1}, pass: false,
		},
		{
			name: "alias present with wrong value", rules: `"fields":{"total":2},"aliases":{"total":"sum"}`, answer: `{"sum":3}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 1, Missing: 1, Omissions: 1, Extra: 1, AliasFound: 1}, pass: false,
		},
		{
			name: "canonical present plus alias", rules: `"fields":{"total":2},"aliases":{"total":"sum"}`, answer: `{"total":2,"sum":2}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 1, Correct: 1, Extra: 1}, pass: true,
		},
		{
			name: "undeclared alias key counts as extra", rules: `"fields":{"n":2}`, answer: `{"n":2,"sum":2}`,
			want: compareFieldDiagnostics{ValidJSON: true, ValidObject: true, ExpectedFields: 1, Correct: 1, Extra: 1}, pass: true,
		},
		{
			name: "strict fields do not rescue failed citations", rules: `"fields":{"n":2},"citations":["Case"]`, answer: "```json\n{\"n\":2}\n```",
			want: compareFieldDiagnostics{Fenced: true, ExpectedFields: 1, Missing: 1, Omissions: 1}, pass: false,
		},
	} {
		c := cmpFieldCase(t, tc.rules)
		plain, diag := c.score(tc.answer), c.scoreWithDiagnostics(tc.answer, true)
		if diag.Pass == nil || *diag.Pass != tc.pass {
			t.Errorf("%s: pass %+v, want %v", tc.name, diag.Pass, tc.pass)
		}
		if !reflect.DeepEqual(plain.Pass, diag.Pass) || !reflect.DeepEqual(plain.Fields, diag.Fields) {
			t.Errorf("%s: primary scoring changed: %+v vs %+v", tc.name, plain, diag)
		}
		if !reflect.DeepEqual(*diag.FieldDiagnostics, tc.want) {
			t.Errorf("%s: diagnostics %+v, want %+v", tc.name, *diag.FieldDiagnostics, tc.want)
		}
		d := *diag.FieldDiagnostics
		if d.Correct+d.Wrong+d.FalseAttribution+d.NullPredictions+d.Missing != d.ExpectedFields {
			t.Errorf("%s: field outcomes do not cover every expected field: %+v", tc.name, d)
		}
	}
}

func TestGPUCompareFieldAliasValidation(t *testing.T) {
	for _, tc := range []struct {
		rules string
		want  bool
	}{
		{`"fields":{"a":1},"aliases":{"a":"sum"}`, true},
		{`"fields":{"a":1,"Total":2},"aliases":{"a":"Sum"}`, true},
		{`"fields":{"a":1,"Total":2},"aliases":{"a":"Sum","Total":"B"}`, true},
		{`"fields":{"a":1},"aliases":{"b":"sum"}`, false},
		{`"fields":{"a":1},"aliases":{"a":"a"}`, false},
		{`"fields":{"a":1,"b":2},"aliases":{"a":"b"}`, false},
		{`"fields":{"a":1,"b":2},"aliases":{"a":"s","b":"s"}`, false},
		{`"fields":{"a":1},"aliases":{"a":"bad name"}`, false},
		{`"fields":{"a":1},"aliases":{"a":"a.b/c"}`, false},
		{`"fields":{"a":1},"aliases":{}`, false},
		{`"aliases":{"a":"sum"}`, false},
		{`"exact":"x","aliases":{"a":"sum"}`, false},
	} {
		_, err := compareRead([]byte(`{"id":"a","messages":[{"role":"user","content":"q"}],` + tc.rules + `}`))
		if (err == nil) != tc.want {
			t.Errorf("%s validity %v, want %v", tc.rules, err == nil, tc.want)
		}
	}
}

func TestGPUCompareFieldTotals(t *testing.T) {
	var empty compareFieldTotals
	if empty.CorrectRate != 0 || empty.StrictRate != 0 {
		t.Fatal("rates must be defined as zero without a denominator")
	}
	var totals compareFieldTotals
	totals.record(compareScore{})
	if totals.Cases != 0 {
		t.Fatal("cases without fields must be skipped")
	}
	c := cmpFieldCase(t, `"fields":{"ok":true,"n":2}`)
	for _, answer := range []string{`{"ok":true,"n":2}`, `{"ok":true,"n":3}`, `{"ok":true}`, "```json\n{\"ok\":true,\"n\":2}\n```"} {
		totals.record(c.scoreWithDiagnostics(answer, true))
	}
	if totals.Cases != 4 || totals.ExpectedFields != 8 || totals.Correct != 4 || totals.Wrong != 1 || totals.Missing != 3 || totals.Omissions != 3 || totals.ExactSchema != 2 || totals.StrictMatch != 1 || totals.ValidJSON != 3 || totals.ValidObject != 3 || totals.Fenced != 1 {
		t.Fatalf("unexpected totals %+v", totals)
	}
	if totals.CorrectRate != 5000 || totals.StrictRate != 2500 || totals.ValidJSONRate != 7500 || totals.ValidObjectRate != 7500 || totals.ExactSchemaRate != 5000 {
		t.Fatalf("unexpected rates %+v", totals)
	}
}

// Metrics carry counts only: expected or observed values, extra key names and
// answers must never appear in the serialized diagnostics.
func TestGPUCompareFieldDiagnosticsLeakFree(t *testing.T) {
	c := cmpFieldCase(t, `"fields":{"token":"SECRET-VALUE","n":2}`)
	for _, answer := range []string{`{"token":"SECRET-VALUE"}`, `{"token":"OTHER","x":"SECRET-VALUE"}`, "not json SECRET-VALUE"} {
		d := c.scoreWithDiagnostics(answer, true).FieldDiagnostics
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "SECRET-VALUE") || strings.Contains(string(raw), "OTHER") {
			t.Fatalf("diagnostics leaked values: %s", raw)
		}
	}
}

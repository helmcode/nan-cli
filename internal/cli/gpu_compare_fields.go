package cli

import (
	"reflect"
	"strings"
)

// compareFieldDiagnostics is the strict JSON structure report for a scored
// case with fields. It carries counts and booleans only: expected or observed
// values, extra key names and answers never appear here, so the metrics can
// be exported without leaking grading material.
type compareFieldDiagnostics struct {
	ValidJSON   bool `json:"valid_json"`
	ValidObject bool `json:"valid_object"`
	// Fenced marks answers accepted through the diagnostics-only path: one
	// whole fenced Markdown code block wrapping a single JSON object. The
	// primary score never sees the fence.
	Fenced         bool `json:"fenced_json"`
	ExactSchema    bool `json:"exact_schema"`
	StrictMatch    bool `json:"strict_match"`
	ExpectedFields int  `json:"expected_fields"`
	Correct        int  `json:"correct"`
	Wrong          int  `json:"wrong"`
	// FalseAttribution counts fields expected null where the answer
	// provided a non-null value.
	FalseAttribution int `json:"false_attribution"`
	// Missing counts expected keys absent from the answer object.
	Missing int `json:"missing"`
	// NullPredictions counts fields answered null where a non-null value
	// was expected.
	NullPredictions int `json:"null_predictions"`
	// Omissions is the "field left out" lens: the key absent or answered
	// null wherever a non-null value was expected. It overlaps Missing
	// and NullPredictions by design; Correct, Wrong, FalseAttribution,
	// NullPredictions and Missing partition every expected field.
	Omissions int `json:"omissions"`
	Extra     int `json:"extra"`
	// AliasFound and AliasMatch count expected keys answered only under
	// their declared alternative name, with and without the expected
	// value. Diagnostics only: aliases never promote a field to correct.
	AliasFound int `json:"alias_found"`
	AliasMatch int `json:"alias_match"`
}

// compareFieldTotals aggregates the strict JSON and field diagnostics of one
// arm over its valid scored cases. Cases without fields are skipped. Rates
// are integer basis points (per 10000) so no floating point enters the
// summary; each rate comments its denominator.
type compareFieldTotals struct {
	Cases            int   `json:"cases"`
	ExpectedFields   int   `json:"expected_fields"`
	Correct          int   `json:"correct"`
	Wrong            int   `json:"wrong"`
	FalseAttribution int   `json:"false_attribution"`
	Missing          int   `json:"missing"`
	NullPredictions  int   `json:"null_predictions"`
	Omissions        int   `json:"omissions"`
	Extra            int   `json:"extra"`
	AliasFound       int   `json:"alias_found"`
	AliasMatch       int   `json:"alias_match"`
	ValidJSON        int   `json:"valid_json"`
	ValidObject      int   `json:"valid_object"`
	Fenced           int   `json:"fenced_json"`
	ExactSchema      int   `json:"exact_schema"`
	StrictMatch      int   `json:"strict_match"`
	CorrectRate      int64 `json:"correct_rate_bp"`      // correct / expected_fields
	ValidJSONRate    int64 `json:"valid_json_rate_bp"`   // valid_json / cases
	ValidObjectRate  int64 `json:"valid_object_rate_bp"` // valid_object / cases
	ExactSchemaRate  int64 `json:"exact_schema_rate_bp"` // exact_schema / cases
	StrictRate       int64 `json:"strict_rate_bp"`       // strict_match / cases
}

// record folds one scored result into the totals. This applies to
// results with status "valid"; results without field diagnostics (cases
// without fields) are skipped so the counts keep their meaning.
func (t *compareFieldTotals) record(score compareScore) {
	d := score.FieldDiagnostics
	if d == nil {
		return
	}
	t.Cases++
	t.ExpectedFields += d.ExpectedFields
	t.Correct += d.Correct
	t.Wrong += d.Wrong
	t.FalseAttribution += d.FalseAttribution
	t.Missing += d.Missing
	t.NullPredictions += d.NullPredictions
	t.Omissions += d.Omissions
	t.Extra += d.Extra
	t.AliasFound += d.AliasFound
	t.AliasMatch += d.AliasMatch
	if d.ValidJSON {
		t.ValidJSON++
	}
	if d.ValidObject {
		t.ValidObject++
	}
	if d.Fenced {
		t.Fenced++
	}
	if d.ExactSchema {
		t.ExactSchema++
	}
	if d.StrictMatch {
		t.StrictMatch++
	}
	t.CorrectRate = compareFieldRate(t.Correct, t.ExpectedFields)
	t.ValidJSONRate = compareFieldRate(t.ValidJSON, t.Cases)
	t.ValidObjectRate = compareFieldRate(t.ValidObject, t.Cases)
	t.ExactSchemaRate = compareFieldRate(t.ExactSchema, t.Cases)
	t.StrictRate = compareFieldRate(t.StrictMatch, t.Cases)
}

// compareFieldRate scales count/denominator to integer basis points and
// defines the rate as 0 while the denominator is empty.
func compareFieldRate(count, denominator int) int64 {
	if denominator <= 0 {
		return 0
	}
	return int64(count) * 10000 / int64(denominator)
}

// Every case with fields receives strict metrics. Optional hints can explain a
// failure, but never alter pass, schema, JSON validity or field outcomes.
func (c compareCase) scoreWithDiagnostics(answer string, diagnostics bool) compareScore {
	result := c.score(answer)
	if len(c.Fields) == 0 {
		return result
	}
	d := &compareFieldDiagnostics{ExpectedFields: len(c.Fields)}
	result.FieldDiagnostics = d
	var decoded any
	d.ValidJSON = compareJSON([]byte(answer), &decoded)
	var obj map[string]any
	if d.ValidJSON {
		obj, d.ValidObject = decoded.(map[string]any)
	}
	if diagnostics && !d.ValidJSON {
		if inner, ok := compareFenceJSON(answer); ok {
			var wrapped map[string]any
			d.Fenced = compareJSON([]byte(inner), &wrapped) && wrapped != nil
		}
	}
	for key := range obj {
		if _, expected := c.Fields[key]; !expected {
			d.Extra++
		}
	}
	for field, expected := range c.Fields {
		value, found := obj[field]
		switch {
		case found && reflect.DeepEqual(expected, value):
			d.Correct++
		case found && expected == nil:
			// Expected null but the answer attributed a non-null value.
			d.FalseAttribution++
		case found && value == nil:
			// The answer predicted null where a value was expected.
			d.NullPredictions++
		case found:
			d.Wrong++
		default:
			d.Missing++
			if expected != nil {
				d.Omissions++
			}
			if alias, declared := c.Aliases[field]; diagnostics && declared {
				if alternative, present := obj[alias]; present {
					d.AliasFound++
					if reflect.DeepEqual(expected, alternative) {
						d.AliasMatch++
					}
				}
			}
		}
	}
	d.Omissions += d.NullPredictions
	d.ExactSchema = d.Missing == 0 && d.Extra == 0 && len(obj) == len(c.Fields)
	d.StrictMatch = d.ExactSchema && d.Correct == d.ExpectedFields
	return result
}

// compareFenceJSON extracts the payload when the whole trimmed answer is a
// single fenced Markdown code block: the opening line may carry an info
// string such as "json", the closing fence must sit on its own line, and no
// further fence may appear inside. Diagnostic only.
func compareFenceJSON(answer string) (string, bool) {
	text := strings.TrimSpace(answer)
	if len(text) < 10 || !strings.HasPrefix(text, "```") || !strings.HasSuffix(text, "```") {
		return "", false
	}
	inner := text[3 : len(text)-3]
	if !strings.HasSuffix(inner, "\n") || strings.Contains(inner, "```") {
		return "", false
	}
	tag, payload, found := strings.Cut(inner, "\n")
	if !found || strings.TrimSpace(tag) != "" && !strings.EqualFold(strings.TrimSpace(tag), "json") {
		return "", false
	}
	return strings.TrimSpace(payload), true
}

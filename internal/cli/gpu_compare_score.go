package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

type compareMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Only the messages are eligible for serialization into inference requests.
type compareCase struct {
	ID        string            `json:"id"`
	Task      string            `json:"task"`
	Messages  []compareMessage  `json:"messages"`
	Exact     *string           `json:"exact"`
	Fields    map[string]any    `json:"fields"`
	Aliases   map[string]string `json:"aliases"`
	Citations []string          `json:"citations"`
	Exclude   []string          `json:"exclude"`
}

var compareLabel = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)

func compareName(s string) bool {
	return compareLabel.MatchString(s) && !gpuCredential.MatchString(s) && !validGPUID(s)
}

func compareJSON(data []byte, target any) bool {
	_, input := target.(*compareCase)
	// encoding/json accepts case-insensitive aliases. Keep the keys in
	// responses and summaries canonical, including fields that allow null.
	lower := input
	switch target.(type) {
	case *compareSummary, *comparisonBill, *compareResponse:
		lower = true
	}
	return decodeGPUJSON(data, target, lower, input)
}

// Reject ambiguous duplicate keys (including escaped spellings), trailing
// values and extreme nesting before decoding typed user input, model JSON or billing receipts.
func decodeGPUJSON(data []byte, target any, lower, input bool) bool {
	if !utf8.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if !compareValue(d, 0, lower, input) {
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		return false
	}
	d = json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if input {
		d.DisallowUnknownFields()
	}
	return d.Decode(target) == nil
}

func compareValue(d *json.Decoder, depth int, lower, required bool) bool {
	if depth > 24 {
		return false
	}
	token, err := d.Token()
	if err != nil {
		return false
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return !required || token != nil
	}
	seen := map[string]bool{}
	for d.More() {
		strict := lower
		if delim == '{' {
			k, err := d.Token()
			name, ok := k.(string)
			if err != nil || !ok || seen[name] || lower && strings.ToLower(name) != name {
				return false
			}
			seen[name] = true
			// Expected field names belong to the model, not to the case schema.
			// Alias keys are canonical field names, so their subtree keeps the
			// same exemption.
			if required && depth == 0 && (name == "fields" || name == "aliases") {
				strict = false
			}
		}
		if !compareValue(d, depth+1, strict, lower && required) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func compareRead(data []byte) ([]compareCase, error) {
	lines := bytes.Split(bytes.TrimSpace(data), []byte{'\n'})
	if len(lines) > 1024 {
		return nil, gpuInvalid("--input accepts at most 1024 JSONL rows")
	}
	cases := make([]compareCase, 0, len(lines))
	seen := make(map[string]bool, len(lines))
	for i, line := range lines {
		var row compareCase
		if len(line) > 128<<10 || !compareJSON(line, &row) || seen[row.ID] || !row.valid() {
			return nil, gpuProblem("invalid_dataset", fmt.Sprintf("invalid or duplicate case at row %d. Check nan gpu compare --help", i+1), nil)
		}
		seen[row.ID] = true
		cases = append(cases, row)
	}
	return cases, nil
}

func (c compareCase) valid() bool {
	if !compareName(c.ID) || c.Task != "" && !compareName(c.Task) || len(c.Messages) == 0 || len(c.Messages) > 256 {
		return false
	}
	for _, m := range c.Messages {
		if (m.Role != "system" && m.Role != "user" && m.Role != "assistant") || strings.TrimSpace(m.Content) == "" || gpuCredential.MatchString(m.Content) {
			return false
		}
	}
	if c.Exact != nil && strings.TrimSpace(*c.Exact) == "" || c.Fields != nil && (len(c.Fields) == 0 || len(c.Fields) > 64) {
		return false
	}
	for field := range c.Fields {
		if !compareName(field) {
			return false
		}
	}
	// Aliases are diagnostics-only alternative spellings and only make
	// sense with fields: at most one alternative per canonical field, a
	// valid name, and disjoint from every expected key and each other so
	// no alias is ambiguous.
	if c.Aliases != nil && (len(c.Fields) == 0 || len(c.Aliases) == 0) {
		return false
	}
	seenAlias := make(map[string]bool, len(c.Aliases))
	for field, alias := range c.Aliases {
		if _, known := c.Fields[field]; !known || field == alias || !compareName(alias) || seenAlias[alias] {
			return false
		}
		if _, clash := c.Fields[alias]; clash {
			return false
		}
		seenAlias[alias] = true
	}
	for _, list := range [][]string{c.Citations, c.Exclude} {
		if list != nil && (len(list) == 0 || len(list) > 64) {
			return false
		}
		for _, text := range list {
			if strings.TrimSpace(text) == "" {
				return false
			}
		}
	}
	return true
}

type compareScore struct {
	Pass      *bool           `json:"pass"`
	Exact     *bool           `json:"exact,omitempty"`
	Fields    map[string]bool `json:"fields,omitempty"`
	Citations []bool          `json:"citations,omitempty"`
	Exclude   []bool          `json:"exclude,omitempty"`
	// Strict JSON structure is reported separately from the legacy subset score.
	FieldDiagnostics *compareFieldDiagnostics `json:"field_diagnostics,omitempty"`
}

func (c compareCase) score(answer string) compareScore {
	var result compareScore
	pass := true
	if c.Exact != nil {
		match := answer == *c.Exact
		result.Exact = &match
		pass = match
	}
	if len(c.Fields) > 0 {
		var obj map[string]any
		valid := compareJSON([]byte(answer), &obj)
		result.Fields = make(map[string]bool, len(c.Fields))
		for field, expected := range c.Fields {
			value, found := obj[field]
			match := valid && found && reflect.DeepEqual(expected, value)
			result.Fields[field] = match
			pass = pass && match
		}
	}
	for _, quote := range c.Citations {
		found := strings.Contains(answer, quote)
		result.Citations = append(result.Citations, found)
		pass = pass && found
	}
	for _, forbidden := range c.Exclude {
		absent := !strings.Contains(answer, forbidden)
		result.Exclude = append(result.Exclude, absent)
		pass = pass && absent
	}
	if c.Exact != nil || len(c.Fields)+len(c.Citations)+len(c.Exclude) > 0 {
		result.Pass = &pass
	}
	return result
}

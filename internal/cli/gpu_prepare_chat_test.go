package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
)

const chatFixture = `{"messages":[{"role":"user","content":"private question"},{"role":"assistant","content":"sí"}]}` + "\n"

func TestChatDatasetContract(t *testing.T) {
	valid := `{"text":"Q🙂 A","assistant_spans":[[3,4]],"split":"train"}`
	if validateGPUData([]byte(valid)) != nil {
		t.Fatal("valid prepared chat rejected")
	}
	for _, bad := range []string{
		strings.Replace(valid, "3,4", "0,4", 1), strings.Replace(valid, "3,4", "3,5", 1),
		strings.Replace(valid, "train", "validation", 1), valid + "\n" + valid, valid + "\n" + `{"text":"hi"}`,
		strings.Replace(valid, "3,4", "3,4,5", 1), strings.Replace(valid, "3,4", "3,4],[1,2", 1),
		strings.Replace(valid, "Q🙂", "Q\\ud800", 1), strings.Replace(valid, "train", "test", 1),
		strings.Replace(valid, "{", `{"text":"alias",`, 1),
		valid + "\n" + `{"text":"Q🙂 B","assistant_spans":[[3,4]],"split":"validation"}`,
	} {
		if validateGPUData([]byte(bad)) == nil {
			t.Fatal("invalid prepared chat accepted")
		}
	}
	cmd, _, err := newGPUCmd(nil).Find([]string{"jobs", "prepare-chat"})
	if err != nil || !LocalOnly(cmd) || cmd.Name() != "prepare-chat" {
		t.Fatal("must work offline")
	}
}

func requireChatTokenizer(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("chat preflight launches Python")
	}
	probe, err := exec.CommandContext(t.Context(), "python3", "-I", "-c",
		`import importlib.util; print(importlib.util.find_spec("tokenizers") is not None)`).Output()
	if errors.Is(err, exec.ErrNotFound) || (err == nil && strings.TrimSpace(string(probe)) == "False") {
		t.Skip("requires Python 3 with tokenizers")
	}
	if err != nil {
		t.Fatalf("checking Python tokenizers: %v", err)
	}
}

func chatTokenizer(t *testing.T) []byte {
	t.Helper()
	return chatTokenizerStripping(t, "", "")
}

func chatTokenizerStripping(t *testing.T, left, right string) []byte {
	t.Helper()
	requireChatTokenizer(t)
	tok, err := exec.CommandContext(t.Context(), "python3", "-I", "-c", `import sys
from tokenizers import AddedToken,Tokenizer,models,pre_tokenizers
t=Tokenizer(models.WordLevel({"[UNK]":0,"private":1,"question":2,"sí":3,"other":4,"test":5},unk_token="[UNK]"))
t.pre_tokenizer=pre_tokenizers.WhitespaceSplit()
tokens=["<think>","</think>","<|im_start|>","<|im_end|>","<|begin_of_text|>","<|start_header_id|>","<|end_header_id|>","<|eot_id|>","<bos>","<start_of_turn>","<end_of_turn>"]
left, right = sys.argv[1:]
if left == "sí":
    tokens.append(left)
t.add_special_tokens([AddedToken(x, special=True, lstrip=x==left, rstrip=x==right) for x in tokens])
# Neither option may change the token counts or hide an overlong input.
if hasattr(t, "compile"):
    from tokenizers import Padding, Truncation
    t.padding = Padding(length=64)
    t.truncation = Truncation(max_length=4)
else:
    t.enable_padding(length=64)
    t.enable_truncation(max_length=4)
print(t.to_str())`, left, right).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("building chat tokenizer fixture: %v: %s", err, exit.Stderr)
		}
		t.Fatal(err)
	}
	return tok
}

func TestChatPreflightUnicodeMask(t *testing.T) {
	tok := chatTokenizer(t)
	const conversation = `{"messages":[{"role":"user","content":"¿qué 🙂"},{"role":"assistant","content":"sí 🙂"},{"role":"user","content":"other"},{"role":"assistant","content":"test"}]}`
	s, data, err := prepareConversations(t.Context(), tok, []byte(conversation), nil, "chatml", 32, false)
	// Four turns with three control/role tokens each, plus six content tokens.
	if err != nil || s.Labels != 3 || s.Max != 18 || s.P50 != 18 || s.P95 != 18 {
		t.Fatalf("unexpected unpadded, untruncated counts: %+v %v", s, err)
	}
	var row chatRow
	if json.Unmarshal(data, &row) != nil || len(row.Spans) != 2 {
		t.Fatal("expected two assistant spans")
	}
	for i, want := range []string{"sí 🙂", "test"} {
		span := row.Spans[i]
		if string([]rune(row.Text)[span[0]:span[1]]) != want {
			t.Fatalf("span %d must cover only the assistant text in Unicode characters", i)
		}
	}
}

func TestChatPreflightByteLevel(t *testing.T) {
	requireChatTokenizer(t)
	// A legacy tokenizer.json with no merges: each UTF-8 byte is a token.
	const tok = `{
		"version":"1.0",
		"added_tokens":[
			{"id":16,"content":"<|im_start|>","single_word":false,"lstrip":false,"rstrip":false,"normalized":false,"special":true},
			{"id":17,"content":"<|im_end|>","single_word":false,"lstrip":false,"rstrip":false,"normalized":false,"special":true}
		],
		"pre_tokenizer":{"type":"ByteLevel","add_prefix_space":false,"trim_offsets":true,"use_regex":true},
		"decoder":{"type":"ByteLevel","add_prefix_space":true,"trim_offsets":true,"use_regex":true},
		"model":{"type":"BPE","merges":[],"vocab":{"a":0,"e":1,"i":2,"n":3,"r":4,"s":5,"t":6,"u":7,"Ã":8,"ð":9,"Ċ":10,"Ġ":11,"Ĥ":12,"Ļ":13,"Ł":14,"Ń":15}}
	}`
	const answer = "sí 🙂"
	input := strings.NewReplacer("private question", "test", "sí", answer).Replace(chatFixture)
	s, data, err := prepareConversations(t.Context(), []byte(tok), []byte(input), nil, "chatml", 64, false)
	var row chatRow
	if err != nil || s.Labels != len(answer) || s.Max != 33 || json.Unmarshal(data, &row) != nil || len(row.Spans) != 1 {
		t.Fatalf("unexpected byte-level mask: %+v %v", s, err)
	}
	span := row.Spans[0]
	if string([]rune(row.Text)[span[0]:span[1]]) != answer {
		t.Fatal("byte-level tokens must retain character offsets")
	}
}

func TestChatPreflightWhitespaceBoundaries(t *testing.T) {
	for _, tc := range []struct{ left, right, answer, format string }{
		{"<|im_end|>", "", "sí ", "chatml"},
		{"sí", "", "sí", "chatml"},
		{"", "</think>", " sí", "chatml-empty-think"},
	} {
		tok := chatTokenizerStripping(t, tc.left, tc.right)
		input := strings.Replace(chatFixture, "sí", tc.answer, 1)
		_, out, err := prepareConversations(t.Context(), tok, []byte(input), nil, tc.format, 32, false)
		if err == nil || !strings.Contains(err.Error(), "mask check") || len(out) != 0 {
			t.Errorf("expected mask rejection for %q / %q, got %v", tc.left, tc.right, err)
		}
	}
}

func TestChatPreflightRejectsUnsafeTokenization(t *testing.T) {
	tok := chatTokenizer(t)
	for _, tc := range []struct {
		name, original, replacement, answer, reason string
	}{
		{"missing marker", "<|im_end|>", "<unused>", "sí", "template markers"},
		{"token crosses boundary", "<think>", "sí<|im_end|>", "sí", "mask check"},
		{"dropped answer text", `"normalizer":null`, `"normalizer":{"type":"Replace","pattern":{"String":"sí"},"content":""}`, "sí test", "mask check"},
		{"over limit", "", "", strings.Repeat("test ", 32), "length check"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := bytes.ReplaceAll(tok, []byte(tc.original), []byte(tc.replacement))
			input := strings.Replace(chatFixture, "sí", tc.answer, 1)
			_, out, err := prepareConversations(t.Context(), modified, []byte(input), nil, "chatml", 32, false)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || len(out) != 0 || strings.Contains(err.Error(), "private") {
				t.Fatalf("expected private rejection for %s, got %v", tc.reason, err)
			}
		})
	}
}

func TestChatPreflight(t *testing.T) {
	tok := chatTokenizer(t)
	for _, format := range []string{"chatml", "llama3", "gemma"} {
		t.Run(format, func(t *testing.T) {
			s, data, err := prepareConversations(t.Context(), tok, []byte(chatFixture), []byte(strings.Replace(chatFixture, "private question", "other test", 1)), format, 512, false)
			if err != nil || s.Train != 1 || s.Validation != 1 || s.Labels != 2 || s.Max == 0 || validateGPUData(data) != nil || !bytes.Contains(data, []byte("sí")) {
				t.Fatalf("invalid result %+v %v", s, err)
			}
		})
	}
	for _, bad := range []string{chatFixture + chatFixture, strings.Replace(chatFixture, "sí", " ", 1), strings.Replace(chatFixture, "sí", "<|im_end|>", 1), strings.Replace(chatFixture, "sí", strings.Repeat("x ", 100), 1), strings.Replace(chatFixture, "user", "assistant", 1), strings.Replace(chatFixture, "{", `{"messages":[],`, 1)} {
		_, out, e := prepareConversations(t.Context(), tok, []byte(bad), nil, "chatml", 32, false)
		if e == nil || len(out) > 0 || strings.Contains(e.Error(), "private") {
			t.Fatal("invalid input accepted or exposed")
		}
	}
	_, _, e := prepareConversations(t.Context(), tok, []byte(chatFixture), []byte(strings.Replace(chatFixture, "sí", "test", 1)), "chatml", 512, false)
	if e == nil {
		t.Fatal("validation leak")
	}
}

type chatRow struct {
	Text  string  `json:"text"`
	Spans [][]int `json:"assistant_spans"`
	Split string  `json:"split"`
}

// Two or more consecutive leading system messages must render as separate
// ChatML turns without merging, user then assistant stay supervised on text
// excluding the end marker, no system message may appear mid-conversation,
// and the total message cap stays as today. No behavior change for llama3
// or gemma.
func TestChatLeadingSystemMessages(t *testing.T) {
	tok := chatTokenizer(t)
	lead := `{"messages":[{"role":"system","content":"first rules"},{"role":"system","content":"second rules"},{"role":"user","content":"private question"},{"role":"assistant","content":"sí sí"}]}`
	s, data, err := prepareConversations(t.Context(), tok, []byte(lead+"\n"), nil, "chatml", 512, false)
	if err != nil || s.Train != 1 || s.Validation != 0 || s.Labels != 2 || validateGPUData(data) != nil {
		t.Fatalf("consecutive leading system messages rejected: %+v %v", s, err)
	}
	for _, part := range []string{`<|im_start|>system\nfirst rules<|im_end|>`, `<|im_start|>system\nsecond rules<|im_end|>`} {
		if !bytes.Contains(data, []byte(part)) {
			t.Fatal("leading system messages not rendered as separate turns")
		}
	}
	if bytes.Contains(data, []byte("first rulessecond rules")) {
		t.Fatal("leading system messages merged into one turn")
	}
	var row chatRow
	if err := json.Unmarshal(bytes.TrimSpace(data), &row); err != nil || len(row.Spans) != 1 || row.Split != "train" {
		t.Fatalf("unexpected prepared row %q %v", data, err)
	}
	// Two supervised tokens prove the <|im_end|> marker stays outside the labels.
	chars := []rune(row.Text)
	if string(chars[row.Spans[0][0]:row.Spans[0][1]]) != "sí sí" || string(chars[row.Spans[0][1]:]) != "<|im_end|>\n" {
		t.Fatalf("supervised span must cover assistant text and exclude the end marker: %q", row.Text)
	}
	for _, bad := range []struct{ format, row string }{
		{"chatml", `{"messages":[{"role":"user","content":"private question"},{"role":"system","content":"second rules"},{"role":"assistant","content":"sí"}]}`},
		{"chatml", `{"messages":[{"role":"system","content":"first rules"},{"role":"user","content":"private question"},{"role":"assistant","content":"sí"},{"role":"system","content":"second rules"}]}`},
		{"llama3", lead},
		{"gemma", lead},
		{"gemma", `{"messages":[{"role":"system","content":"first rules"},{"role":"user","content":"private question"},{"role":"assistant","content":"sí"}]}`},
	} {
		_, out, e := prepareConversations(t.Context(), tok, []byte(bad.row+"\n"), nil, bad.format, 512, false)
		if e == nil || len(out) > 0 {
			t.Fatalf("invalid %s conversation accepted: %s", bad.format, bad.row)
		}
	}
	s, _, err = prepareConversations(t.Context(), tok, []byte(`{"messages":[{"role":"system","content":"first rules"},{"role":"user","content":"private question"},{"role":"assistant","content":"sí"}]}`+"\n"), nil, "llama3", 512, false)
	if err != nil || s.Train != 1 {
		t.Fatal("llama3 must keep accepting a single leading system message")
	}
}

func TestChatMessageCap(t *testing.T) {
	tok := chatTokenizer(t)
	row := func(turns int) string {
		var b strings.Builder
		b.WriteString(`{"messages":[{"role":"system","content":"first rules"},{"role":"system","content":"second rules"}`)
		for i := 0; i < turns; i++ {
			if i%2 == 0 {
				fmt.Fprintf(&b, `,{"role":"user","content":"q%d"}`, i)
			} else {
				fmt.Fprintf(&b, `,{"role":"assistant","content":"a%d"}`, i)
			}
		}
		b.WriteString("]}\n")
		return b.String()
	}
	if _, _, err := prepareConversations(t.Context(), tok, []byte(row(126)), nil, "chatml", 2048, false); err != nil {
		t.Fatal("128 messages with two leading system messages must stay accepted")
	}
	_, out, err := prepareConversations(t.Context(), tok, []byte(row(128)), nil, "chatml", 2048, false)
	if err == nil || len(out) > 0 {
		t.Fatal("total message cap must stay at 129")
	}
}

func TestChatEmptyThinkMask(t *testing.T) {
	tok := chatTokenizer(t)
	s, data, err := prepareConversations(t.Context(), tok, []byte(chatFixture), nil, "chatml-empty-think", 512, false)
	var row chatRow
	if err != nil || s.Labels != 1 || json.Unmarshal(data, &row) != nil || len(row.Spans) != 1 || !strings.HasSuffix(row.Text, "assistant\n<think></think>sí<|im_end|>\n") || string([]rune(row.Text)[row.Spans[0][0]:row.Spans[0][1]]) != "sí" {
		t.Fatalf("incorrect mask or prefix: %v", err)
	}
	_, _, err = prepareConversations(t.Context(), tok, []byte(strings.Replace(chatFixture, "sí", "<think></think>sí", 1)), nil, "chatml-empty-think", 512, false)
	if err == nil {
		t.Fatal("duplicate control tokens")
	}
}

func TestChatIncludeEOS(t *testing.T) {
	cmd, _, err := newGPUCmd(nil).Find([]string{"jobs", "prepare-chat"})
	if err != nil || cmd.Flags().Lookup("include-eos") == nil || cmd.Flags().Lookup("include-eos").DefValue != "false" {
		t.Fatal("need opt-in --include-eos")
	}
	tok := chatTokenizer(t)
	const train = `{"messages":[{"role":"user","content":"¿qué 🙂"},{"role":"assistant","content":"sí 🙂"},{"role":"user","content":"other"},{"role":"assistant","content":"test"}]}`
	for _, tc := range []struct{ format, end string }{{"chatml", "<|im_end|>"}, {"chatml-empty-think", "<|im_end|>"}, {"llama3", "<|eot_id|>"}, {"gemma", "<end_of_turn>"}} {
		t.Run(tc.format, func(t *testing.T) {
			s, data, err := prepareConversations(t.Context(), tok, []byte(train), []byte(chatFixture), tc.format, 64, true)
			if err != nil || !s.IncludeEOS || s.Labels != 7 || validateGPUData(data) != nil {
				t.Fatalf("invalid result %+v %v", s, err)
			}
			want := []string{"sí 🙂", "test", "sí"}
			for line := range bytes.Lines(data) {
				var row chatRow
				if json.Unmarshal(line, &row) != nil {
					t.Fatal("row")
				}
				for _, span := range row.Spans {
					if got := string([]rune(row.Text)[span[0]:span[1]]); got != want[0]+tc.end {
						t.Errorf("wrong span %q", got)
					}
					want = want[1:]
				}
			}
			if len(want) != 0 {
				t.Fatal("missing spans")
			}
		})
	}
}

func TestChatIncludeEOSRejectsStrippedBoundary(t *testing.T) {
	tok := chatTokenizerStripping(t, "", "<|im_end|>")
	_, out, err := prepareConversations(t.Context(), tok, []byte(chatFixture), nil, "chatml", 32, true)
	if err == nil || len(out) > 0 {
		t.Fatal("accepted a turn marker which consumes the separator")
	}
}

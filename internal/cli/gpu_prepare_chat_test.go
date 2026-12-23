package cli

import (
	"bytes"
	"encoding/json"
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

func chatTokenizer(t *testing.T) []byte {
	t.Helper()
	tok, err := exec.CommandContext(t.Context(), "python3", "-I", "-c", `from tokenizers import Tokenizer,models,pre_tokenizers
t=Tokenizer(models.WordLevel({"[UNK]":0,"private":1,"question":2,"sí":3,"other":4,"test":5},unk_token="[UNK]"))
t.pre_tokenizer=pre_tokenizers.WhitespaceSplit()
t.add_special_tokens(["<think>","</think>","<|im_start|>","<|im_end|>","<|begin_of_text|>","<|start_header_id|>","<|end_header_id|>","<|eot_id|>","<bos>","<start_of_turn>","<end_of_turn>"])
print(t.to_str())`).Output()
	if err != nil {
		t.Skip("requires Python tokenizers")
	}
	return tok
}

func TestChatPreflight(t *testing.T) {
	tok := chatTokenizer(t)
	for _, format := range []string{"chatml", "llama3", "gemma"} {
		t.Run(format, func(t *testing.T) {
			s, data, err := prepareConversations(t.Context(), tok, []byte(chatFixture), []byte(strings.Replace(chatFixture, "private question", "other test", 1)), format, 512)
			if err != nil || s.Train != 1 || s.Validation != 1 || s.Labels != 2 || s.Max == 0 || validateGPUData(data) != nil || !bytes.Contains(data, []byte("sí")) {
				t.Fatalf("invalid result %+v %v", s, err)
			}
		})
	}
	for _, bad := range []string{chatFixture + chatFixture, strings.Replace(chatFixture, "sí", " ", 1), strings.Replace(chatFixture, "sí", "<|im_end|>", 1), strings.Replace(chatFixture, "sí", strings.Repeat("x ", 100), 1), strings.Replace(chatFixture, "user", "assistant", 1), strings.Replace(chatFixture, "{", `{"messages":[],`, 1)} {
		_, out, e := prepareConversations(t.Context(), tok, []byte(bad), nil, "chatml", 32)
		if e == nil || len(out) > 0 || strings.Contains(e.Error(), "private") {
			t.Fatal("invalid input accepted or exposed")
		}
	}
	_, _, e := prepareConversations(t.Context(), tok, []byte(chatFixture), []byte(strings.Replace(chatFixture, "sí", "test", 1)), "chatml", 512)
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
	s, data, err := prepareConversations(t.Context(), tok, []byte(lead+"\n"), nil, "chatml", 512)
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
		_, out, e := prepareConversations(t.Context(), tok, []byte(bad.row+"\n"), nil, bad.format, 512)
		if e == nil || len(out) > 0 {
			t.Fatalf("invalid %s conversation accepted: %s", bad.format, bad.row)
		}
	}
	s, _, err = prepareConversations(t.Context(), tok, []byte(`{"messages":[{"role":"system","content":"first rules"},{"role":"user","content":"private question"},{"role":"assistant","content":"sí"}]}`+"\n"), nil, "llama3", 512)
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
	if _, _, err := prepareConversations(t.Context(), tok, []byte(row(126)), nil, "chatml", 2048); err != nil {
		t.Fatal("128 messages with two leading system messages must stay accepted")
	}
	_, out, err := prepareConversations(t.Context(), tok, []byte(row(128)), nil, "chatml", 2048)
	if err == nil || len(out) > 0 {
		t.Fatal("total message cap must stay at 129")
	}
}

func TestChatEmptyThinkMask(t *testing.T) {
	tok := chatTokenizer(t)
	s, data, err := prepareConversations(t.Context(), tok, []byte(chatFixture), nil, "chatml-empty-think", 512)
	var row chatRow
	if err != nil || s.Labels != 1 || json.Unmarshal(data, &row) != nil || len(row.Spans) != 1 || !strings.HasSuffix(row.Text, "assistant\n<think></think>sí<|im_end|>\n") || string([]rune(row.Text)[row.Spans[0][0]:row.Spans[0][1]]) != "sí" {
		t.Fatalf("incorrect mask or prefix: %v", err)
	}
	_, _, err = prepareConversations(t.Context(), tok, []byte(strings.Replace(chatFixture, "sí", "<think></think>sí", 1)), nil, "chatml-empty-think", 512)
	if err == nil {
		t.Fatal("duplicate control tokens")
	}
}

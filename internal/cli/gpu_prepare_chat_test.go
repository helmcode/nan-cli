package cli

import (
	"bytes"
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

func TestChatPreflight(t *testing.T) {
	tok, err := exec.CommandContext(t.Context(), "python3", "-I", "-c", `from tokenizers import Tokenizer,models,pre_tokenizers
t=Tokenizer(models.WordLevel({"[UNK]":0,"private":1,"question":2,"sí":3,"other":4,"test":5},unk_token="[UNK]"))
t.pre_tokenizer=pre_tokenizers.WhitespaceSplit()
t.add_special_tokens(["<|im_start|>","<|im_end|>","<|begin_of_text|>","<|start_header_id|>","<|end_header_id|>","<|eot_id|>","<bos>","<start_of_turn>","<end_of_turn>"])
print(t.to_str())`).Output()
	if err != nil {
		t.Skip("requires Python tokenizers")
	}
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

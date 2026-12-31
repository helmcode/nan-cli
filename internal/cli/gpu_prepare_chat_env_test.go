package cli

import (
	"strings"
	"testing"
)

func TestChatUnavailableEnvironment(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, out, err := prepareConversations(t.Context(), []byte("private-tokenizer"), []byte("private-data"), nil, "chatml", 512, false)
	if err == nil || len(out) != 0 {
		t.Fatal("missing interpreter must fail without training output")
	}
	failure := gpuFailure(err)
	if failure.Code != "tokenizer_unavailable" || strings.Contains(failure.Message, "private") {
		t.Fatalf("unexpected tokenizer diagnostic: %v", failure)
	}
	for _, hint := range []string{"python3 -I", "0.22.2", "1.0.1", "3.11"} {
		if !strings.Contains(failure.Message, hint) {
			t.Errorf("missing %q in tokenizer troubleshooting instructions", hint)
		}
	}
}

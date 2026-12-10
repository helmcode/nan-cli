package pulse

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/helmcode/nan-cli/internal/api"
	catalog "github.com/helmcode/nan-cli/internal/models"
)

// The Models list is the key's list, each model described by it: the kind
// from its mode, the name and figures from its description.
func TestLoadModelsDescribesEachModelFromTheKeysList(t *testing.T) {
	sandbox(t)
	got, refused, err := loadModels(context.Background(), api.New(""), "sk-good")
	if err != nil || refused {
		t.Fatalf("err %v refused %v", err, refused)
	}
	byID := map[string]modelInfo{}
	for _, m := range got {
		byID[m.id] = m
	}
	flash := byID["glm5.3-flash"]
	if flash.kind != "chat" || flash.about.Name != "GLM 5.3 Flash" || flash.about.Context != 1_048_576 {
		t.Errorf("described model: %+v", flash)
	}
	if bare := byID["deepseek-v4-flash"]; bare.kind != "unknown" || bare.about.Context != 0 {
		t.Errorf("an undescribed model must stay unknown: %+v", bare)
	}
}

// A card says only what is known: no figure for a model nobody described.
func TestModelCardLeavesOutWhatIsNotKnown(t *testing.T) {
	s := snapshot{models: []modelInfo{
		demoChatModel("described"),
		listedModel(api.AgentModel{Name: "bare"}),
	}}
	described := ansi.Strip(modelCard(s, "described", 100, 1).body)
	for _, want := range []string{"tokens of context", "out", "takes text, image", "reasons"} {
		if !strings.Contains(described, want) {
			t.Errorf("described card lacks %q:\n%s", want, described)
		}
	}
	bare := ansi.Strip(modelCard(s, "bare", 100, 1).body)
	for _, unwanted := range []string{"tokens of context", " out", "reasons", "takes"} {
		if strings.Contains(bare, unwanted) {
			t.Errorf("bare card invents %q:\n%s", unwanted, bare)
		}
	}
	if !strings.Contains(bare, "unknown") {
		t.Errorf("bare card does not say the kind is unknown:\n%s", bare)
	}
}

// Both lists name a model's kind the same way: the same modes read through
// the key's list and through the session's list give the same kinds.
func TestBothModelListsNameKindsTheSameWay(t *testing.T) {
	modes := []string{"", "chat", "embedding", "rerank", "audio_speech", "audio_transcription", "image_generation", "something_new"}
	keyBody, sessionBody := `{"data":[`, `{"models":[`
	for i, mode := range modes {
		sep := ","
		if i == 0 {
			sep = ""
		}
		id := fmt.Sprintf("m-%d", i)
		keyBody += fmt.Sprintf(`%s{"id":%q,"mode":%q}`, sep, id, mode)
		sessionBody += fmt.Sprintf(`%s{"name":%q,"mode":%q}`, sep, id, mode)
	}
	keyBody += `]}`
	sessionBody += `]}`

	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(keyBody))
	}))
	defer cluster.Close()
	t.Setenv("NAN_INFERENCE_URL", cluster.URL+"/v1")
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(sessionBody))
	}))
	defer platform.Close()

	viaKey, _, err := loadModels(context.Background(), api.New(""), "sk-good")
	if err != nil {
		t.Fatal(err)
	}
	viaSession, _, err := loadModels(context.Background(), api.New("session", api.WithBaseURL(platform.URL)), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(viaKey) != len(modes) || len(viaSession) != len(modes) {
		t.Fatalf("key %d, session %d, want %d", len(viaKey), len(viaSession), len(modes))
	}
	for i, mode := range modes {
		if viaKey[i].kind != viaSession[i].kind {
			t.Errorf("mode %q: key list says %q, session list says %q", mode, viaKey[i].kind, viaSession[i].kind)
		}
	}
	if viaKey[0].kind != "unknown" || viaKey[1].kind != "chat" || viaKey[7].kind != "something new" {
		t.Errorf("kinds: %q %q %q", viaKey[0].kind, viaKey[1].kind, viaKey[7].kind)
	}
}

// Every kind a mode can name has its colour, and no colour is kept for a kind
// nothing names any more.
func TestEveryKindHasAColourAndEveryColourAKind(t *testing.T) {
	kinds := map[string]bool{}
	for _, k := range []catalog.Kind{catalog.Chat, catalog.Embedding, catalog.Rerank, catalog.TTS, catalog.STT, catalog.Image, catalog.Video, catalog.Unknown} {
		kinds[string(k)] = true
		if _, ok := kindColor[string(k)]; !ok {
			t.Errorf("no colour for %q", k)
		}
	}
	for k := range kindColor {
		if !kinds[k] {
			t.Errorf("colour for %q, a kind nothing names", k)
		}
	}
}

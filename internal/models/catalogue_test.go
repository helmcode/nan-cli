package models

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/helmcode/nan-cli/internal/api"
)

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }
func ids(l []Model) string {
	out := make([]string, 0, len(l))
	for _, m := range l {
		out = append(out, m.ID)
	}
	return strings.Join(out, ",")
}

func TestFromAPIUsesWhatThePlatformReports(t *testing.T) {
	got := FromAPI([]api.AgentModel{{
		Name: "brand-new", ContextWindow: intp(500_000), MaxOutputTokens: intp(16_000),
		SupportsVision: boolp(true), SupportsReasoning: boolp(true),
	}})
	if len(got) != 1 {
		t.Fatalf("got %d models", len(got))
	}
	m := got[0]
	if m.Context != 500_000 || m.Output != 16_000 || !m.Reasons() || !m.Accepts(InputImage) {
		t.Errorf("metadata not applied: %+v", m)
	}
	if m.Name != "brand-new" {
		t.Errorf("a model with no display name is named by its id, got %q", m.Name)
	}
}

// Every field the writers use comes from the description, and nothing else.
func TestDescribeReadsEveryFieldTheWritersUse(t *testing.T) {
	m := Describe(api.AgentModel{
		Name: "m-1", Mode: "chat", DisplayName: "Model One",
		ContextWindow: intp(1_000), MaxOutputTokens: intp(100),
		SupportsVision: boolp(true), SupportsAudioInput: boolp(true),
		SupportsReasoning: boolp(false), SupportsFunctionCalling: boolp(true),
	})
	if m.ID != "m-1" || m.Kind != Chat || m.Name != "Model One" || m.Context != 1_000 || m.Output != 100 {
		t.Errorf("figures: %+v", m)
	}
	if strings.Join(m.Inputs, ",") != "text,image,audio" {
		t.Errorf("inputs: %v", m.Inputs)
	}
	if m.Reasoning == nil || *m.Reasoning || m.ToolCall == nil || !*m.ToolCall {
		t.Errorf("flags: reasoning %v tool call %v", m.Reasoning, m.ToolCall)
	}
}

// A model the platform did not describe has nothing invented for it: 0 and
// nil mean unknown, and the writers omit them.
func TestFromAPIUndescribedModelHasNothingInvented(t *testing.T) {
	for _, id := range []string{"mystery", Coding, Default} {
		m := FromAPI([]api.AgentModel{{Name: id}})[0]
		if m.Context != 0 || m.Output != 0 || m.Reasoning != nil || m.ToolCall != nil || m.Accepts(InputImage) {
			t.Errorf("%s: nothing may be invented: %+v", id, m)
		}
		if m.Name != id || !m.Accepts(InputText) {
			t.Errorf("%s: named by its id and takes text: %+v", id, m)
		}
	}
}

func TestFromAPIZeroOrNegativeFiguresAreUnknown(t *testing.T) {
	m := FromAPI([]api.AgentModel{{Name: "x", ContextWindow: intp(0), MaxOutputTokens: intp(-5)}})[0]
	if m.Context != 0 || m.Output != 0 {
		t.Errorf("a zero/negative figure was kept: %+v", m)
	}
}

func TestDescribeVisionAndAudioFalseAddNoInput(t *testing.T) {
	m := Describe(api.AgentModel{Name: "x", SupportsVision: boolp(false), SupportsAudioInput: boolp(false)})
	if strings.Join(m.Inputs, ",") != InputText {
		t.Errorf("inputs: %v", m.Inputs)
	}
}

// A display name that is empty, overlong or not printable text is not used.
func TestDescribeFallsBackToTheIDForANameItCannotShow(t *testing.T) {
	for _, name := range []string{"", "bad\x1b[31mname", "tab\there", strings.Repeat("n", 129)} {
		if got := Describe(api.AgentModel{Name: "m-1", DisplayName: name}).Name; got != "m-1" {
			t.Errorf("%q: named %q, want the id", name, got)
		}
	}
}

func TestKindOf(t *testing.T) {
	for mode, want := range map[string]Kind{
		"": Unknown, "chat": Chat, "completion": "completion", "embedding": Embedding, "rerank": Rerank,
		"audio_speech": TTS, "audio_transcription": STT, "image_generation": Image, "video_generation": Video,
		"music_generation": "music generation",
	} {
		if got := KindOf(mode); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", mode, got, want)
		}
	}
}

func TestFromAPISkipsUnsafeDuplicateAndNonChatEntries(t *testing.T) {
	list := []api.AgentModel{
		{Name: "ok-1"},
		{Name: "ok-1"},
		{Name: "../escape"},
		{Name: "a/b"},
		{Name: "-flag"},
		{Name: "quote\"d"},
		{Name: "new\nline"},
		{Name: ""},
		{Name: strings.Repeat("a", 200)},
		{Name: "embed-x", Mode: "embedding"},
		{Name: "tts-x", Mode: "audio_speech"},
		{Name: "rerank-x", Mode: "rerank"},
		{Name: "stt-x", Mode: "audio_transcription"},
		{Name: "image-x", Mode: "image_generation"},
		{Name: "video-x", Mode: "video_generation"},
		{Name: "completion-x", Mode: "completion"},
		{Name: "music-x", Mode: "music_generation"},
		{Name: "ok-2", Mode: "chat"},
	}
	if got := ids(FromAPI(list)); got != "ok-1,ok-2" {
		t.Errorf("got %q, want ok-1,ok-2", got)
	}
}

// The list already says what the member can call. The CLI must not put
// anything back of its own.
func TestFromAPIDoesNotAddModelsTheListLacks(t *testing.T) {
	if got := FromAPI([]api.AgentModel{{Name: "deepseek-v4-flash"}}); ids(got) != "deepseek-v4-flash" {
		t.Errorf("got %q", ids(got))
	}
	if got := FromAPI(nil); len(got) != 0 {
		t.Errorf("an empty list stays empty, got %v", got)
	}
}

// Which plan reaches a model is the platform's to decide, not this CLI's: a
// model is named the same for every member.
func TestFromAPINamesNoPlan(t *testing.T) {
	m := FromAPI([]api.AgentModel{{Name: "glm5.3"}})[0]
	if strings.Contains(strings.ToLower(m.Name), "premium") {
		t.Errorf("a plan leaked into the model's name: %+v", m)
	}
}

func TestPick(t *testing.T) {
	mk := func(names ...string) []Model {
		l := make([]api.AgentModel, 0, len(names))
		for _, n := range names {
			l = append(l, api.AgentModel{Name: n})
		}
		return FromAPI(l)
	}
	cases := []struct {
		name    string
		list    []Model
		current string
		want    string
	}{
		{"current is served", mk("a", "deepseek-v4-flash", "b"), "b", "b"},
		{"current is gone: the quickstart default", mk("a", "deepseek-v4-flash"), "gone", "deepseek-v4-flash"},
		{"no current: the quickstart default", mk("a", "deepseek-v4-flash"), "", "deepseek-v4-flash"},
		{"default missing: the coding model", mk("a", "glm5.3-flash"), "", "glm5.3-flash"},
		{"neither: the first listed", mk("glm5.3", "zzz", "yyy"), "", "glm5.3"},
		{"unknown first model is not preferred over a known default", mk("aaa", "glm5.3-flash"), "", "glm5.3-flash"},
		{"empty", nil, "x", ""},
	}
	for _, c := range cases {
		if got := Pick(c.list, c.current); got != c.want {
			t.Errorf("%s: got %q want %q", c.name, got, c.want)
		}
	}
}

func TestLoad(t *testing.T) {
	platform := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
	}
	cluster := func(status int, body string) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)
		t.Setenv("NAN_INFERENCE_URL", srv.URL)
	}

	t.Run("the key's list decides which and describes them", func(t *testing.T) {
		p := platform(200, `{"models":[{"name":"x-1","context_window":1,"display_name":"Platform One"}]}`)
		defer p.Close()
		cluster(200, `{"data":[
			{"id":"x-1","mode":"chat","display_name":"X One","context_window":4096,"max_output_tokens":512,"supports_vision":true,"supports_reasoning":true,"supports_function_calling":true},
			{"id":"emb","mode":"embedding"}]}`)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "x-1" {
			t.Fatalf("got %v %v", got, err)
		}
		m := got[0]
		if m.Name != "X One" || m.Context != 4096 || m.Output != 512 || !m.Accepts(InputImage) || !m.Reasons() || m.ToolCall == nil || !*m.ToolCall {
			t.Errorf("the key's description did not win: %+v", m)
		}
	})
	// Complete, partial and bare entries side by side: every id the key's
	// list returns stays. Only a mode that names something else than chat
	// keeps one out.
	const mixed = `{"data":[
		{"id":"full","mode":"chat","display_name":"Full","context_window":8192,"max_output_tokens":1024},
		{"id":"partial","context_window":8192},
		{"id":"bare"},
		{"id":"tts","mode":"audio_speech"}]}`
	t.Run("mixed list without a session: nothing is dropped for a missing mode", func(t *testing.T) {
		cluster(200, mixed)
		got, err := Load(context.Background(), api.New(""), "key")
		if err != nil || ids(got) != "full,partial,bare" {
			t.Fatalf("got %v %v", got, err)
		}
		if got[1].Context != 8192 || got[2].Context != 0 {
			t.Errorf("figures: %+v", got)
		}
	})
	// Pinned on purpose: with no mode on any entry and no session to fill
	// it in, the CLI cannot tell an embedding or speech id from a chat one,
	// so every id is configured as a chat model, with no figure.
	t.Run("a bare list without a session: every id is a chat model", func(t *testing.T) {
		cluster(200, `{"data":[{"id":"chat-1"},{"id":"embed-1"},{"id":"speech-1"}]}`)
		got, err := Load(context.Background(), api.New(""), "key")
		if err != nil || ids(got) != "chat-1,embed-1,speech-1" {
			t.Fatalf("got %v %v", got, err)
		}
		for _, m := range got {
			if m.Kind != Chat || m.Context != 0 || m.Output != 0 {
				t.Errorf("%s: %+v", m.ID, m)
			}
		}
	})
	t.Run("mixed list with a session: the session only fills what the key's list left out", func(t *testing.T) {
		p := platform(200, `{"models":[
			{"name":"full","display_name":"Session Full","context_window":1},
			{"name":"partial","display_name":"Partial","context_window":1,"max_output_tokens":2048,"supports_vision":true},
			{"name":"bare","mode":"chat","context_window":4096},
			{"name":"tts","mode":"chat"},
			{"name":"not-in-key","mode":"chat"}]}`)
		defer p.Close()
		cluster(200, mixed)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "full,partial,bare" {
			t.Fatalf("got %v %v", got, err)
		}
		if got[0].Name != "Full" || got[0].Context != 8192 {
			t.Errorf("the session overrode what the key's list said: %+v", got[0])
		}
		if p := got[1]; p.Name != "Partial" || p.Context != 8192 || p.Output != 2048 || !p.Accepts(InputImage) {
			t.Errorf("the session did not fill the gaps: %+v", p)
		}
		if got[2].Context != 4096 {
			t.Errorf("a bare id was not described by the session: %+v", got[2])
		}
	})
	t.Run("a platform list with no usable id: the key's bare list", func(t *testing.T) {
		p := platform(200, `{"models":[{"name":"../etc"},{"name":""}]}`)
		defer p.Close()
		cluster(200, `{"data":[{"id":"x-1"},{"id":"x-2"}]}`)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "x-1,x-2" {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("key list unreadable: the platform list", func(t *testing.T) {
		p := platform(200, `{"models":[{"name":"x-1","context_window":4096}]}`)
		defer p.Close()
		cluster(500, "")
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "x-1" || got[0].Context != 4096 {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("key lists nothing: nothing to write, whatever the platform says", func(t *testing.T) {
		p := platform(200, `{"models":[{"name":"x-1"}]}`)
		defer p.Close()
		cluster(200, `{"data":[]}`)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if !errors.Is(err, ErrNoModels) || len(got) != 0 {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("platform down: the key's own list", func(t *testing.T) {
		p := platform(500, `{"error":"boom"}`)
		defer p.Close()
		cluster(200, `{"data":[{"id":"y-1"},{"id":"../bad"}]}`)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "y-1" {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("no session: the key's own list", func(t *testing.T) {
		cluster(200, `{"data":[{"id":"y-1"}]}`)
		got, err := Load(context.Background(), api.New(""), "key")
		if err != nil || ids(got) != "y-1" {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("platform empty: the key's own list", func(t *testing.T) {
		p := platform(200, `{"models":[]}`)
		defer p.Close()
		cluster(200, `{"data":[{"id":"y-1"}]}`)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err != nil || ids(got) != "y-1" {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("both fail: error, nothing to write", func(t *testing.T) {
		p := platform(500, `x`)
		defer p.Close()
		cluster(500, ``)
		got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
		if err == nil || len(got) != 0 {
			t.Fatalf("got %v %v", got, err)
		}
	})
	t.Run("malformed bodies count as no list", func(t *testing.T) {
		for _, body := range []string{`<html>`, `{}`, `{"models":null}`, `{"models":[{"name":"../x"}]}`} {
			p := platform(200, body)
			cluster(200, `{"data":[]}`)
			got, err := Load(context.Background(), api.New("s", api.WithBaseURL(p.URL)), "key")
			p.Close()
			if !errors.Is(err, ErrNoModels) || len(got) != 0 {
				t.Errorf("%q: got %v %v", body, got, err)
			}
		}
	})
}

// filled takes every field the first entry leaves out from the second, and
// none it reports. Built field by field through reflection, so a field added
// to AgentModel and forgotten in filled fails here.
func TestFilledTakesOnlyWhatIsMissing(t *testing.T) {
	var from api.AgentModel
	v := reflect.ValueOf(&from).Elem()
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.String:
			f.SetString("from")
		case reflect.Pointer:
			switch f.Type().Elem().Kind() {
			case reflect.Int:
				n := 7
				f.Set(reflect.ValueOf(&n))
			case reflect.Bool:
				yes := true
				f.Set(reflect.ValueOf(&yes))
			}
		case reflect.Slice:
			f.Set(reflect.ValueOf([]string{"from"}))
		}
		if f.IsZero() {
			t.Fatalf("test does not know how to set %s", v.Type().Field(i).Name)
		}
	}
	got := filled(api.AgentModel{Name: "x"}, from)
	want := from
	want.Name = "x"
	if !reflect.DeepEqual(got, want) {
		t.Errorf("not every missing field was filled:\n got %+v\nwant %+v", got, want)
	}

	window, no := 4096, false
	own := api.AgentModel{Name: "x", Mode: "chat", ContextWindow: &window, SupportsVision: &no}
	got = filled(own, from)
	if got.Mode != "chat" || *got.ContextWindow != 4096 || *got.SupportsVision {
		t.Errorf("a reported field was overwritten: %+v", got)
	}
	zero := 0
	if got := filled(api.AgentModel{Name: "x", ContextWindow: &zero}, from); *got.ContextWindow != 7 {
		t.Errorf("a zero figure was taken as reported: %v", *got.ContextWindow)
	}
}

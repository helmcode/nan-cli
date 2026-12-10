package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

// inference is an inference API that answers /v1/models with body and status.
func inference(t *testing.T, status int, body string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer sk-test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	t.Setenv(envInferenceURL, srv.URL+"/v1")
}

// The key's list says which models and what each one is: every public field
// next to the id is read into the model it describes.
func TestListModelsReadsTheDescriptionNextToEachID(t *testing.T) {
	inference(t, http.StatusOK, `{"object":"list","data":[{
		"id":"m-1","object":"model","created":1,"owned_by":"nan",
		"display_name":"Model One","mode":"chat",
		"context_window":1048576,"max_output_tokens":32768,
		"supports_vision":true,"supports_audio_input":false,
		"supports_function_calling":true,"supports_parallel_function_calling":true,
		"supports_tool_choice":true,"supports_response_schema":true,
		"supports_json_object":true,"supports_mid_conversation_system":false,
		"supports_reasoning":true,"reasoning_effort_levels":["low","medium","high"],
		"supports_none_reasoning_effort":false,"max_tokens_semantics":"visible_answer"}]}`)

	list, err := ListModels(context.Background(), "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("got %d models, want 1", len(list))
	}
	yes, no := true, false
	ctxWindow, out := 1048576, 32768
	want := AgentModel{
		Name: "m-1", Mode: "chat", DisplayName: "Model One",
		ContextWindow: &ctxWindow, MaxOutputTokens: &out,
		SupportsVision: &yes, SupportsAudioInput: &no,
		SupportsFunctionCalling: &yes, SupportsParallelFunctionCalling: &yes,
		SupportsToolChoice: &yes, SupportsResponseSchema: &yes,
		SupportsJSONObject: &yes, SupportsMidConversationSystem: &no,
		SupportsReasoning: &yes, ReasoningEffortLevels: []string{"low", "medium", "high"},
		SupportsNoneReasoningEffort: &no, MaxTokensSemantics: "visible_answer",
	}
	if !reflect.DeepEqual(list[0], want) {
		t.Errorf("got  %+v\nwant %+v", list[0], want)
	}
}

// A bare entry is a model the API does not describe: its id, and every field
// unknown rather than zero or false.
func TestListModelsKeepsABareIDUnknown(t *testing.T) {
	inference(t, http.StatusOK, `{"data":[{"id":"bare","object":"model","created":1,"owned_by":"nan"}]}`)
	list, err := ListModels(context.Background(), "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || !reflect.DeepEqual(list[0], AgentModel{Name: "bare"}) {
		t.Errorf("got %+v, want only the id", list)
	}
}

// A description this version cannot read costs that entry its description,
// not its place in the list, and not the rest of the list.
func TestListModelsKeepsTheIDWhenTheDescriptionCannotBeRead(t *testing.T) {
	inference(t, http.StatusOK, `{"data":[
		{"id":"odd","context_window":"*****"},
		{"id":"fine","context_window":4096}]}`)
	list, err := ListModels(context.Background(), "sk-test")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "odd" || list[0].ContextWindow != nil {
		t.Fatalf("got %+v", list)
	}
	if list[1].Name != "fine" || list[1].ContextWindow == nil || *list[1].ContextWindow != 4096 {
		t.Errorf("the next entry lost its description: %+v", list[1])
	}
}

func TestListModelsRefusedKey(t *testing.T) {
	inference(t, http.StatusOK, `{"data":[]}`)
	if _, err := ListModels(context.Background(), "sk-other"); !errors.Is(err, ErrKeyRefused) {
		t.Errorf("got %v, want ErrKeyRefused", err)
	}
}

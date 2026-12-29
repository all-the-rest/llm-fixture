package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func call(t *testing.T, h http.Handler, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
	return w
}
func TestAnthropicWire(t *testing.T) {
	s := fixture(Reply{})
	s.Steps = []Step{
		{API: "anthropic", Name: "tool", Match: map[string]json.RawMessage{"/messages/0/content": want("hello")}, Reply: Reply{Tools: []Tool{{ID: "toolu_fixture", Name: "lookup", Args: []string{"{\"a\":", "1}"}}}, Usage: &Usage{Prompt: 4, Completion: 3}}},
		{API: "anthropic", Name: "result", Match: map[string]json.RawMessage{"/messages/1/content/0/tool_use_id": want("toolu_fixture")}, Reply: Reply{Text: []string{"answer"}}},
	}
	h := handler(s)
	a := call(t, h, "/v1/messages", "{\"model\":\"fixture\",\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}")
	for _, key := range []string{"event: message_start", "event: content_block_start", "\"type\":\"input_json_delta\"", "\"stop_reason\":\"tool_use\"", "event: message_stop"} {
		if !strings.Contains(a.Body.String(), key) {
			t.Fatal(key, a.Body.String())
		}
	}
	if strings.Contains(a.Body.String(), "[DONE]") {
		t.Fatal("Anthropic must not use OpenAI [DONE]")
	}
	b := call(t, h, "/v1/messages", "{\"model\":\"fixture\",\"messages\":[{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"toolu_fixture\",\"name\":\"lookup\",\"input\":{\"a\":1}}]},{\"role\":\"user\",\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_fixture\",\"content\":\"success\"}]}]}")
	if b.Code != 200 || !strings.Contains(b.Body.String(), "\"text\":\"answer\"") {
		t.Fatal(b.Code, b.Body.String())
	}
	s.Capabilities.Anthropic = boolPtr(false)
	if w := call(t, handler(s), "/v1/messages", "{}"); w.Code != 400 || !strings.Contains(w.Body.String(), "\"type\":\"invalid_request_error\"") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestResponsesContinuation(t *testing.T) {
	s := fixture(Reply{})
	s.Steps = []Step{
		{API: "responses", Name: "first", Match: map[string]json.RawMessage{"/input": want("hello")}, Reply: Reply{Text: []string{"a", "b"}}},
		{API: "responses", Name: "second", Match: map[string]json.RawMessage{"/previous_response_id": want("resp_fixture_1"), "/input": want("follow up")}, Reply: Reply{Tools: []Tool{{ID: "call_fixture", Name: "lookup", Args: []string{"{\"a\":", "1}"}}}}},
	}
	h := handler(s)
	next := "{\"model\":\"fixture\",\"stream\":true,\"previous_response_id\":\"resp_fixture_1\",\"input\":\"follow up\"}"
	if w := call(t, h, "/v1/responses", next); w.Code != 400 {
		t.Fatal("unknown id", w.Code)
	}
	first := call(t, h, "/v1/responses", "{\"model\":\"fixture\",\"input\":\"hello\"}")
	if first.Code != 200 || !strings.Contains(first.Body.String(), "\"id\":\"resp_fixture_1\"") || !strings.Contains(first.Body.String(), "\"text\":\"ab\"") {
		t.Fatal(first.Code, first.Body.String())
	}
	result := call(t, h, "/v1/responses", next)
	for _, key := range []string{"event: response.created", "event: response.output_item.added", "event: response.function_call_arguments.delta", "\"call_id\":\"call_fixture\"", "event: response.completed"} {
		if !strings.Contains(result.Body.String(), key) {
			t.Fatal(key, result.Body.String())
		}
	}
	if strings.Contains(result.Body.String(), "[DONE]") {
		t.Fatal("Responses must not use chat [DONE]")
	}
	if w := call(t, handler(s), "/v1/responses", next); w.Code != 400 {
		t.Fatal("response id leaked into another instance")
	}
	noStore := handler(s)
	if w := call(t, noStore, "/v1/responses", "{\"model\":\"fixture\",\"input\":\"hello\",\"store\":false}"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := call(t, noStore, "/v1/responses", next); w.Code != 400 {
		t.Fatal("store:false unexpectedly persisted response")
	}
	s.Capabilities.Responses = boolPtr(false)
	if w := call(t, handler(s), "/v1/responses", "{}"); w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func TestEmbeddingsDeterministic(t *testing.T) {
	s := fixture(Reply{})
	s.Capabilities.EmbeddingDimensions = 12
	h := handler(s)
	w := call(t, h, "/v1/embeddings", "{\"model\":\"fixture\",\"input\":[\"same\",\"same\",\"different\"],\"dimensions\":6}")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var v struct {
		Data []struct{ Embedding []float64 }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || len(v.Data) != 3 || len(v.Data[0].Embedding) != 6 || !reflect.DeepEqual(v.Data[0].Embedding, v.Data[1].Embedding) || reflect.DeepEqual(v.Data[0].Embedding, v.Data[2].Embedding) {
		t.Fatal(w.Body.String(), err)
	}
	single := call(t, handler(s), "/v1/embeddings", "{\"model\":\"fixture\",\"input\":\"same\",\"dimensions\":6}")
	var q struct {
		Data []struct{ Embedding []float64 }
	}
	if err := json.Unmarshal(single.Body.Bytes(), &q); err != nil || len(q.Data) != 1 || !reflect.DeepEqual(q.Data[0].Embedding, v.Data[0].Embedding) {
		t.Fatal(single.Body.String(), err)
	}
	if e := call(t, h, "/v1/embeddings", "{\"model\":\"fixture\",\"input\":\"same\",\"dimensions\":13}"); e.Code != 400 {
		t.Fatal(e.Code)
	}
	s.Capabilities.Embeddings = boolPtr(false)
	if e := call(t, handler(s), "/v1/embeddings", "{}"); e.Code != 400 {
		t.Fatal(e.Code)
	}
	state := httptest.NewRecorder()
	h.ServeHTTP(state, httptest.NewRequest("GET", "/_fixture/state", nil))
	if !bytes.Contains(state.Body.Bytes(), []byte("\"consumed\":0")) {
		t.Fatal(state.Body.String())
	}
}

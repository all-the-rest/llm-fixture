package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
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
	a := call(t, h, "/v1/messages", "{\"model\":\"fixture\",\"max_tokens\":100,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}")
	for _, key := range []string{"event: message_start", "event: content_block_start", "\"type\":\"input_json_delta\"", "\"stop_reason\":\"tool_use\"", "event: message_stop"} {
		if !strings.Contains(a.Body.String(), key) {
			t.Fatal(key, a.Body.String())
		}
	}
	if strings.Contains(a.Body.String(), "[DONE]") {
		t.Fatal("Anthropic must not use OpenAI [DONE]")
	}
	b := call(t, h, "/v1/messages", "{\"model\":\"fixture\",\"max_tokens\":100,\"messages\":[{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"toolu_fixture\",\"name\":\"lookup\",\"input\":{\"a\":1}}]},{\"role\":\"user\",\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_fixture\",\"content\":\"success\"}]}]}")
	if b.Code != 200 || !strings.Contains(b.Body.String(), "\"text\":\"answer\"") {
		t.Fatal(b.Code, b.Body.String())
	}
	s.Capabilities.Anthropic = boolPtr(false)
	if w := call(t, handler(s), "/v1/messages", "{}"); w.Code != 400 || !strings.Contains(w.Body.String(), "\"type\":\"invalid_request_error\"") {
		t.Fatal(w.Code, w.Body.String())
	}
}
func TestAnthropicThinkingStreamSignature(t *testing.T) {
	s := fixture(Reply{Reasoning: []string{"think"}})
	s.Steps = []Step{{API: "anthropic", Name: "reason", Match: map[string]json.RawMessage{"/messages/0/content": want("hello")}, Reply: Reply{Reasoning: []string{"think"}, Text: []string{"answer"}}}}
	w := call(t, handler(s), "/v1/messages", "{\"model\":\"fixture\",\"max_tokens\":100,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	found := false
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") || !strings.Contains(line, "\"content_block_start\"") {
			continue
		}
		var frame struct {
			ContentBlock map[string]any `json:"content_block"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatal(err, line)
		}
		if frame.ContentBlock["type"] == "thinking" {
			if sig, ok := frame.ContentBlock["signature"].(string); !ok || sig != "" {
				t.Fatal("thinking block start must include empty signature", line)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("missing thinking content_block_start", w.Body.String())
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
	for _, key := range []string{"\"parallel_tool_calls\":true", "\"tool_choice\":\"auto\"", "\"tools\":[]"} {
		if !strings.Contains(first.Body.String(), key) {
			t.Fatal(key, first.Body.String())
		}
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

type terminalRecorder struct {
	*httptest.ResponseRecorder
	beforeTerminal chan struct{}
	onTerminal     func() error
	signaled       bool
}

func (w *terminalRecorder) FlushError() error {
	body := w.Body.String()
	if strings.Contains(body, "event: response.completed") {
		if w.onTerminal != nil {
			return w.onTerminal()
		}
	} else if strings.Contains(body, "event: response.in_progress") && w.beforeTerminal != nil && !w.signaled {
		w.signaled = true
		close(w.beforeTerminal)
	}
	w.ResponseRecorder.Flush()
	return nil
}
func continuationFixture(delay int) Scenario {
	s := fixture(Reply{})
	s.Steps = []Step{
		{API: "responses", Name: "first", Match: map[string]json.RawMessage{"/input": want("hello")}, Reply: Reply{ChunkDelayMS: delay}},
		{API: "responses", Name: "second", Match: map[string]json.RawMessage{"/previous_response_id": want("resp_fixture_1"), "/input": want("again")}, Reply: Reply{Text: []string{"second"}}},
	}
	return s
}

const firstResponse = "{\"model\":\"fixture\",\"stream\":true,\"input\":\"hello\"}"
const continueResponse = "{\"model\":\"fixture\",\"previous_response_id\":\"resp_fixture_1\",\"input\":\"again\"}"

func TestResponseContinuationWhileFinalEventDelayed(t *testing.T) {
	h := handler(continuationFixture(350))
	w := &terminalRecorder{ResponseRecorder: httptest.NewRecorder(), beforeTerminal: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(firstResponse)))
		close(done)
	}()
	defer func() { <-done }()
	select {
	case <-w.beforeTerminal:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not reach pre-terminal frame")
	}
	// Terminal event has a real configured delay. Give the handler a chance
	// to enter that delay before asking to continue the still-open stream.
	time.Sleep(30 * time.Millisecond)
	if res := call(t, h, "/v1/responses", continueResponse); res.Code != 400 || !strings.Contains(res.Body.String(), "unknown_previous_response") {
		t.Fatal("premature continuation accepted", res.Code)
	}
	<-done
	if res := call(t, h, "/v1/responses", continueResponse); res.Code != 200 {
		t.Fatal("completed response unavailable", res.Code, res.Body.String())
	}
}
func TestResponseTerminalFlushFailureAndCancellation(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		h := handler(continuationFixture(0))
		ctx, cancel := context.WithCancel(context.Background())
		w := &terminalRecorder{ResponseRecorder: httptest.NewRecorder(), onTerminal: func() error {
			if cancelled {
				cancel()
				return nil
			}
			return io.ErrClosedPipe
		}}
		h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/responses", strings.NewReader(firstResponse)).WithContext(ctx))
		cancel()
		if got := call(t, h, "/v1/responses", continueResponse); got.Code != 400 || !strings.Contains(got.Body.String(), "unknown_previous_response") {
			t.Fatal("failed terminal persisted", cancelled, got.Code)
		}
	}
}
func TestResponseToolOutputCapabilities(t *testing.T) {
	s := fixture(Reply{})
	s.Steps[0] = Step{API: "responses", Name: "tool", Match: map[string]json.RawMessage{"/input/0/type": want("function_call_output")}, Reply: Reply{Text: []string{"ok"}}}
	s.Capabilities.ImageInput = boolPtr(false)
	h := handler(s)
	for _, item := range []string{
		"{\"type\":\"function_call_output\",\"output\":\"missing id\"}",
		"{\"type\":\"function_call_output\",\"call_id\":\"c\",\"output\":{}}",
		"{\"type\":\"function_call_output\",\"call_id\":\"c\",\"output\":[{\"type\":\"input_image\",\"image_url\":\"https://invalid.invalid/never-fetch\"}]}",
		"{\"type\":\"function_call\",\"call_id\":\"c\",\"name\":\"foo\",\"arguments\":\"not-json\"}",
	} {
		res := call(t, h, "/v1/responses", "{\"model\":\"fixture\",\"input\":["+item+"]}")
		if res.Code != 400 || !strings.Contains(res.Body.String(), "invalid_input") {
			t.Fatal(item, res.Code, res.Body.String())
		}
	}
	valid := "{\"model\":\"fixture\",\"input\":[{\"type\":\"function_call_output\",\"call_id\":\"c\",\"output\":[{\"type\":\"input_text\",\"text\":\"ok\"}]}]}"
	if res := call(t, h, "/v1/responses", valid); res.Code != 200 {
		t.Fatal(res.Code, res.Body.String())
	}
	s.Capabilities.ImageInput = boolPtr(true)
	image := "{\"model\":\"fixture\",\"input\":[{\"type\":\"function_call_output\",\"call_id\":\"c\",\"output\":[{\"type\":\"input_image\",\"image_url\":\"https://invalid.invalid/never-fetch\"}]}]}"
	if res := call(t, handler(s), "/v1/responses", image); res.Code != 200 {
		t.Fatal(res.Code, res.Body.String())
	}
}
func TestAnthropicRequiredMaxTokens(t *testing.T) {
	s := fixture(Reply{Text: []string{"ok"}})
	h := handler(s)
	for _, value := range []string{"", ",\"max_tokens\":0", ",\"max_tokens\":1.5", ",\"max_tokens\":10000001"} {
		body := "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]" + value + "}"
		if res := call(t, h, "/v1/messages", body); res.Code != 400 {
			t.Fatal(body, res.Code)
		}
	}
	if res := call(t, h, "/v1/messages", "{\"model\":\"fixture\",\"max_tokens\":16,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}"); res.Code != 200 {
		t.Fatal(res.Body.String())
	}
}
func TestResponsesSDKFields(t *testing.T) {
	s := fixture(Reply{Text: []string{"test"}, Usage: &Usage{Prompt: 4, Completion: 3}})
	s.Steps[0].Match = map[string]json.RawMessage{"/input": want("hello")}
	res := call(t, handler(s), "/v1/responses", firstResponse)
	var delta, done, terminal bool
	for _, l := range strings.Split(res.Body.String(), "\n") {
		if !strings.HasPrefix(l, "data: ") {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &m); err != nil {
			t.Fatal(err)
		}
		switch m["type"] {
		case "response.output_text.delta", "response.output_text.done":
			if v, ok := m["logprobs"].([]any); !ok || len(v) != 0 {
				t.Fatal(m)
			}
			if m["type"] == "response.output_text.delta" {
				delta = true
			} else {
				done = true
			}
		case "response.completed":
			response := m["response"].(map[string]any)
			usage := response["usage"].(map[string]any)
			if usage["input_tokens_details"].(map[string]any)["cached_tokens"] != float64(0) || usage["output_tokens_details"].(map[string]any)["reasoning_tokens"] != float64(0) {
				t.Fatal(usage)
			}
			terminal = true
		}
	}
	if !delta || !done || !terminal {
		t.Fatal(res.Body.String())
	}
}
func TestEmbeddingsBase64MatchesFloats(t *testing.T) {
	h := handler(fixture(Reply{}))
	request := "{\"model\":\"fixture\",\"input\":\"same\",\"dimensions\":6,\"encoding_format\":\"%s\"}"
	floats := call(t, h, "/v1/embeddings", fmt.Sprintf(request, "float"))
	encoded := call(t, h, "/v1/embeddings", fmt.Sprintf(request, "base64"))
	var a struct {
		Data []struct{ Embedding []float32 }
	}
	var b struct{ Data []struct{ Embedding string } }
	if err := json.Unmarshal(floats.Body.Bytes(), &a); err != nil || len(a.Data) != 1 {
		t.Fatal(floats.Body.String())
	}
	if err := json.Unmarshal(encoded.Body.Bytes(), &b); err != nil || len(b.Data) != 1 {
		t.Fatal(encoded.Body.String())
	}
	raw, err := base64.StdEncoding.DecodeString(b.Data[0].Embedding)
	if err != nil || len(raw) != 24 {
		t.Fatal("encoding", err)
	}
	for i, f := range a.Data[0].Embedding {
		if math.Float32bits(f) != binary.LittleEndian.Uint32(raw[4*i:]) {
			t.Fatal("encoded vector differs")
		}
	}
	if res := call(t, h, "/v1/embeddings", fmt.Sprintf(request, "hex")); res.Code != 400 {
		t.Fatal(res.Code)
	}
}
func TestStreamBudgetValidation(t *testing.T) {
	tools := []Tool{}
	for i := 0; i < 64; i++ {
		tools = append(tools, Tool{ID: fmt.Sprintf("call%d", i), Name: "lookup", Args: []string{"{}"}})
	}
	s := fixture(Reply{Tools: tools, DelayMS: 30000, ChunkDelayMS: 1000})
	if err := s.validate(); err == nil || !strings.Contains(err.Error(), "stream budget") {
		t.Fatal(err)
	}
	s.Steps[0].Reply.ChunkDelayMS = 100
	if err := s.validate(); err != nil {
		t.Fatal(err)
	}
}

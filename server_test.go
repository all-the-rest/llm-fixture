package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func want(v string) json.RawMessage { b, _ := json.Marshal(v); return b }
func fixture(reply Reply) Scenario {
	return Scenario{Version: 1, Model: "fixture", Steps: []Step{{Name: "first", Match: map[string]json.RawMessage{"/messages/0/content": want("hello")}, Reply: reply}}}
}
func boolPtr(v bool) *bool { return &v }
func reqBody(content any, stream bool) []byte {
	b, _ := json.Marshal(map[string]any{"model": "fixture", "stream": stream, "messages": []any{map[string]any{"role": "user", "content": content}}, "stream_options": map[string]bool{"include_usage": true}})
	return b
}
func post(t *testing.T, h http.Handler, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/v1/chat/completions", bytes.NewReader(body)))
	return w
}
func TestJSONAndMismatch(t *testing.T) {
	h := handler(fixture(Reply{Text: []string{"a", "b"}, Usage: &Usage{Prompt: 4, Completion: 2}}))
	if got := post(t, h, reqBody("wrong", false)); got.Code != 409 {
		t.Fatalf("mismatch: %d", got.Code)
	}
	res := post(t, h, reqBody("hello", false))
	var v struct {
		Choices []struct {
			Message      struct{ Content string }
			FinishReason string
		}
		Usage map[string]int
	}
	if err := json.Unmarshal(res.Body.Bytes(), &v); err != nil || res.Code != 200 || len(v.Choices) != 1 || v.Choices[0].Message.Content != "ab" || v.Usage["total_tokens"] != 6 {
		t.Fatal(res.Code, res.Body.String(), err)
	}
	if got := post(t, h, reqBody("hello", false)); got.Code != 409 {
		t.Fatal("exhausted scenario did not fail")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/_fixture/state", nil))
	if body := w.Body.String(); !strings.Contains(body, "\"consumed\":1") || !strings.Contains(body, "\"mismatches\":2") {
		t.Fatal(body)
	}
}
func TestSSEFragments(t *testing.T) {
	r := Reply{Tools: []Tool{{ID: "call_a", Name: "lookup", Args: []string{"{\"a\":", "1}"}}}, Usage: &Usage{Prompt: 4, Completion: 3}}
	h := handler(fixture(r))
	w := post(t, h, reqBody("hello", true))
	if w.Code != 200 || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal(w.Code)
	}
	var args string
	var reason string
	var done, usage bool
	for _, line := range strings.Split(w.Body.String(), "\n") {
		if line == "data: [DONE]" {
			done = true
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var m struct {
			Choices []struct {
				FinishReason *string "json:\"finish_reason\""
				Delta        struct {
					ToolCalls []struct{ Function struct{ Arguments string } } "json:\"tool_calls\""
				}
			}
			Usage *struct {
				Total int "json:\"total_tokens\""
			}
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &m); err != nil {
			t.Fatal(err)
		}
		if m.Usage != nil && m.Usage.Total == 7 {
			usage = true
		}
		for _, c := range m.Choices {
			if c.FinishReason != nil {
				reason = *c.FinishReason
			}
			for _, tc := range c.Delta.ToolCalls {
				args += tc.Function.Arguments
			}
		}
	}
	if args != "{\"a\":1}" || reason != "tool_calls" || !done || !usage {
		t.Fatal(w.Body.String())
	}
}
func TestInterruptions(t *testing.T) {
	h := handler(fixture(Reply{Text: []string{"partial"}, Fault: "eof"}))
	if w := post(t, h, reqBody("hello", false)); w.Code != 409 {
		t.Fatal(w.Code)
	}
	if w := post(t, h, reqBody("hello", true)); w.Code != 200 || strings.Contains(w.Body.String(), "[DONE]") || !strings.Contains(w.Body.String(), "partial") {
		t.Fatal(w.Body.String())
	}
	s := httptest.NewServer(handler(fixture(Reply{Text: []string{"partial"}, Fault: "hang"})))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", s.URL+"/v1/chat/completions", bytes.NewReader(reqBody("hello", true)))
	res, err := s.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 128)
	if _, err := res.Body.Read(buf); err != nil {
		t.Fatal(err)
	}
	cancel()
	_, err = io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err == nil {
		t.Fatal("expected cancelled read")
	}
	done := make(chan struct{})
	go func() { s.Close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("server ignored cancellation")
	}
}
func TestErrorAndDelay(t *testing.T) {
	h := handler(fixture(Reply{Status: 429, RetryAfter: 2, DelayMS: 10}))
	start := time.Now()
	w := post(t, h, reqBody("hello", false))
	if w.Code != 429 || w.Header().Get("Retry-After") != "2" || time.Since(start) < 10*time.Millisecond {
		t.Fatal(w.Code, w.Header())
	}
}
func TestVisionAndCapabilities(t *testing.T) {
	s := fixture(Reply{Text: []string{"scripted"}})
	s.Steps[0].Match = map[string]json.RawMessage{"/messages/0/content/1/type": want("image_url")}
	body := reqBody([]any{map[string]any{"type": "text", "text": "hello"}, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://invalid.invalid/never-fetch"}}}, false)
	if w := post(t, handler(s), body); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	s.Capabilities.ImageInput = boolPtr(false)
	if w := post(t, handler(s), body); w.Code != 400 {
		t.Fatal(w.Code)
	}
	s.Capabilities.Streaming = boolPtr(false)
	if w := post(t, handler(s), reqBody("hello", true)); w.Code != 400 {
		t.Fatal(w.Code)
	}
	s.Capabilities.Tools = boolPtr(false)
	body = []byte("{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\"tools\":[{}]}")
	if w := post(t, handler(s), body); w.Code != 400 {
		t.Fatal(w.Code)
	}
}
func TestValidationAndIsolation(t *testing.T) {
	for _, file := range []string{"examples/two-turn.json", "examples/vision.json"} {
		if _, err := loadScenario(file); err != nil {
			t.Fatal(err)
		}
	}
	s := fixture(Reply{Tools: []Tool{{ID: "c", Name: "t", Args: []string{"not-json"}}}})
	if err := s.validate(); err == nil {
		t.Fatal("invalid args accepted")
	}
	s = fixture(Reply{Text: []string{"hello"}})
	h1, h2 := handler(s), handler(s)
	for _, h := range []http.Handler{h1, h2} {
		if w := post(t, h, reqBody("hello", false)); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if w := post(t, h1, bytes.Repeat([]byte("x"), maxBody+1)); w.Code != 413 {
		t.Fatal(w.Code)
	}
	for _, path := range []string{"/readyz", "/v1/models", "/_fixture/capabilities"} {
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
	}
}
func TestNumPointer(t *testing.T) {
	root, _ := decode([]byte("{\"x/y\":[{\"~\":42}]}"))
	got, ok := pointer(root, "/x~1y/0/~0")
	if !ok || fmt.Sprint(got) != "42" {
		t.Fatal(got, ok)
	}
}

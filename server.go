package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type service struct {
	state *state
	slots chan struct{}
}

func handler(s Scenario) http.Handler {
	srv := &service{state: &state{scenario: s}, slots: make(chan struct{}, 16)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]any{"ready": true}) })
	mux.HandleFunc("GET /_fixture/state", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, srv.state.snapshot()) })
	mux.HandleFunc("GET /_fixture/capabilities", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, s.Capabilities.snapshot()) })
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"object": "list", "data": []any{map[string]any{"id": s.Model, "object": "model", "created": 0, "owned_by": "fixture"}}})
	})
	mux.HandleFunc("POST /v1/chat/completions", srv.chat)
	mux.HandleFunc("POST /v1/responses", srv.responses)
	mux.HandleFunc("POST /v1/messages", srv.anthropic)
	mux.HandleFunc("POST /v1/embeddings", srv.embeddings)
	return mux
}
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]any{"message": message, "type": "fixture_error", "code": code}})
}
func pause(ctx context.Context, d int) bool {
	if d == 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(time.Duration(d) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
func (s *service) chat(w http.ResponseWriter, r *http.Request) {
	if !enabled(s.state.scenario.Capabilities.ChatCompletions) {
		fail(w, 400, "api_disabled", "chat completions disabled")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		fail(w, 503, "capacity", "fixture at capacity")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		fail(w, 413, "body_limit", "unreadable or oversized request")
		return
	}
	decoded, err := decode(raw)
	req, ok := decoded.(map[string]any)
	if err != nil || !ok {
		fail(w, 400, "invalid_json", "expected JSON object")
		return
	}
	messages, ok := req["messages"].([]any)
	if !ok || len(messages) == 0 {
		fail(w, 400, "invalid_messages", "expected nonempty messages array")
		return
	}
	stream := false
	if v, exists := req["stream"]; exists {
		var valid bool
		stream, valid = v.(bool)
		if !valid {
			fail(w, 400, "invalid_stream", "stream must be boolean")
			return
		}
	}
	capabilities := s.state.scenario.Capabilities
	if stream && !enabled(capabilities.Streaming) {
		fail(w, 400, "stream_disabled", "streaming disabled")
		return
	}
	if err := validateMessages(req, messages, capabilities); err != "" {
		fail(w, 400, "invalid_messages", err)
		return
	}
	if stream {
		if _, ok := w.(http.Flusher); !ok {
			fail(w, 500, "stream_unavailable", "stream flushing unavailable")
			return
		}
	}
	step, n, ok := s.state.take(req, stream, "chat")
	if !ok {
		fail(w, 409, "scenario_mismatch", fmt.Sprintf("request did not match step %d", n+1))
		return
	}
	response := step.Reply
	if !pause(r.Context(), response.DelayMS) {
		return
	}
	if response.Status != 0 {
		if response.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(response.RetryAfter))
		}
		fail(w, response.Status, "synthetic_error", "scripted upstream error")
		return
	}
	usage := false
	if opts, ok := req["stream_options"].(map[string]any); ok {
		usage = opts["include_usage"] == true
	}
	if stream {
		s.sse(w, r.Context(), response, n, usage)
		return
	}
	out := s.envelope(n, false)
	message := map[string]any{"role": "assistant", "content": strings.Join(response.Text, "")}
	if len(response.Reasoning) > 0 {
		message["reasoning_content"] = strings.Join(response.Reasoning, "")
	}
	if len(response.Tools) > 0 {
		tools := make([]any, 0, len(response.Tools))
		for _, t := range response.Tools {
			tools = append(tools, map[string]any{"id": t.ID, "type": "function", "function": map[string]any{"name": t.Name, "arguments": strings.Join(t.Args, "")}})
		}
		message["tool_calls"] = tools
		if len(response.Text) == 0 {
			message["content"] = nil
		}
	}
	out["choices"] = []any{map[string]any{"index": 0, "message": message, "finish_reason": finish(response)}}
	if response.Usage != nil {
		out["usage"] = usageMap(*response.Usage)
	}
	writeJSON(w, 200, out)
}

// Multimodal inputs stay opaque: validate the wire shape, never decode or fetch URLs.
func validateMessages(req map[string]any, messages []any, c Capabilities) string {
	if tools, exists := req["tools"]; exists && tools != nil {
		list, ok := tools.([]any)
		if !ok {
			return "tools must be an array"
		}
		if len(list) > 0 && !enabled(c.Tools) {
			return "tools disabled"
		}
	}
	for _, value := range messages {
		msg, ok := value.(map[string]any)
		if !ok {
			return "invalid message object"
		}
		role, ok := msg["role"].(string)
		if !ok || role == "" {
			return "message role required"
		}
		if !enabled(c.Tools) && (role == "tool" || msg["tool_calls"] != nil) {
			return "tools disabled"
		}
		switch content := msg["content"].(type) {
		case nil, string:
		case []any:
			for _, item := range content {
				part, ok := item.(map[string]any)
				if !ok {
					return "invalid content part"
				}
				switch part["type"] {
				case "text":
					if _, ok := part["text"].(string); !ok {
						return "text part requires text"
					}
				case "image_url":
					if !enabled(c.ImageInput) {
						return "image input disabled"
					}
					image, ok := part["image_url"].(map[string]any)
					if !ok {
						return "image_url part requires object"
					}
					url, ok := image["url"].(string)
					if !ok || url == "" {
						return "image_url requires URL"
					}
					if !(strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "data:image/")) {
						return "unsupported image URL shape"
					}
				default:
					return "unsupported content type"
				}
			}
		default:
			return "unsupported message content"
		}
	}
	return ""
}
func finish(r Reply) string {
	if r.Finish != "" {
		return r.Finish
	}
	if len(r.Tools) > 0 {
		return "tool_calls"
	}
	return "stop"
}
func usageMap(u Usage) map[string]int {
	return map[string]int{"prompt_tokens": u.Prompt, "completion_tokens": u.Completion, "total_tokens": u.Prompt + u.Completion}
}
func (s *service) envelope(i int, stream bool) map[string]any {
	object := "chat.completion"
	if stream {
		object += ".chunk"
	}
	return map[string]any{"id": fmt.Sprintf("chatcmpl-fixture-%d", i+1), "object": object, "created": 0, "model": s.state.scenario.Model}
}
func (s *service) sse(w http.ResponseWriter, ctx context.Context, r Reply, n int, includeUsage bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	f := w.(http.Flusher)
	send := func(delta map[string]any, reason any) bool {
		if !pause(ctx, r.ChunkDelayMS) {
			return false
		}
		m := s.envelope(n, true)
		m["choices"] = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": reason}}
		if includeUsage {
			m["usage"] = nil
		}
		return sseFrame(w, f, m)
	}
	if !send(map[string]any{"role": "assistant", "content": ""}, nil) {
		return
	}
	for _, t := range r.Reasoning {
		if !send(map[string]any{"reasoning_content": t}, nil) {
			return
		}
	}
	for _, t := range r.Text {
		if !send(map[string]any{"content": t}, nil) {
			return
		}
	}
	for i, t := range r.Tools {
		if !send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": t.ID, "type": "function", "function": map[string]any{"name": t.Name, "arguments": ""}}}}, nil) {
			return
		}
		for _, part := range t.Args {
			if !send(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": map[string]string{"arguments": part}}}}, nil) {
				return
			}
		}
	}
	if r.Fault == "eof" {
		return
	} // HTTP closes normally, but protocol is truncated.
	if r.Fault == "hang" {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		return
	}
	if !send(map[string]any{}, finish(r)) {
		return
	}
	if includeUsage && r.Usage != nil {
		m := s.envelope(n, true)
		m["choices"] = []any{}
		m["usage"] = usageMap(*r.Usage)
		if !sseFrame(w, f, m) {
			return
		}
	}
	if _, err := io.WriteString(w, "data: [DONE]\n\n"); err == nil {
		f.Flush()
	}
}
func sseFrame(w io.Writer, f http.Flusher, value any) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	if _, err = fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return false
	}
	f.Flush()
	return true
}

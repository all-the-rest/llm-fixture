package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type obj = map[string]any
type reject func(http.ResponseWriter, int, string, string)

func anthropicFail(w http.ResponseWriter, status int, code, message string) {
	kind := "invalid_request_error"
	switch status {
	case 401:
		kind = "authentication_error"
	case 403:
		kind = "permission_error"
	case 404:
		kind = "not_found_error"
	case 429:
		kind = "rate_limit_error"
	case 529:
		kind = "overloaded_error"
	default:
		if status >= 500 {
			kind = "api_error"
		}
	}
	writeJSON(w, status, obj{"type": "error", "error": obj{"type": kind, "message": message}})
}
func readObject(w http.ResponseWriter, r *http.Request, errFn reject) (obj, bool) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		errFn(w, 413, "body_limit", "unreadable or oversized request")
		return nil, false
	}
	v, err := decode(data)
	req, ok := v.(map[string]any)
	if err != nil || !ok {
		errFn(w, 400, "invalid_json", "expected JSON object")
		return nil, false
	}
	return req, true
}
func (s *service) reserveSlot(w http.ResponseWriter, errFn reject) bool {
	select {
	case s.slots <- struct{}{}:
		return true
	default:
		errFn(w, 503, "capacity", "fixture at capacity")
		return false
	}
}
func (s *service) takeReply(w http.ResponseWriter, r *http.Request, req obj, stream bool, api string, errFn reject) (Reply, int, bool) {
	if stream {
		if !enabled(s.state.scenario.Capabilities.Streaming) {
			errFn(w, 400, "stream_disabled", "streaming disabled")
			return Reply{}, 0, false
		}
		if _, ok := w.(http.Flusher); !ok {
			errFn(w, 500, "stream_unavailable", "stream flushing unavailable")
			return Reply{}, 0, false
		}
	}
	step, n, ok := s.state.take(req, stream, api)
	if !ok {
		errFn(w, 409, "scenario_mismatch", fmt.Sprintf("request did not match step %d", n+1))
		return Reply{}, 0, false
	}
	rr := step.Reply
	if !pause(r.Context(), rr.DelayMS) {
		return Reply{}, 0, false
	}
	if rr.Status != 0 {
		if rr.RetryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(rr.RetryAfter))
		}
		errFn(w, rr.Status, "synthetic_error", "scripted upstream error")
		return Reply{}, 0, false
	}
	return rr, n, true
}
func streamOption(req obj) (bool, bool) {
	v, exists := req["stream"]
	if !exists {
		return false, true
	}
	b, ok := v.(bool)
	return b, ok
}
func (s *service) embeddings(w http.ResponseWriter, r *http.Request) {
	c := s.state.scenario.Capabilities
	if !enabled(c.Embeddings) {
		fail(w, 400, "api_disabled", "embeddings disabled")
		return
	}
	if !s.reserveSlot(w, fail) {
		return
	}
	defer func() { <-s.slots }()
	req, ok := readObject(w, r, fail)
	if !ok {
		return
	}
	if req["model"] != s.state.scenario.Model {
		fail(w, 400, "invalid_model", "unknown fixture model")
		return
	}
	format := req["encoding_format"]
	if format != nil && format != "float" && format != "base64" {
		fail(w, 400, "unsupported_encoding", "expected float or base64 encoding")
		return
	}
	dim := c.dimensions()
	if v := req["dimensions"]; v != nil {
		n, ok := v.(json.Number)
		if !ok {
			fail(w, 400, "invalid_dimensions", "dimensions must be an integer")
			return
		}
		d, err := n.Int64()
		if err != nil || d < 1 || d > int64(dim) {
			fail(w, 400, "invalid_dimensions", "dimensions exceeds configured range")
			return
		}
		dim = int(d)
	}
	var inputs []string
	switch v := req["input"].(type) {
	case string:
		inputs = []string{v}
	case []any:
		if len(v) < 1 || len(v) > 64 {
			fail(w, 400, "batch_size", "batch must contain 1–64 strings")
			return
		}
		for _, e := range v {
			str, ok := e.(string)
			if !ok {
				fail(w, 400, "invalid_input", "only string inputs supported")
				return
			}
			inputs = append(inputs, str)
		}
	default:
		fail(w, 400, "invalid_input", "expected string or array of strings")
		return
	}
	out := make([]any, 0, len(inputs))
	for i, input := range inputs {
		digest := sha256.Sum256([]byte(input))
		vec := make([]float32, dim)
		for j := 0; j < dim; j += 8 {
			if r.Context().Err() != nil {
				return
			}
			var block [36]byte
			copy(block[:32], digest[:])
			binary.BigEndian.PutUint32(block[32:], uint32(j/8))
			hash := sha256.Sum256(block[:])
			for k := 0; k < 8 && j+k < dim; k++ {
				vec[j+k] = float32(float64(binary.BigEndian.Uint32(hash[k*4:]))/2147483647.5 - 1)
			}
		}
		var result any = vec
		if format == "base64" {
			wire := make([]byte, 4*len(vec))
			for j, f := range vec {
				binary.LittleEndian.PutUint32(wire[4*j:], math.Float32bits(f))
			}
			result = base64.StdEncoding.EncodeToString(wire)
		}
		out = append(out, obj{"object": "embedding", "index": i, "embedding": result})
	}
	writeJSON(w, 200, obj{"object": "list", "model": s.state.scenario.Model, "data": out, "usage": obj{"prompt_tokens": 0, "total_tokens": 0}})
}

// Named SSE event framing, used by Responses and Anthropic instead of chat [DONE].
func emit(w http.ResponseWriter, ctx context.Context, delay int, kind string, payload obj) bool {
	if !pause(ctx, delay) {
		return false
	}
	payload["type"] = kind
	body, err := json.Marshal(payload)
	if err != nil {
		return false
	}
	if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, body); err != nil {
		return false
	}
	return http.NewResponseController(w).Flush() == nil && ctx.Err() == nil
}
func streamHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
}
func streamFault(ctx context.Context, r Reply) bool {
	if r.Fault == "hang" {
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return r.Fault != ""
}
func counts(r Reply) (int, int) {
	if r.Usage == nil {
		return 0, 0
	}
	return r.Usage.Prompt, r.Usage.Completion
}

// Validate supported content types. Image references/data remain opaque.
func checkParts(parts []any, c Capabilities, api string) bool {
	return checkPartsDepth(parts, c, api, 0)
}
func checkPartsDepth(parts []any, c Capabilities, api string, depth int) bool {
	if depth > 16 {
		return false
	}
	for _, v := range parts {
		p, ok := v.(map[string]any)
		if !ok {
			return false
		}
		switch p["type"] {
		case "text", "input_text", "output_text":
			if _, ok := p["text"].(string); !ok {
				return false
			}
		case "image":
			if api != "anthropic" || !enabled(c.ImageInput) {
				return false
			}
			src, ok := p["source"].(map[string]any)
			if !ok {
				return false
			}
			if src["type"] == "base64" {
				if data, ok := src["data"].(string); !ok || data == "" {
					return false
				}
			} else if src["type"] == "url" {
				if v, ok := src["url"].(string); !ok || !(strings.HasPrefix(v, "http://") || strings.HasPrefix(v, "https://")) {
					return false
				}
			} else {
				return false
			}
		case "input_image":
			if api != "responses" || !enabled(c.ImageInput) {
				return false
			}
			url, ok := p["image_url"].(string)
			if !ok || !(strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "data:image/")) {
				return false
			}
		case "tool_use", "tool_result", "thinking":
			if api != "anthropic" {
				return false
			}
			if p["type"] != "thinking" && !enabled(c.Tools) {
				return false
			}
			if p["type"] == "tool_result" {
				if _, ok := p["tool_use_id"].(string); !ok {
					return false
				}
				switch content := p["content"].(type) {
				case nil, string:
				case []any:
					if !checkPartsDepth(content, c, api, depth+1) {
						return false
					}
				default:
					return false
				}
			}
			if p["type"] == "tool_use" {
				if _, ok := p["id"].(string); !ok {
					return false
				}
				if _, ok := p["name"].(string); !ok {
					return false
				}
				if _, ok := p["input"].(map[string]any); !ok {
					return false
				}
			}
		default:
			return false
		}
	}
	return true
}
func checkToolRequest(req obj, c Capabilities) bool {
	if v := req["tools"]; v != nil {
		tools, ok := v.([]any)
		return ok && (len(tools) == 0 || enabled(c.Tools))
	}
	return true
}
func (s *service) anthropic(w http.ResponseWriter, r *http.Request) {
	c := s.state.scenario.Capabilities
	if !enabled(c.Anthropic) {
		anthropicFail(w, 400, "api_disabled", "messages disabled")
		return
	}
	if !s.reserveSlot(w, anthropicFail) {
		return
	}
	defer func() { <-s.slots }()
	req, ok := readObject(w, r, anthropicFail)
	if !ok {
		return
	}
	stream, valid := streamOption(req)
	maxTokens, ok := req["max_tokens"].(json.Number)
	if !ok {
		anthropicFail(w, 400, "invalid_input", "max_tokens must be a positive integer")
		return
	}
	limit, err := maxTokens.Int64()
	if err != nil || limit < 1 || limit > 10000000 {
		anthropicFail(w, 400, "invalid_input", "max_tokens must be 1–10000000")
		return
	}
	messages, validMsg := req["messages"].([]any)
	if !valid || !validMsg || len(messages) == 0 || !checkToolRequest(req, c) {
		anthropicFail(w, 400, "invalid_input", "invalid stream, messages or tools")
		return
	}
	for _, v := range messages {
		m, ok := v.(map[string]any)
		if !ok || (m["role"] != "user" && m["role"] != "assistant") {
			anthropicFail(w, 400, "invalid_input", "invalid message")
			return
		}
		switch content := m["content"].(type) {
		case string:
		case []any:
			if !checkParts(content, c, "anthropic") {
				anthropicFail(w, 400, "invalid_input", "unsupported content part")
				return
			}
		default:
			anthropicFail(w, 400, "invalid_input", "invalid content")
			return
		}
	}
	rr, n, ok := s.takeReply(w, r, req, stream, "anthropic", anthropicFail)
	if !ok {
		return
	}
	input, output := counts(rr)
	stop := map[string]string{"stop": "end_turn", "tool_calls": "tool_use", "length": "max_tokens", "content_filter": "refusal"}[finish(rr)]
	blocks := []any{}
	if len(rr.Reasoning) > 0 {
		blocks = append(blocks, obj{"type": "thinking", "thinking": strings.Join(rr.Reasoning, ""), "signature": "fixture"})
	}
	if len(rr.Text) > 0 {
		blocks = append(blocks, obj{"type": "text", "text": strings.Join(rr.Text, "")})
	}
	for _, t := range rr.Tools {
		args, _ := decode([]byte(strings.Join(t.Args, "")))
		blocks = append(blocks, obj{"type": "tool_use", "id": t.ID, "name": t.Name, "input": args})
	}
	msg := obj{"id": fmt.Sprintf("msg_fixture_%d", n+1), "type": "message", "role": "assistant", "model": s.state.scenario.Model, "content": blocks, "stop_reason": stop, "stop_sequence": nil, "usage": obj{"input_tokens": input, "output_tokens": output}}
	if !stream {
		writeJSON(w, 200, msg)
		return
	}
	streamHeaders(w)
	event := func(k string, p obj) bool { return emit(w, r.Context(), rr.ChunkDelayMS, k, p) }
	start := obj{}
	for k, v := range msg {
		start[k] = v
	}
	start["content"] = []any{}
	start["stop_reason"] = nil
	start["usage"] = obj{"input_tokens": input, "output_tokens": 0}
	if !event("message_start", obj{"message": start}) {
		return
	}
	idx := 0
	block := func(initial obj, fragments []string, deltaType, key string, endDelta obj) bool {
		if !event("content_block_start", obj{"index": idx, "content_block": initial}) {
			return false
		}
		for _, f := range fragments {
			if !event("content_block_delta", obj{"index": idx, "delta": obj{"type": deltaType, key: f}}) {
				return false
			}
		}
		if endDelta != nil && !event("content_block_delta", obj{"index": idx, "delta": endDelta}) {
			return false
		}
		if !event("content_block_stop", obj{"index": idx}) {
			return false
		}
		idx++
		return true
	}
	if len(rr.Reasoning) > 0 && !block(obj{"type": "thinking", "thinking": "", "signature": ""}, rr.Reasoning, "thinking_delta", "thinking", obj{"type": "signature_delta", "signature": "fixture"}) {
		return
	}
	if len(rr.Text) > 0 && !block(obj{"type": "text", "text": ""}, rr.Text, "text_delta", "text", nil) {
		return
	}
	for _, t := range rr.Tools {
		if !block(obj{"type": "tool_use", "id": t.ID, "name": t.Name, "input": obj{}}, t.Args, "input_json_delta", "partial_json", nil) {
			return
		}
	}
	if streamFault(r.Context(), rr) {
		return
	}
	if !event("message_delta", obj{"delta": obj{"stop_reason": stop, "stop_sequence": nil}, "usage": obj{"output_tokens": output}}) {
		return
	}
	event("message_stop", obj{})
}

func validResponseTool(p obj, c Capabilities) bool {
	if !enabled(c.Tools) {
		return false
	}
	id, ok := p["call_id"].(string)
	if !ok || len(id) == 0 || len(id) > 128 {
		return false
	}
	if p["type"] == "function_call" {
		name, ok := p["name"].(string)
		if !ok || len(name) == 0 || len(name) > 128 {
			return false
		}
		args, ok := p["arguments"].(string)
		if !ok {
			return false
		}
		value, err := decode([]byte(args))
		_, isObj := value.(map[string]any)
		return err == nil && isObj
	}
	switch output := p["output"].(type) {
	case string:
		return true
	case []any:
		if len(output) == 0 || len(output) > 128 {
			return false
		}
		for _, raw := range output {
			part, ok := raw.(map[string]any)
			if !ok || (part["type"] != "input_text" && part["type"] != "input_image") {
				return false
			}
		}
		return checkParts(output, c, "responses")
	default:
		return false
	}
}
func (s *service) responses(w http.ResponseWriter, r *http.Request) {
	c := s.state.scenario.Capabilities
	if !enabled(c.Responses) {
		fail(w, 400, "api_disabled", "responses disabled")
		return
	}
	if !s.reserveSlot(w, fail) {
		return
	}
	defer func() { <-s.slots }()
	req, ok := readObject(w, r, fail)
	if !ok {
		return
	}
	stream, valid := streamOption(req)
	if !valid || !checkToolRequest(req, c) || req["conversation"] != nil || req["background"] == true {
		fail(w, 400, "invalid_input", "unsupported responses options")
		return
	}
	if prev := req["previous_response_id"]; prev != nil {
		id, ok := prev.(string)
		if !ok || !s.state.hasResponse(id) {
			fail(w, 400, "unknown_previous_response", "unknown or incomplete previous response")
			return
		}
	}
	switch input := req["input"].(type) {
	case string:
	case []any:
		for _, v := range input {
			p, ok := v.(map[string]any)
			if !ok {
				fail(w, 400, "invalid_input", "invalid input item")
				return
			}
			if p["type"] == "function_call_output" || p["type"] == "function_call" {
				if !validResponseTool(p, c) {
					fail(w, 400, "invalid_input", "invalid or disabled function call item")
					return
				}
				continue
			}
			if p["type"] == "reasoning" {
				continue
			}
			switch parts := p["content"].(type) {
			case string:
			case []any:
				if !checkParts(parts, c, "responses") {
					fail(w, 400, "invalid_input", "unsupported content part")
					return
				}
			default:
				fail(w, 400, "invalid_input", "invalid content")
				return
			}
		}
	default:
		fail(w, 400, "invalid_input", "input required")
		return
	}
	rr, n, ok := s.takeReply(w, r, req, stream, "responses", fail)
	if !ok {
		return
	}
	id := fmt.Sprintf("resp_%s_%d", s.state.scenario.namespace(), n+1)
	input, output := counts(rr)
	items := []obj{}
	msgID := fmt.Sprintf("msg_fixture_%d", n+1)
	if len(rr.Reasoning) > 0 {
		items = append(items, obj{"type": "reasoning", "id": "rs_" + id, "summary": []obj{{"type": "summary_text", "text": strings.Join(rr.Reasoning, "")}}})
	}
	if len(rr.Text) > 0 {
		items = append(items, obj{"type": "message", "id": msgID, "status": "completed", "role": "assistant", "content": []obj{{"type": "output_text", "text": strings.Join(rr.Text, ""), "annotations": []any{}, "logprobs": []any{}}}})
	}
	for i, t := range rr.Tools {
		items = append(items, obj{"type": "function_call", "id": fmt.Sprintf("fc_%d_%d", n+1, i), "call_id": t.ID, "name": t.Name, "arguments": strings.Join(t.Args, ""), "status": "completed"})
	}
	status := "completed"
	var incomplete any
	if finish(rr) == "length" || finish(rr) == "content_filter" {
		status = "incomplete"
		reason := "max_output_tokens"
		if finish(rr) == "content_filter" {
			reason = "content_filter"
		}
		incomplete = obj{"reason": reason}
	}
	response := obj{"id": id, "object": "response", "created_at": 0, "status": status, "model": s.state.scenario.Model, "output": items, "parallel_tool_calls": true, "tool_choice": "auto", "tools": []any{}, "previous_response_id": req["previous_response_id"], "incomplete_details": incomplete, "error": nil, "usage": obj{"input_tokens": input, "input_tokens_details": obj{"cached_tokens": 0}, "output_tokens": output, "output_tokens_details": obj{"reasoning_tokens": 0}, "total_tokens": input + output}}
	store := req["store"] != false && status == "completed"
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		s.state.deliverResponse(id, store, func() bool {
			if r.Context().Err() != nil {
				return false
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				return false
			}
			return http.NewResponseController(w).Flush() == nil && r.Context().Err() == nil
		})
		return
	}
	streamHeaders(w)
	seq := 0
	event := func(k string, p obj) bool {
		p["sequence_number"] = seq
		seq++
		return emit(w, r.Context(), rr.ChunkDelayMS, k, p)
	}
	start := obj{}
	for k, v := range response {
		start[k] = v
	}
	start["status"] = "in_progress"
	start["output"] = []any{}
	start["usage"] = nil
	if !event("response.created", obj{"response": start}) || !event("response.in_progress", obj{"response": start}) {
		return
	}
	toolIndex := 0
	for i, item := range items {
		added := obj{}
		for k, v := range item {
			added[k] = v
		}
		switch item["type"] {
		case "message":
			added["content"] = []any{}
			added["status"] = "in_progress"
			part := obj{"type": "output_text", "text": "", "annotations": []any{}, "logprobs": []any{}}
			if !event("response.output_item.added", obj{"output_index": i, "item": added}) || !event("response.content_part.added", obj{"output_index": i, "item_id": item["id"], "content_index": 0, "part": part}) {
				return
			}
			for _, t := range rr.Text {
				if !event("response.output_text.delta", obj{"output_index": i, "item_id": item["id"], "content_index": 0, "delta": t, "logprobs": []any{}}) {
					return
				}
			}
			if !event("response.output_text.done", obj{"output_index": i, "item_id": item["id"], "content_index": 0, "text": strings.Join(rr.Text, ""), "logprobs": []any{}}) || !event("response.content_part.done", obj{"output_index": i, "item_id": item["id"], "content_index": 0, "part": item["content"].([]obj)[0]}) {
				return
			}
		case "function_call":
			added["arguments"] = ""
			added["status"] = "in_progress"
			if !event("response.output_item.added", obj{"output_index": i, "item": added}) {
				return
			}
			for _, fragment := range rr.Tools[toolIndex].Args {
				if !event("response.function_call_arguments.delta", obj{"output_index": i, "item_id": item["id"], "delta": fragment}) {
					return
				}
			}
			toolIndex++
			if !event("response.function_call_arguments.done", obj{"output_index": i, "item_id": item["id"], "arguments": item["arguments"]}) {
				return
			}
		case "reasoning":
			added["summary"] = []any{}
			if !event("response.output_item.added", obj{"output_index": i, "item": added}) {
				return
			}
			if !event("response.reasoning_summary_part.added", obj{"output_index": i, "item_id": item["id"], "summary_index": 0, "part": obj{"type": "summary_text", "text": ""}}) {
				return
			}
			for _, fragment := range rr.Reasoning {
				if !event("response.reasoning_summary_text.delta", obj{"output_index": i, "item_id": item["id"], "summary_index": 0, "delta": fragment}) {
					return
				}
			}
			if !event("response.reasoning_summary_text.done", obj{"output_index": i, "item_id": item["id"], "summary_index": 0, "text": strings.Join(rr.Reasoning, "")}) || !event("response.reasoning_summary_part.done", obj{"output_index": i, "item_id": item["id"], "summary_index": 0, "part": item["summary"].([]obj)[0]}) {
				return
			}
		}
		if !event("response.output_item.done", obj{"output_index": i, "item": item}) {
			return
		}
	}
	if streamFault(r.Context(), rr) {
		return
	}
	// The terminal delay occurs before attempting delivery, not while holding
	// the completed-ID lock: a concurrent continuation cannot observe an
	// ID that has not been successfully sent.
	if !pause(r.Context(), rr.ChunkDelayMS) {
		return
	}
	s.state.deliverResponse(id, store, func() bool {
		return emit(w, r.Context(), 0, "response."+status, obj{"response": response, "sequence_number": seq})
	})
}

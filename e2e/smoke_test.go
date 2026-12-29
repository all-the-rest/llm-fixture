package e2e

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Deliberately use raw HTTP, not the fixture's implementation or a provider SDK.
var client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}

func request(t *testing.T, base, path, body string, status int) (string, string) {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	req, err := http.NewRequest(method, base+path, strings.NewReader(body))
	if err != nil { t.Fatal(err) }
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer fixture-only")
	req.Header.Set("x-api-key", "fixture-only")
	req.Header.Set("anthropic-version", "2023-06-01")
	res, err := client.Do(req)
	if err != nil { t.Fatal(err) }
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil { t.Fatal(err) }
	if res.StatusCode != status { t.Fatalf("%s: status=%d want=%d body=%s", path, res.StatusCode, status, b) }
	return string(b), res.Header.Get("Content-Type")
}

func contains(t *testing.T, body string, wanted ...string) {
	t.Helper()
	for _, s := range wanted {
		if !strings.Contains(body, s) { t.Fatalf("missing %q in %s", s, body) }
	}
}
func absent(t *testing.T, body string, forbidden ...string) {
	t.Helper()
	for _, s := range forbidden {
		if strings.Contains(body, s) { t.Fatalf("unexpected %q in %s", s, body) }
	}
}

func ready(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(25*time.Second)
	probe := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	for time.Now().Before(deadline) {
		res, err := probe.Get(base+"/readyz")
		if err == nil {
			data, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.StatusCode == 200 && strings.Contains(string(data), "\"ready\":true") { return }
		}
		time.Sleep(250*time.Millisecond)
	}
	t.Fatalf("fixture at %s did not become ready", base)
}

func TestContainerWire(t *testing.T) {
	if os.Getenv("FIXTURE_CONTAINER_SMOKE") != "1" {
		t.Skip("run with the isolated container smoke workflow")
	}
	base, disabled := "http://fixture-all:8080", "http://fixture-disabled:8080"
	ready(t, base)
	ready(t, disabled)
	models, _ := request(t, base, "/v1/models", "", 200)
	contains(t, models, "\"id\":\"fixture\"")
	caps, _ := request(t, base, "/_fixture/capabilities", "", 200)
	contains(t, caps, "\"imageInput\":true", "\"embeddingDimensions\":12", "\"responses\":true")
	chat := "/v1/chat/completions"
	resp := "/v1/responses"
	anth := "/v1/messages"
	emb := "/v1/embeddings"

	t.Run("chat JSON and streamed tool arguments", func(t *testing.T) {
		body, _ := request(t, base, chat, "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}", 200)
		contains(t, body, "\"content\":\"hello world\"", "\"total_tokens\":6", "\"finish_reason\":\"stop\"")
		wire, mime := request(t, base, chat, "{\"model\":\"fixture\",\"stream\":true,\"stream_options\":{\"include_usage\":true},\"messages\":[{\"role\":\"user\",\"content\":\"lookup\"}]}", 200)
		if mime != "text/event-stream" { t.Fatal(mime) }
		var args, finish string
		var usage, done bool
		for _, line := range strings.Split(wire, "\n") {
			if line == "data: [DONE]" { done = true; continue }
			if !strings.HasPrefix(line, "data: ") { continue }
			var frame struct {
				Choices []struct {
					FinishReason *string `json:"finish_reason"`
					Delta struct {
						ToolCalls []struct { Function struct { Arguments string } } `json:"tool_calls"`
					}
				}
				Usage *struct { Total int `json:"total_tokens"` }
			}
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil { t.Fatal(err) }
			if frame.Usage != nil && frame.Usage.Total == 7 { usage = true }
			for _, c := range frame.Choices {
				if c.FinishReason != nil { finish = *c.FinishReason }
				for _, tool := range c.Delta.ToolCalls { args += tool.Function.Arguments }
			}
		}
		if args != "{\"a\":1}" || finish != "tool_calls" || !usage || !done { t.Fatal(wire) }
		result, _ := request(t, base, chat, "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"lookup\"},{\"role\":\"assistant\",\"tool_calls\":[{\"id\":\"call_chat\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{\\\"a\\\":1}\"}}]},{\"role\":\"tool\",\"tool_call_id\":\"call_chat\",\"content\":\"synthetic\"}]}", 200)
		contains(t, result, "\"content\":\"chat result\"")
	})

	t.Run("Responses completion and continuation", func(t *testing.T) {
		unknown, _ := request(t, base, resp, "{\"model\":\"fixture\",\"previous_response_id\":\"unknown\",\"input\":\"follow up\"}", 400)
		contains(t, unknown, "unknown_previous_response")
		first, _ := request(t, base, resp, "{\"model\":\"fixture\",\"input\":\"hello\"}", 200)
		contains(t, first, "\"id\":\"resp_smoke_4\"", "\"text\":\"response first\"")
		follow, mime := request(t, base, resp, "{\"model\":\"fixture\",\"stream\":true,\"previous_response_id\":\"resp_smoke_4\",\"input\":\"follow up\"}", 200)
		if mime != "text/event-stream" { t.Fatal(mime) }
		contains(t, follow, "event: response.created", "event: response.function_call_arguments.delta", "\"call_id\":\"call_response\"", "event: response.completed")
		absent(t, follow, "[DONE]")
		discard, _ := request(t, base, resp, "{\"model\":\"fixture\",\"input\":\"no store\",\"store\":false}", 200)
		contains(t, discard, "\"id\":\"resp_smoke_6\"")
		noStore, _ := request(t, base, resp, "{\"model\":\"fixture\",\"input\":\"follow up\",\"previous_response_id\":\"resp_smoke_6\"}", 400)
		contains(t, noStore, "unknown_previous_response")
		partial, _ := request(t, base, resp, "{\"model\":\"fixture\",\"input\":\"truncate\",\"stream\":true}", 200)
		contains(t, partial, "\"id\":\"resp_smoke_7\"", "partial")
		absent(t, partial, "event: response.completed", "[DONE]")
		truncated, _ := request(t, base, resp, "{\"model\":\"fixture\",\"input\":\"follow up\",\"previous_response_id\":\"resp_smoke_7\"}", 400)
		contains(t, truncated, "unknown_previous_response")
	})

	t.Run("Anthropic tool use and result", func(t *testing.T) {
		request(t, base, anth, "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}", 400)
		tool, mime := request(t, base, anth, "{\"model\":\"fixture\",\"max_tokens\":100,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}", 200)
		if mime != "text/event-stream" { t.Fatal(mime) }
		contains(t, tool, "event: message_start", "event: content_block_start", "\"type\":\"input_json_delta\"", "\"stop_reason\":\"tool_use\"", "event: message_stop")
		absent(t, tool, "[DONE]")
		result, _ := request(t, base, anth, "{\"model\":\"fixture\",\"max_tokens\":100,\"messages\":[{\"role\":\"assistant\",\"content\":[{\"type\":\"tool_use\",\"id\":\"toolu_smoke\",\"name\":\"lookup\",\"input\":{\"a\":1}}]},{\"role\":\"user\",\"content\":[{\"type\":\"tool_result\",\"tool_use_id\":\"toolu_smoke\",\"content\":\"synthetic\"}]}]}", 200)
		contains(t, result, "\"text\":\"anthropic result\"")
	})

	t.Run("deterministic embeddings across encoding formats", func(t *testing.T) {
		body, _ := request(t, base, emb, "{\"model\":\"fixture\",\"input\":[\"same\",\"same\",\"different\"],\"dimensions\":6}", 200)
		var a struct { Data []struct { Embedding []float32 } }
		if err := json.Unmarshal([]byte(body), &a); err != nil { t.Fatal(err) }
		if len(a.Data)!=3 || len(a.Data[0].Embedding)!=6 || !reflect.DeepEqual(a.Data[0].Embedding,a.Data[1].Embedding) || reflect.DeepEqual(a.Data[0].Embedding,a.Data[2].Embedding) { t.Fatal(body) }
		encoded, _ := request(t, base, emb, "{\"model\":\"fixture\",\"input\":\"same\",\"dimensions\":6,\"encoding_format\":\"base64\"}", 200)
		var b struct { Data []struct { Embedding string } }
		if err := json.Unmarshal([]byte(encoded), &b); err != nil || len(b.Data)!=1 { t.Fatal(encoded,err) }
		raw, err := base64.StdEncoding.DecodeString(b.Data[0].Embedding)
		if err != nil || len(raw)!=24 { t.Fatal("base64",err) }
		for i, f := range a.Data[0].Embedding {
			if math.Float32bits(f)!=binary.LittleEndian.Uint32(raw[4*i:]) { t.Fatal("float encoding mismatch") }
		}
		request(t, base, emb, "{\"model\":\"fixture\",\"input\":\"same\",\"dimensions\":13}", 400)
	})

	t.Run("opaque image and disabled startup capabilities", func(t *testing.T) {
		// Reserved invalid TLD, synthetic URL, internal bridge: no fetch is possible.
		vision := "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"synthetic\"},{\"type\":\"image_url\",\"image_url\":{\"url\":\"https://invalid.invalid/never-fetch\"}}]}]}"
		image, _ := request(t, base, chat, vision, 200)
		contains(t, image, "\"content\":\"opaque metadata\"")
		otherCaps, _ := request(t, disabled, "/_fixture/capabilities", "", 200)
		contains(t, otherCaps, "\"imageInput\":false", "\"streaming\":false", "\"tools\":false", "\"responses\":false", "\"anthropic\":false", "\"embeddings\":false")
		request(t, disabled, chat, vision, 400)
		request(t, disabled, chat, "{\"model\":\"fixture\",\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}", 400)
		request(t, disabled, chat, "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}],\"tools\":[{}]}", 400)
		for _, endpoint := range []string{resp, anth, emb} { request(t, disabled, endpoint, "{}", 400) }
		plain, _ := request(t, disabled, chat, "{\"model\":\"fixture\",\"messages\":[{\"role\":\"user\",\"content\":\"hello\"}]}", 200)
		contains(t, plain, "\"content\":\"plain only\"")
	})
	for _, item := range []struct{ base string; consumed int }{{base,10},{disabled,1}} {
		state,_ := request(t,item.base,"/_fixture/state","",200)
		contains(t,state,fmt.Sprintf("\"consumed\":%d",item.consumed),"\"remaining\":0","\"mismatches\":0")
	}
}

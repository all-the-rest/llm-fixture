"""Loopback-only Anthropic progressive thinking/tool fixture vs Go; no tool execution."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import urllib.request
from smoke import port

SCENARIO = {
    "version": 1, "model": "fixture", "steps": [
        {"api": "anthropic", "name": "think-and-tool", "match": {"/messages/0/content/0/text": "Check the weather", "/stream": True},
         "reply": {"reasoning": ["Checking ", "fixture"], "text": ["Let me ", "check."],
                   "tools": [{"id": "call_weather", "name": "lookup", "args": ['{"city":', '"Linz"}']}],
                   "usage": {"prompt": 10, "completion": 8}, "chunkDelayMS": 200}},
        {"api": "anthropic", "name": "tool-result", "match": {"/messages/2/content/0/type": "tool_result", "/messages/2/content/0/tool_use_id": "call_weather", "/messages/2/content/0/content": "Cloudy"},
         "reply": {"text": ["It is ", "cloudy."], "usage": {"prompt": 22, "completion": 4}}},
    ],
}
OPENER = urllib.request.build_opener(urllib.request.ProxyHandler({}))

def request(base, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    return OPENER.open(urllib.request.Request(base + path, data=data, headers={"Content-Type": "application/json"}), timeout=10)

def fetch(base, path, body=None):
    with request(base, path, body) as response:
        return json.load(response)

def run(binary, scenario_file):
    p = port(); base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"server exited {process.returncode}: {process.stderr.read().decode()}")
                try:
                    fetch(base, "/readyz"); break
                except OSError:
                    time.sleep(.1)
            else:
                raise RuntimeError("local fixture readiness timeout")
            tools = [{"name": "lookup", "description": "Synthetic only", "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}}}]
            user = {"role": "user", "content": [{"type": "text", "text": "Check the weather"}]}
            body = {"model": "fixture", "max_tokens": 30, "stream": True, "messages": [user], "tools": tools}
            seen, times = [], []
            event_name = None
            with request(base, "/v1/messages", body) as response:
                assert response.headers.get_content_type() == "text/event-stream"
                for line in response:
                    if line.startswith(b"event: "):
                        event_name = line[7:].decode().strip()
                    elif line.startswith(b"data: "):
                        event = json.loads(line[6:]); assert event_name == event["type"]
                        seen.append(event); times.append(time.monotonic())
                        if len(seen) == 2:
                            assert times[1] - times[0] >= .10, times[1] - times[0]
                            assert fetch(base, "/_fixture/state") == {"consumed": 1, "remaining": 1, "mismatches": 0}
            assert seen[0]["type"] == "message_start" and seen[-1]["type"] == "message_stop"
            assert seen[0]["message"]["usage"] == {"input_tokens": 10, "output_tokens": 0}
            deltas = [e["delta"] for e in seen if e["type"] == "content_block_delta"]
            thinking = "".join(d["thinking"] for d in deltas if d["type"] == "thinking_delta")
            text = "".join(d["text"] for d in deltas if d["type"] == "text_delta")
            signature = [d["signature"] for d in deltas if d["type"] == "signature_delta"]
            args = "".join(d["partial_json"] for d in deltas if d["type"] == "input_json_delta")
            starts = [e["content_block"] for e in seen if e["type"] == "content_block_start"]
            assert thinking == "Checking fixture" and signature == ["fixture"] and text == "Let me check."
            assert starts[-1] == {"type": "tool_use", "id": "call_weather", "name": "lookup", "input": {}}
            assert json.loads(args) == {"city": "Linz"}
            assert seen[-2] == {"type": "message_delta", "delta": {"stop_reason": "tool_use", "stop_sequence": None}, "usage": {"output_tokens": 8}}
            assistant = {"role": "assistant", "content": [{"type": "thinking", "thinking": thinking, "signature": signature[0]}, {"type": "text", "text": text}, {"type": "tool_use", "id": "call_weather", "name": "lookup", "input": json.loads(args)}]}
            result = {"role": "user", "content": [{"type": "tool_result", "tool_use_id": "call_weather", "content": "Cloudy"}]}
            answer = fetch(base, "/v1/messages", {"model": "fixture", "max_tokens": 30, "messages": [user, assistant, result], "tools": tools})
            assert answer["content"] == [{"type": "text", "text": "It is cloudy."}]
            assert answer["stop_reason"] == "end_turn" and answer["usage"] == {"input_tokens": 22, "output_tokens": 4}
            state = fetch(base, "/_fixture/state")
            assert state == {"consumed": 2, "remaining": 0, "mismatches": 0}
            return seen, answer, state
        finally:
            process.terminate()
            try: process.wait(timeout=5)
            except subprocess.TimeoutExpired: process.kill(); process.wait()

if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-anthropic-smoke-") as tmp:
        path = Path(tmp) / "scenario.json"; path.write_text(json.dumps(SCENARIO))
        candidate = run(Path(sys.argv[1]).resolve(strict=True), path)
        if len(sys.argv) > 2:
            reference = run(Path(sys.argv[2]).resolve(strict=True), path)
            assert candidate == reference, (candidate, reference)
    print("PASS progressive Anthropic thinking/tool frames, follow-up, and deterministic state")

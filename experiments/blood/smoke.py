"""Loopback-only ordinary synthetic contract; optional Go reference comparison."""
import contextlib
import json
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

SCENARIO = {
    "version": 1,
    "model": "fixture",
    "steps": [
        {"api": "chat", "name": "chat-json", "match": {"/messages/0/content": "Hello"}, "reply": {"text": ["first ", "answer"], "usage": {"prompt": 4, "completion": 2}}},
        {"api": "anthropic", "name": "claude-stream", "match": {"/messages/0/content/0/text": "Second"}, "reply": {"text": ["second ", "answer"], "usage": {"prompt": 5, "completion": 3}}},
        {"api": "chat", "name": "chat-stream", "match": {"/messages/0/content": "Third"}, "reply": {"text": ["third ", "answer"], "usage": {"prompt": 7, "completion": 2}}},
        {"api": "anthropic", "name": "claude-json", "match": {"/messages/0/content/0/text": "Fourth"}, "reply": {"text": ["fourth ", "answer"], "usage": {"prompt": 6, "completion": 2}}},
    ],
}

def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]

def fetch(base, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers={"Content-Type": "application/json"})
    with urllib.request.urlopen(request, timeout=3) as response:
        return response.read().decode()

def events(text):
    return [json.loads(line[6:]) for line in text.splitlines() if line.startswith("data: ") and line[6:] != "[DONE]"]

def run(binary, scenario_file):
    p = port()
    base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"server exited {process.returncode}: {process.stderr.read().decode()}")
                try:
                    fetch(base, "/readyz")
                    break
                except OSError:
                    time.sleep(.1)
            else:
                raise RuntimeError("local fixture readiness timeout")
            models = json.loads(fetch(base, "/v1/models"))
            assert models["data"][0]["id"] == "fixture"
            chat = json.loads(fetch(base, "/v1/chat/completions", {"model": "fixture", "messages": [{"role": "user", "content": "Hello"}]}))
            claude_frame = events(fetch(base, "/v1/messages", {"model": "fixture", "stream": True, "max_tokens": 10, "messages": [{"role": "user", "content": [{"type": "text", "text": "Second"}]}]}))
            chat_stream = fetch(base, "/v1/chat/completions", {"model": "fixture", "stream": True, "stream_options": {"include_usage": True}, "messages": [{"role": "user", "content": "Third"}]})
            assert "[DONE]" in chat_stream
            chat_frame = events(chat_stream)
            claude = json.loads(fetch(base, "/v1/messages", {"model": "fixture", "max_tokens": 10, "messages": [{"role": "user", "content": [{"type": "text", "text": "Fourth"}]}]}))
            state = json.loads(fetch(base, "/_fixture/state"))
            assert state == {"consumed": 4, "remaining": 0, "mismatches": 0}, state
            result = {
                "chat": chat["choices"][0]["message"]["content"],
                "chat_usage": chat["usage"],
                "claude_stream": "".join(e["delta"]["text"] for e in claude_frame if e.get("type") == "content_block_delta"),
                "claude_stop": claude_frame[-1]["type"],
                "chat_stream": "".join(c["delta"].get("content", "") for e in chat_frame for c in e["choices"]),
                "chat_stream_usage": chat_frame[-1]["usage"],
                "claude": claude["content"][0]["text"],
                "claude_usage": claude["usage"],
                "state": state,
            }
            assert result["chat"] == "first answer" and result["claude_stream"] == "second answer" and result["chat_stream"] == "third answer" and result["claude"] == "fourth answer" and result["claude_stop"] == "message_stop", result
            return result
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()

if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-blood-smoke-") as tmp:
        scenario = Path(tmp) / "scenario.json"
        scenario.write_text(json.dumps(SCENARIO))
        result = run(Path(sys.argv[1]).resolve(strict=True), scenario)
        if len(sys.argv) > 2:
            reference = run(Path(sys.argv[2]).resolve(strict=True), scenario)
            assert result == reference, (result, reference)
            print("PASS: native Blood and Go agree on ordinary text, usage, SSE frames, and state")
        else:
            print("PASS: native Blood ordinary text, usage, SSE frames, and state")

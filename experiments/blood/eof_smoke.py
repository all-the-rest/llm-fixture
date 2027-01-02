"""Compare intentional fixture SSE EOF with Go over loopback HTTP."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import urllib.error
from anthropic_tools_smoke import fetch, request
from smoke import port

REPLY = {"text": ["syn", "thetic"], "reasoning": ["fixture"], "usage": {"prompt": 2, "completion": 3},
         "fault": "eof", "chunkDelayMS": 80}
SCENARIO = {"version": 1, "model": "fixture", "steps": [
    {"api": "chat", "name": "chat-eof", "match": {"/messages/0/content": "chat"}, "reply": REPLY},
    {"api": "anthropic", "name": "anth-eof", "match": {"/messages/0/content": "anth"}, "reply": REPLY},
    {"api": "responses", "name": "responses-eof", "match": {"/input": "responses"}, "reply": REPLY},
    {"api": "chat", "name": "ordinary", "match": {"/messages/0/content": "ordinary"}, "reply": {"text": ["ok"]}},
]}
CASES = [
    ("/v1/chat/completions", {"model": "fixture", "messages": [{"role": "user", "content": "chat"}],
                             "stream_options": {"include_usage": True}}),
    ("/v1/messages", {"model": "fixture", "max_tokens": 10, "messages": [{"role": "user", "content": "anth"}]}),
    ("/v1/responses", {"model": "fixture", "store": False, "input": "responses"}),
]


def frames(base, path, body):
    seen = []
    times = []
    kind = None
    with request(base, path, {**body, "stream": True}) as response:
        assert response.headers.get_content_type() == "text/event-stream"
        for line in response:
            if line.startswith(b"event: "):
                kind = line[7:].decode().strip()
            elif line.startswith(b"data: "):
                assert line[6:].strip() != b"[DONE]", "unexpected chat terminal marker"
                data = json.loads(line[6:])
                if kind:
                    assert kind == data["type"]
                seen.append((kind, data))
                times.append(time.monotonic())
    assert len(seen) > 2 and times[1] - times[0] >= .035, times
    return seen


def run(binary, scenario_file):
    p = port()
    base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"],
                          stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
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
            outputs = []
            for index, (path, body) in enumerate(CASES):
                try:
                    fetch(base, path, {**body, "stream": False})
                    raise AssertionError("non-streaming request consumed fault script")
                except urllib.error.HTTPError as error:
                    assert error.code == 409
                    json.load(error)
                assert fetch(base, "/_fixture/state") == {
                    "consumed": index, "remaining": 4-index, "mismatches": index+1
                }
                frames_seen = frames(base, path, body)
                events = [data for _, data in frames_seen]
                if index == 0:
                    assert all(e["choices"][0]["finish_reason"] is None and e["usage"] is None for e in events)
                    assert "".join(e["choices"][0]["delta"].get("content", "") for e in events) == "synthetic"
                elif index == 1:
                    assert {e["type"] for e in events}.isdisjoint({"message_delta", "message_stop"})
                    assert "".join(e["delta"].get("text", "") for e in events if e["type"] == "content_block_delta") == "synthetic"
                else:
                    assert {e["type"] for e in events}.isdisjoint({"response.completed", "response.incomplete"})
                    assert [e["sequence_number"] for e in events] == list(range(len(events)))
                    assert "".join(e["delta"] for e in events if e["type"] == "response.output_text.delta") == "synthetic"
                outputs.append(frames_seen)
                assert fetch(base, "/_fixture/state") == {
                    "consumed": index+1, "remaining": 3-index, "mismatches": index+1
                }
            ordinary = fetch(base, "/v1/chat/completions", {
                "model": "fixture", "messages": [{"role": "user", "content": "ordinary"}]
            })
            assert ordinary["choices"][0]["message"]["content"] == "ok"
            assert fetch(base, "/_fixture/state") == {"consumed": 4, "remaining": 0, "mismatches": 3}
            return outputs, ordinary
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-eof-smoke-") as tmp:
        path = Path(tmp) / "scenario.json"
        path.write_text(json.dumps(SCENARIO))
        candidate = run(Path(sys.argv[1]).resolve(strict=True), path)
        if len(sys.argv) > 2:
            assert candidate == run(Path(sys.argv[2]).resolve(strict=True), path)
    print("PASS intentional EOF, exact protocol frames, nonstream mismatch and next-step state")

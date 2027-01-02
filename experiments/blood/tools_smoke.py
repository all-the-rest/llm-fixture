"""Actual loopback SSE timing and tool-frame comparison; never executes a tool."""
import json
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path
from smoke import port, fetch

def run(binary, scenario_file):
    p = port()
    base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"server exited {process.returncode}")
                try:
                    fetch(base, "/readyz")
                    break
                except OSError:
                    time.sleep(.1)
            else:
                raise RuntimeError("readiness timeout")
            request = {"model": "fixture", "stream": True, "stream_options": {"include_usage": True}, "messages": [{"role": "user", "content": "Check the weather"}]}
            req = urllib.request.Request(base + "/v1/chat/completions", data=json.dumps(request).encode(), headers={"Content-Type": "application/json"})
            seen, times = [], []
            done = False
            with urllib.request.urlopen(req, timeout=10) as response:
                for line in response:
                    if not line.startswith(b"data: "):
                        continue
                    raw = line[6:].strip()
                    if raw == b"[DONE]":
                        done = True
                        break
                    seen.append(json.loads(raw))
                    times.append(time.monotonic())
                    if len(seen) == 2:
                        assert times[1] - times[0] >= .10, (times[1] - times[0], seen)
                        assert json.loads(fetch(base, "/_fixture/state")) == {"consumed": 1, "remaining": 1, "mismatches": 0}
            assert done and seen[0]["choices"][0]["delta"]["role"] == "assistant"
            deltas = [choice["delta"] for ev in seen for choice in ev["choices"]]
            assert "".join(d.get("content", "") for d in deltas) == "Let me check."
            calls = [c for d in deltas for c in d.get("tool_calls", [])]
            assert calls[0]["id"] == "call_weather" and calls[0]["function"]["name"] == "lookup"
            args = "".join(c["function"].get("arguments", "") for c in calls)
            assert json.loads(args) == {"city": "Linz"}
            assert seen[-2]["choices"][0]["finish_reason"] == "tool_calls"
            assert seen[-1]["usage"] == {"prompt_tokens": 10, "completion_tokens": 8, "total_tokens": 18}
            follow = {"model": "fixture", "messages": [{"role": "user", "content": "Check the weather"}, {"role": "assistant", "content": "Let me check.", "tool_calls": [{"id": "call_weather", "type": "function", "function": {"name": "lookup", "arguments": args}}]}, {"role": "tool", "tool_call_id": "call_weather", "content": "Cloudy"}]}
            answer = json.loads(fetch(base, "/v1/chat/completions", follow))
            assert answer["choices"][0]["message"]["content"] == "It is cloudy."
            assert json.loads(fetch(base, "/_fixture/state")) == {"consumed": 2, "remaining": 0, "mismatches": 0}
            return seen, answer
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()

if __name__ == "__main__":
    source = Path(__file__).resolve().parents[2] / "examples/two-turn.json"
    data = json.loads(source.read_text())
    data["steps"][0]["reply"]["chunkDelayMS"] = 200
    with tempfile.TemporaryDirectory(prefix="llm-fixture-tool-smoke-") as tmp:
        path = Path(tmp) / "scenario.json"
        path.write_text(json.dumps(data))
        candidate = run(Path(sys.argv[1]).resolve(strict=True), path)
        if len(sys.argv) > 2:
            assert candidate == run(Path(sys.argv[2]).resolve(strict=True), path)
    print("PASS progressive tool-fragment fixture and follow-up")

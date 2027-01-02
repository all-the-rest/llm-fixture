"""Local-only ordinary capability gating parity against Go."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError
from anthropic_tools_smoke import request, fetch
from smoke import port

CAPS = {"streaming": False, "tools": False, "imageInput": False,
        "chatCompletions": True, "responses": False, "anthropic": False,
        "embeddings": False, "embeddingDimensions": 8}
SCENARIO = {"version": 1, "model": "fixture", "capabilities": CAPS,
            "steps": [{"api": "chat", "name": "text", "match": {"/messages/0/content": "hello"}, "reply": {"text": ["ok"]}}]}

def exercise(binary, path):
    p = port(); base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(path), "-listen", f"127.0.0.1:{p}"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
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
            assert fetch(base, "/_fixture/capabilities") == CAPS
            chat = {"model": "fixture", "messages": [{"role": "user", "content": "hello"}]}
            rejected = []
            def reject(route, body, code, anth=False):
                try:
                    with request(base, route, body): pass
                except HTTPError as error:
                    with error:
                        got = json.load(error)["error"]
                        assert error.code == 400
                        assert got["type" if anth else "code"] == code
                        rejected.append((error.code, code))
                else:
                    raise AssertionError(f"request unexpectedly accepted: {route}")
                assert fetch(base, "/_fixture/state") == {"consumed": 0, "remaining": 1, "mismatches": 0}
            reject("/v1/responses", {"model": "fixture", "store": False, "input": "hello"}, "api_disabled")
            reject("/v1/messages", {**chat, "max_tokens": 8}, "invalid_request_error", True)
            reject("/v1/embeddings", {"model": "fixture", "input": "hello"}, "api_disabled")
            reject("/v1/chat/completions", {**chat, "stream": True}, "stream_disabled")
            reject("/v1/chat/completions", {**chat, "tools": [{"type": "function", "function": {"name": "lookup"}}]}, "invalid_messages")
            reject("/v1/chat/completions", {**chat, "messages": [{"role": "tool", "content": "hello", "tool_call_id": "synthetic"}]}, "invalid_messages")
            got = fetch(base, "/v1/chat/completions", {**chat, "tools": []})
            assert got["choices"][0]["message"]["content"] == "ok"
            state = fetch(base, "/_fixture/state")
            assert state == {"consumed": 1, "remaining": 0, "mismatches": 0}
            return rejected, got, state
        finally:
            process.terminate()
            try: process.wait(timeout=5)
            except subprocess.TimeoutExpired: process.kill(); process.wait()

if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-capabilities-") as tmp:
        path = Path(tmp) / "scenario.json"; path.write_text(json.dumps(SCENARIO))
        candidate = exercise(Path(sys.argv[1]).resolve(strict=True), path)
        if len(sys.argv) > 2:
            assert candidate == exercise(Path(sys.argv[2]).resolve(strict=True), path)
    print("PASS capability flags, ordinary rejected requests do not consume steps")

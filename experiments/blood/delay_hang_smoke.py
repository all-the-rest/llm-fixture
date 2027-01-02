"""Exercise body delays and client cancellation over loopback HTTP."""
from contextlib import ExitStack
import http.client
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time

from urllib.error import HTTPError

from anthropic_tools_smoke import fetch, request
from smoke import port


SCENARIO = {"version": 1, "model": "fixture", "steps": [
    {"name": "delayed", "match": {"/model": "fixture"}, "reply": {"delayMS": 400, "text": ["ok"]}},
    {"name": "error", "match": {"/model": "fixture"},
     "reply": {"delayMS": 400, "status": 429, "retryAfter": 2, "chunkDelayMS": 1000}},
    {"name": "hang", "match": {"/model": "fixture"},
     "reply": {"fault": "hang", "text": ["partial"], "delayMS": 400}},
    {"name": "empty", "match": {"/model": "fixture"}},
    *({"name": f"slot-{n}", "match": {"/model": "fixture"}, "reply": {"fault": "hang", "text": ["held"]}}
      for n in range(16)),
    {"name": "released", "match": {"/model": "fixture"}, "reply": {"text": ["released"]}},
]}


def check_slots(base, path, body):
    # Read a frame from each connection before counting it as an active Pull.
    start = time.monotonic()
    with ExitStack() as stack:
        for _ in range(16):
            # Allow the earlier timing probe's disconnect to reach the reactor.
            deadline = time.monotonic() + 3
            while True:
                try:
                    held = stack.enter_context(request(base, path, {**body, "stream": True}))
                    break
                except HTTPError as error:
                    with error:
                        assert error.code == 503 and json.load(error)["error"]["code"] == "capacity"
                    assert time.monotonic() < deadline, "previous hang still occupies a slot"
                    time.sleep(.05)
            assert b'"role":"assistant"' in held.readline()
            assert not held.readline().strip()
            assert b'"held"' in held.readline()
            assert not held.readline().strip()
        deadline = time.monotonic() + 3
        full = True
        while True:
            try:
                result = fetch(base, path, body)
            except HTTPError as error:
                with error:
                    assert error.code == 503 and json.load(error)["error"]["code"] == "capacity"
                if full:
                    held.close()
                    full = False
                assert time.monotonic() < deadline, "disconnect did not release a Pull slot"
                time.sleep(.05)
            else:
                assert not full, "admitted a seventeenth request"
                assert result["choices"][0]["message"]["content"] == "released"
                assert time.monotonic() - start < 25, "hang expiry could mask missing slot release"
                return


def run(binary, scenario_file):
    p = port()
    base = f"http://127.0.0.1:{p}"
    path = "/v1/chat/completions"
    body = {"model": "fixture", "messages": [{"role": "user", "content": "hello"}]}
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"]) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline and process.poll() is None:
                try:
                    fetch(base, "/readyz")
                    break
                except OSError:
                    time.sleep(.1)
            else:
                raise RuntimeError("fixture not ready")
            for i, status in enumerate([200, 429, 200], 1):
                conn = http.client.HTTPConnection("127.0.0.1", p, timeout=2)
                try:
                    start = time.monotonic()
                    conn.request("POST", path, json.dumps({**body, "stream": i == 3}),
                                 {"Content-Type": "application/json"})
                    while True:
                        consumed = fetch(base, "/_fixture/state")["consumed"]
                        elapsed = time.monotonic() - start
                        assert elapsed < .35, f"step {i}: reservation state arrived too late ({elapsed:.3f}s)"
                        if consumed == i:
                            break
                        time.sleep(.01)
                    with conn.getresponse() as response:
                        assert response.status == status
                        first = response.read(1)
                        assert first and time.monotonic() - start >= .35
                        assert response.getheader("X-Fixture-Delay") is None
                        if i < 3:
                            data = json.loads(first + response.read())
                            if i == 1:
                                assert data["choices"][0]["message"]["content"] == "ok"
                            else:
                                assert response.getheader("Retry-After") == "2" and "error" in data
                        else:
                            assert b'"role":"assistant"' in first + response.readline()
                            assert not response.readline().strip()
                            assert b'"partial"' in response.readline()
                            assert not response.readline().strip()
                            try:
                                response.read(1)
                            except TimeoutError:
                                pass
                            else:
                                raise AssertionError("hang ended early or emitted a terminal frame")
                finally:
                    conn.close()
            assert fetch(base, path, body)["choices"][0]["message"]["content"] == ""
            assert fetch(base, "/_fixture/state") == {"consumed": 4, "remaining": 17, "mismatches": 0}
            check_slots(base, path, body)
            assert fetch(base, "/_fixture/state") == {"consumed": 21, "remaining": 0, "mismatches": 0}
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()


if __name__ == "__main__":
    if len(sys.argv) < 2:
        raise SystemExit("usage: delay_hang_smoke.py FIXTURE [REFERENCE]")
    with tempfile.TemporaryDirectory(prefix="llm-fixture-delay-") as tmp:
        scenario = Path(tmp) / "scenario.json"
        scenario.write_text(json.dumps(SCENARIO))
        for binary in sys.argv[1:]:
            run(Path(binary).resolve(strict=True), scenario)
    print("PASS delayed bodies, reservation, hanging stream and empty follow-up")

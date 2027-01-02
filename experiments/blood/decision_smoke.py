"""Loopback-only smoke for the opt-in, inert label-only Decision fixture.

This is a Blood extension test, not Go parity or an actual model request.
"""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError
from anthropic_tools_smoke import request, fetch
from smoke import port

LABEL = 'blå "quoted"'
DECISION = {"api": "decision", "name": "label", "match": {"/state": "fixture-state"},
            "reply": {"decisionLabel": LABEL, "decisionTokens": 7}}
CHAT = {"api": "chat", "name": "chat", "match": {"/messages/0/content": "hello"},
        "reply": {"text": ["ok"]}}


def run(binary, scenario_file, enabled):
    p = port(); base = f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{p}"], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as process:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"fixture exited {process.returncode}: {process.stderr.read().decode()}")
                try:
                    fetch(base, "/readyz"); break
                except OSError:
                    time.sleep(.1)
            else:
                raise RuntimeError("local fixture readiness timeout")
            remaining = 2 if enabled else 1
            before = {"consumed": 0, "remaining": remaining, "mismatches": 0}
            assert fetch(base, "/_fixture/state") == before
            def decision(criteria):
                return {"model": "fixture", "state": "fixture-state", "questions": {"label": {"type": "choice", "criteria": criteria}}}
            def reject(body, code):
                try:
                    with request(base, "/v1/systemone", body): pass
                except HTTPError as error:
                    with error:
                        if enabled:
                            assert error.code == 400
                            assert json.load(error)["error"]["code"] == code
                        else:
                            assert error.code == 404
                else:
                    raise AssertionError("invalid decision request was accepted")
                assert fetch(base, "/_fixture/state") == before
            if enabled:
                reject(decision({"different": None}), "invalid_input")
                reject(decision({LABEL: "metadata-not-null"}), "invalid_input")
                reject({**decision({LABEL: None}), "stream": True}, "invalid_input")
                reject({**decision({LABEL: None}), "state": {"not": "a string"}}, "invalid_input")
                reject({**decision({LABEL: None}), "questions": {"label": {"type": "other", "criteria": {LABEL: None}}}}, "invalid_input")
                result = fetch(base, "/v1/systemone", decision({LABEL: None, "other": None}))
                assert result == {"answers": {"label": {"type": "choice", "choice": LABEL, "confidence": 1.0}}, "usage": {"tokens": 7}}, result
                assert fetch(base, "/_fixture/state") == {"consumed": 1, "remaining": 1, "mismatches": 0}
            else:
                reject(decision({LABEL: None}), None)
            got = fetch(base, "/v1/chat/completions", {"model": "fixture", "messages": [{"role": "user", "content": "hello"}]})
            assert got["choices"][0]["message"]["content"] == "ok"
            assert fetch(base, "/_fixture/state") == {"consumed": remaining, "remaining": 0, "mismatches": 0}
        finally:
            process.terminate()
            try: process.wait(timeout=5)
            except subprocess.TimeoutExpired: process.kill(); process.wait()


if __name__ == "__main__":
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix="llm-fixture-decision-") as tmp:
        for enabled in (False, True):
            path = Path(tmp) / "scenario.json"
            path.write_text(json.dumps({"version": 1, "model": "fixture", "capabilities": {"decision": enabled}, "steps": [DECISION, CHAT] if enabled else [CHAT]}), encoding="utf-8")
            run(binary, path, enabled)
    print("PASS opt-in inert synthetic decision JSON, usage, rejected inputs and exact state")

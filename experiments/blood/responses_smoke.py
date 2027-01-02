"""Stored and no-store Responses JSON/progressive SSE parity; local synthetic only."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
from urllib.error import HTTPError
from anthropic_tools_smoke import request, fetch
from smoke import port

SCENARIO = {"version": 1, "model": "fixture", "instance": "synthetic", "steps": [
    {"api": "responses", "name": "text", "match": {"/input": "Hello"},
     "reply": {"text": ["Hel", "lo!"], "usage": {"prompt": 3, "completion": 2}}},
    {"api": "responses", "name": "reason-and-tool", "match": {"/input/0/content/0/text": "Check weather", "/stream": True},
     "reply": {"reasoning": ["Checking ", "fixture"], "text": ["Let me ", "check."],
               "tools": [{"id": "call_weather", "name": "lookup", "args": ['{"city":', '"Linz"}']}],
               "usage": {"prompt": 10, "completion": 8}, "chunkDelayMS": 200}},
    {"api": "responses", "name": "manual-result", "match": {"/input/0/type": "function_call_output", "/input/0/call_id": "call_weather", "/input/0/output": "Cloudy"},
     "reply": {"text": ["Cloud", "y"], "finish": "length"}},
    {"api": "responses", "name": "filter", "match": {"/input": "Finish"},
     "reply": {"text": ["Partial"], "finish": "content_filter"}},
    {"api": "responses", "name": "private", "match": {"/input": "Private"},
     "reply": {"text": ["complete"]}},
    {"api": "responses", "name": "hang", "match": {"/input": "Hang"},
     "reply": {"text": ["partial"], "fault": "hang"}},
]}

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
            assert fetch(base, "/_fixture/capabilities")["responses"] is True
            common = {"model": "fixture"}
            def unknown(response_id):
                try:
                    fetch(base, "/v1/responses", {**common, "input": "Hello", "previous_response_id": response_id})
                except HTTPError as error:
                    with error:
                        assert error.code == 400
                        assert json.load(error)["error"]["code"] == "unknown_previous_response"
                else:
                    raise AssertionError("accepted an unavailable ID")
            unknown("resp_synthetic_1")
            first = fetch(base, "/v1/responses", {**common, "input": "Hello"})
            assert first["id"] == "resp_synthetic_1" and first["status"] == "completed"
            assert first["output"] == [{"type": "message", "id": "msg_fixture_1", "status": "completed", "role": "assistant", "content": [{"type": "output_text", "text": "Hello!", "annotations": [], "logprobs": []}]}]
            assert first["usage"] == {"input_tokens": 3, "input_tokens_details": {"cached_tokens": 0}, "output_tokens": 2, "output_tokens_details": {"reasoning_tokens": 0}, "total_tokens": 5}
            unknown("resp_fixture_1")
            data = {**common, "previous_response_id": first["id"], "input": [{"role": "user", "content": [{"type": "input_text", "text": "Check weather"}]}], "stream": True,
                    "tools": [{"type": "function", "name": "lookup", "description": "Synthetic only", "parameters": {"type": "object", "properties": {"city": {"type": "string"}}}}]}
            seen, times = [], []
            event_name = None
            with request(base, "/v1/responses", data) as response:
                assert response.headers.get_content_type() == "text/event-stream"
                assert response.headers["Cache-Control"] == "no-cache"
                assert response.headers["X-Accel-Buffering"] == "no"
                for line in response:
                    if line.startswith(b"event: "): event_name = line[7:].decode().strip()
                    elif line.startswith(b"data: "):
                        event = json.loads(line[6:]); assert event_name == event["type"]
                        assert event["sequence_number"] == len(seen)
                        seen.append(event); times.append(time.monotonic())
                        if len(seen) == 2:
                            unknown("resp_synthetic_2")
                            assert times[1] - times[0] >= .10, times[1]-times[0]
                            assert fetch(base, "/_fixture/state") == {"consumed": 2, "remaining": 4, "mismatches": 0}
            assert [e["type"] for e in seen[:2]] == ["response.created", "response.in_progress"]
            assert seen[0]["response"]["output"] == [] and seen[0]["response"]["usage"] is None
            assert seen[-1]["type"] == "response.completed"
            complete = seen[-1]["response"]
            assert seen[0]["response"]["previous_response_id"] == complete["previous_response_id"] == first["id"]
            assert complete["id"] == "resp_synthetic_2"
            assert complete["output"][0] == {"type": "reasoning", "id": "rs_resp_synthetic_2", "summary": [{"type": "summary_text", "text": "Checking fixture"}]}
            assert complete["output"][1]["content"][0]["text"] == "Let me check."
            assert complete["output"][2] == {"type": "function_call", "id": "fc_2_0", "call_id": "call_weather", "name": "lookup", "arguments": '{"city":"Linz"}', "status": "completed"}
            assert [e["item"] for e in seen if e["type"] == "response.output_item.done"] == complete["output"]
            assert "".join(e["delta"] for e in seen if e["type"] == "response.reasoning_summary_text.delta") == "Checking fixture"
            assert "".join(e["delta"] for e in seen if e["type"] == "response.output_text.delta") == "Let me check."
            assert json.loads("".join(e["delta"] for e in seen if e["type"] == "response.function_call_arguments.delta")) == {"city": "Linz"}
            assert complete["usage"]["total_tokens"] == 18
            # Literal synthetic response input: no actual tool execution.
            third = fetch(base, "/v1/responses", {**common, "previous_response_id": complete["id"], "input": [{"type": "function_call_output", "call_id": "call_weather", "output": "Cloudy"}]})
            assert third["status"] == "incomplete" and third["incomplete_details"] == {"reason": "max_output_tokens"}
            assert third["usage"]["total_tokens"] == 0
            unknown(third["id"])
            fourth = fetch(base, "/v1/responses", {**common, "store": False, "input": "Finish"})
            assert fourth["status"] == "incomplete" and fourth["incomplete_details"] == {"reason": "content_filter"}
            unknown(fourth["id"])
            private = fetch(base, "/v1/responses", {**common, "store": False, "input": "Private"})
            assert private["status"] == "completed" and private["id"] == "resp_synthetic_5"
            unknown(private["id"])
            with request(base, "/v1/responses", {**common, "input": "Hang", "stream": True}) as response:
                events = (json.loads(line[6:]) for line in response if line.startswith(b"data: "))
                created = next(events)
                assert created["type"] == "response.created"
                hanging_id = created["response"]["id"]
                assert hanging_id == "resp_synthetic_6"
                assert next(e for e in events if e["type"] == "response.output_text.delta")["delta"] == "partial"
                unknown(hanging_id)
            unknown(hanging_id)
            state = fetch(base, "/_fixture/state")
            assert state == {"consumed": 6, "remaining": 0, "mismatches": 0}
            return first, seen, third, fourth, private, state
        finally:
            process.terminate()
            try: process.wait(timeout=5)
            except subprocess.TimeoutExpired: process.kill(); process.wait()

if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-responses-smoke-") as tmp:
        path = Path(tmp) / "scenario.json"; path.write_text(json.dumps(SCENARIO))
        candidate = run(Path(sys.argv[1]).resolve(strict=True), path)
        if len(sys.argv) > 2:
            reference = run(Path(sys.argv[2]).resolve(strict=True), path)
            assert candidate == reference, (candidate, reference)
    print("PASS stored and no-store Responses JSON, progressive typed events, usage, incomplete reasons, deterministic state")

"""Replay only pinned synthetic consumer fixture predicates over loopback.

This is wire comparison, not a Hans or OpenChat end-to-end client test.
No fixture-issued tool calls are executed; responses are only parsed.
"""
import argparse
import hashlib
import json
from pathlib import Path
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

# Hans v0.21.0: 52989e5369e5343ed91fb7ced0e12f2abb30b35f
HANS_HASHES = {
    "openai": "edb66fbf5de2deccc76c497186c6476b8596dbabc4cf585f2dcae5c3e111fc30",
    "anthropic": "ce1e6f63a5ee0c163f3d2994f88677094742b1216817da17fb8e6570b1d5fcac",
}
# OpenChat main: 591209da83f77ab64d2c22386e9a7ecbe8ace0e8
OPENCHAT_HASH = "72b4ef891e5ba83a055757c05682603234379ccc8f2bad3b2297ce38f05cabd5"
LIMIT = 1024 * 1024


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def verified(path, digest):
    with path.open("rb") as source:
        data = source.read(LIMIT + 1)
    if len(data) > LIMIT or hashlib.sha256(data).hexdigest() != digest:
        raise ValueError(f"{path.name}: not the pinned consumer source")
    return data


def openchat_scenario(kind):
    # Literal single-step scenario from the pinned run.sh. Never execute it.
    match = {"/stream": True}
    match["/messages/1/content" if kind == "openai" else "/messages/0/content/0/text"] = (
        "OpenChat cross-process fixture request"
    )
    return {
        "version": 1, "model": "fixture", "instance": kind,
        "steps": [{
            "api": "chat" if kind == "openai" else "anthropic",
            "name": "openchat-turn", "match": match,
            "reply": {"text": ["OpenChat fixture ", "answer"],
                      "usage": {"prompt": 4, "completion": 3}},
        }],
    }


def request_body(step, model, anth):
    """Fill omitted fields with inert placeholders; only verified corpus used."""
    req = {"model": model, "stream": False, "messages": [], "tools": []}
    if anth:
        req["max_tokens"] = 512
    else:
        req["stream_options"] = {"include_usage": True}
    for path, value in step["match"].items():
        keys = path[1:].split("/")
        current = req
        for i, key in enumerate(keys):
            last = i == len(keys) - 1
            if isinstance(current, list):
                key = int(key)
                if not 0 <= key < 16:
                    raise ValueError("unexpected pinned fixture index")
                while len(current) <= key:
                    current.append(None)
                if last:
                    current[key] = value
                    break
                if current[key] is None:
                    current[key] = [] if keys[i + 1].isdigit() else {}
            else:
                if last:
                    current[key] = value
                    break
                if key not in current:
                    current[key] = [] if keys[i + 1].isdigit() else {}
            current = current[key]
    for i, message in enumerate(req["messages"]):
        if message is None:
            message = req["messages"][i] = {}
        message.setdefault("role", "user")
        if not anth and "tool_call_id" in message:
            message["role"] = "tool"
        message.setdefault("content", [{"type": "text", "text": "fixture placeholder"}]
                           if anth else "fixture placeholder")
        if anth and isinstance(message["content"], list):
            for j, part in enumerate(message["content"]):
                if part is None:
                    part = message["content"][j] = {"text": "fixture placeholder"}
                if "tool_use_id" in part:
                    part.setdefault("type", "tool_result")
                    part.setdefault("content", "synthetic")
                else:
                    part.setdefault("type", "text")
    if not req["messages"]:
        raise ValueError("unexpected empty pinned fixture input")
    # These two Hans consumer calls stream; the match predicates omit the flag.
    if step["name"] in ("session-result", "error"):
        req["stream"] = True
    if not req["stream"]:
        req.pop("stream_options", None)
    return req


def get(port, path, body=None):
    req = urllib.request.Request(
        f"http://127.0.0.1:{port}{path}",
        data=None if body is None else json.dumps(body).encode(),
        headers={"Content-Type": "application/json"},
    )
    try:
        res = HTTP.open(req, timeout=10)
    except urllib.error.HTTPError as error:
        res = error
    with res:
        raw = res.read(LIMIT + 1)
        if len(raw) > LIMIT:
            raise ValueError("oversized fixture response")
        raw = raw.decode("utf-8")
        typ = res.headers.get_content_type()
        if path == "/readyz":
            out = None
        elif typ == "text/event-stream":
            # Preserve the event boundaries; identical field lines without
            # the intervening empty line are not the same SSE event stream.
            normalized = raw.replace("\r\n", "\n").replace("\r", "\n")
            if normalized and not normalized.endswith("\n\n"):
                raise ValueError("unterminated SSE frame")
            out = []
            for block in normalized.split("\n\n"):
                if not block:
                    continue
                fields = []
                for line in block.split("\n"):
                    if line.startswith("data: "):
                        value = line[6:]
                        fields.append(("data", value if value == "[DONE]" else json.loads(value)))
                    elif line.startswith("event: "):
                        fields.append(("event", line[7:]))
                    else:
                        raise ValueError("unexpected SSE field in pinned fixture")
                if sum(field == "data" for field, _ in fields) != 1:
                    raise ValueError("unexpected SSE data field count in pinned fixture")
                out.append(fields)
        elif typ == "application/json":
            out = json.loads(raw)
        else:
            raise ValueError(f"unexpected response type: {typ}")
        return res.status, res.headers.get("Retry-After"), typ, out


def run(binary, scenario_file):
    scenario = json.loads(scenario_file.read_bytes())
    anth = scenario["instance"] == "anthropic"
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    with subprocess.Popen(
        [str(binary), "-scenario", str(scenario_file), "-listen", f"127.0.0.1:{port}"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
    ) as proc:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"fixture exited: {proc.returncode}")
                try:
                    if get(port, "/readyz")[0] == 200:
                        break
                except OSError:
                    pass
                time.sleep(.1)
            else:
                raise RuntimeError("fixture readiness timeout")
            results = []
            for i, step in enumerate(scenario["steps"]):
                body = request_body(step, scenario["model"], anth)
                result = get(port, "/v1/messages" if anth else "/v1/chat/completions", body)
                expected_status = step["reply"].get("status", 200)
                if result[0] != expected_status:
                    raise AssertionError((scenario["instance"], step["name"], result[0], expected_status))
                state_status, _, _, state = get(port, "/_fixture/state")
                expected = {"consumed": i + 1,
                            "remaining": len(scenario["steps"]) - i - 1, "mismatches": 0}
                if state_status != 200 or state != expected:
                    raise AssertionError((scenario["instance"], step["name"],
                                          result[0], state, expected))
                results.append(result)
            return results
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--hans-openai", required=True, type=Path)
    parser.add_argument("--hans-anthropic", required=True, type=Path)
    parser.add_argument("--openchat-run", required=True, type=Path)
    parser.add_argument("--blood", required=True, type=Path)
    parser.add_argument("--go", required=True, type=Path)
    args = parser.parse_args()
    binary, reference = (args.blood.resolve(strict=True), args.go.resolve(strict=True))
    if binary.samefile(reference):
        raise ValueError("supply distinct Blood and Go executables")
    hans = {
        kind: verified(getattr(args, f"hans_{kind}"), digest)
        for kind, digest in HANS_HASHES.items()
    }
    verified(args.openchat_run, OPENCHAT_HASH)
    with tempfile.TemporaryDirectory(prefix="llm-fixture-consumer-wire-") as tmp:
        for consumer in ("Hans", "OpenChat"):
            for kind in ("openai", "anthropic"):
                path = Path(tmp) / f"{consumer}-{kind}.json"
                path.write_bytes(hans[kind] if consumer == "Hans"
                                 else json.dumps(openchat_scenario(kind)).encode())
                actual, expected = run(binary, path), run(reference, path)
                for step, a, b in zip(json.loads(path.read_bytes())["steps"], actual, expected, strict=True):
                    if a != b:
                        raise AssertionError(f"{consumer} {kind} {step['name']}: wire mismatch")
                print(f"{consumer} {kind}: {len(actual)} exact HTTP/JSON/SSE and state matches")


if __name__ == "__main__":
    main()

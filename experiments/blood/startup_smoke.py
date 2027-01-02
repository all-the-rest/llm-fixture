"""Process-level CLI smoke; no provider/tool calls, explicit loopback only."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import urllib.request

from smoke import SCENARIO, port

# Never send local fixture traffic through a proxy or allow redirects.
class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def exited(binary, args, expected, message, cwd):
    result = subprocess.run([str(binary), *args], cwd=cwd, capture_output=True, timeout=5)
    assert result.returncode == expected, (args, result)
    assert message in result.stderr.decode("utf-8"), (args, result)
    assert not result.stdout, (args, result)


def ready(binary, path, scenario_flag, listen_flag, inline_scenario, inline_listen, reverse):
    p = port()
    address = f"127.0.0.1:{p}"
    scenario = [scenario_flag + "=" + str(path)] if inline_scenario else [scenario_flag, str(path)]
    listen = [listen_flag + "=" + address] if inline_listen else [listen_flag, address]
    args = listen + scenario if reverse else scenario + listen
    with subprocess.Popen([str(binary), *args], stdout=subprocess.DEVNULL, stderr=subprocess.PIPE) as proc:
        try:
            deadline = time.monotonic() + 10
            while time.monotonic() < deadline:
                if proc.poll() is not None:
                    raise RuntimeError(f"server exited {proc.returncode}: {proc.stderr.read().decode()}")
                try:
                    with HTTP.open(f"http://{address}/readyz", timeout=.5) as response:
                        assert response.status == 200 and json.load(response)["ready"] is True
                    return
                except OSError:
                    time.sleep(.1)
            raise RuntimeError("local fixture readiness timeout")
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()


def valid_and_common(binary, path):
    exited(binary, [], 1, "-scenario is required", path.parent)
    for flag in ("-h", "--help", "-help"):
        exited(binary, [flag], 0, "Usage", path.parent)
    exited(binary, ["--scenario="], 1, "-scenario is required", path.parent)
    for form in (
        ("-scenario", "-listen", False, False, False),
        ("--scenario", "--listen", True, True, True),
        ("--scenario", "-listen", False, True, False),
        ("-scenario", "--listen", True, False, True),
    ):
        ready(binary, path, *form)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-cli-smoke-") as tmp:
        cwd = Path(tmp)
        path = cwd / "fixture = Grüße.json"
        path.write_text(json.dumps(SCENARIO), encoding="utf-8")
        invalid = cwd / "invalid.json"
        invalid.write_text("{", encoding="utf-8")
        unsupported = cwd / "unsupported.json"
        unsupported.write_text('{"version":1,"model":"fixture","steps":[]}', encoding="utf-8")
        binary = Path(sys.argv[1]).resolve(strict=True)
        valid_and_common(binary, path)
        for args, message in (
            (["-scenario", "--listen"], "Missing flag value"),
            (["-scenario=", "--scenario=duplicate"], "Duplicate -scenario"),
            (["-listen=127.0.0.1:80", "--listen=127.0.0.1:81"], "Duplicate -listen"),
            (["-scenario"], "Missing flag value"),
            (["-scenario=f", "positional"], "Unknown argument"),
            (["--listen=127.0.0.1:0"], "Listen address"),
            (["--listen=127.0.0.1:+80"], "Listen address"),
        ):
            exited(binary, args, 2, message, cwd)
        exited(binary, ["-scenario", str(cwd / "missing.json")], 1, "Cannot read bounded regular scenario file", cwd)
        exited(binary, ["-scenario", str(invalid)], 1, "Invalid scenario JSON", cwd)
        exited(binary, ["-scenario", str(unsupported)], 1, "Unsupported or invalid scenario", cwd)
        print("PASS: native CLI common flag forms, fixed failure diagnostics, loopback validation and duplicate rejection")
        if len(sys.argv) > 2:
            valid_and_common(Path(sys.argv[2]).resolve(strict=True), path)
            print("PASS: common valid flag/readiness and required-scenario/help exit-code cases agree with Go")

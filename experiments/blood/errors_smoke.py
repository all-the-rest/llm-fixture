"""Matched scripted fixture errors: local synthetic HTTP only."""
import json, tempfile, time, subprocess, sys
import urllib.error
from pathlib import Path
from smoke import port
from anthropic_tools_smoke import fetch

SCENARIO={"version":1,"model":"fixture","steps":[
    {"api":"chat","name":"one","match":{"/messages/0/content":"one"},"reply":{"status":429,"retryAfter":2}},
    {"api":"anthropic","name":"two","match":{"/messages/0/content":"two"},"reply":{"status":529,"retryAfter":1}},
    {"api":"responses","name":"three","match":{"/input":"three"},"reply":{"status":400}},
    {"api":"chat","name":"four","match":{"/messages/0/content":"four"},"reply":{"text":["ok"]}},
]}

def run(binary,scenario_file):
    p=port();base=f"http://127.0.0.1:{p}"
    with subprocess.Popen([str(binary),"-scenario",str(scenario_file),"-listen",f"127.0.0.1:{p}"],stdout=subprocess.DEVNULL,stderr=subprocess.PIPE) as process:
        try:
            deadline=time.monotonic()+10
            while time.monotonic()<deadline:
                if process.poll() is not None: raise RuntimeError(f"server exited {process.returncode}")
                try: fetch(base,"/readyz");break
                except OSError:time.sleep(.1)
            else:raise RuntimeError("readiness timeout")
            requests=[
                ("/v1/chat/completions",{"model":"fixture","stream":True,"messages":[{"role":"user","content":"one"}]},429,"2"),
                ("/v1/messages",{"model":"fixture","stream":True,"max_tokens":8,"messages":[{"role":"user","content":"two"}]},529,"1"),
                ("/v1/responses",{"model":"fixture","stream":True,"store":False,"input":"three"},400,None),
            ]
            errors=[]
            for index,(path,body,status,retry) in enumerate(requests,1):
                try:
                    fetch(base,path,body)
                    raise AssertionError("scripted status not returned")
                except urllib.error.HTTPError as error:
                    assert error.code==status and error.headers.get("Retry-After")==retry
                    assert error.headers.get_content_type()=="application/json"
                    errors.append((error.code,error.headers.get("Retry-After"),json.load(error)))
                assert fetch(base,"/_fixture/state")=={"consumed":index,"remaining":4-index,"mismatches":0}
            reply=fetch(base,"/v1/chat/completions",{"model":"fixture","messages":[{"role":"user","content":"four"}]})
            assert reply["choices"][0]["message"]["content"]=="ok"
            assert fetch(base,"/_fixture/state")=={"consumed":4,"remaining":0,"mismatches":0}
            return errors,reply
        finally:
            process.terminate()
            try:process.wait(timeout=5)
            except subprocess.TimeoutExpired:process.kill();process.wait()

if __name__=="__main__":
    with tempfile.TemporaryDirectory(prefix="llm-fixture-error-smoke-") as tmp:
        path=Path(tmp)/"scenario.json";path.write_text(json.dumps(SCENARIO))
        candidate=run(Path(sys.argv[1]).resolve(strict=True),path)
        if len(sys.argv)>2:assert candidate==run(Path(sys.argv[2]).resolve(strict=True),path)
    print("PASS ordinary scripted HTTP errors, Retry-After, exact envelopes and state")

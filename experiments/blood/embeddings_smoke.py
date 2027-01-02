"""Public deterministic fixture math; no provider/model calls."""
import base64, hashlib, json, struct, subprocess, sys, tempfile, time, urllib.request, urllib.error
from pathlib import Path
from smoke import port

SCENARIO = {"version":1,"model":"fixture","capabilities":{"embeddingDimensions":12},"steps":[{"name":"text-after-embedding","api":"chat","match":{"/messages/0/content":"hello"},"reply":{"text":["ok"]}}]}
OPENER=urllib.request.build_opener(urllib.request.ProxyHandler({}))
def fetch(base,path,body=None):
    data=None if body is None else json.dumps(body).encode()
    req=urllib.request.Request(base+path,data=data,headers={"Content-Type":"application/json"})
    with OPENER.open(req,timeout=10) as response: return json.load(response)

def bits(values): return b''.join(struct.pack('<f',v) for v in values)
def expected_bits(text, dimension):
    """Independent public fixture algorithm for edge-case samples."""
    seed = hashlib.sha256(text.encode("utf-8")).digest()
    values = []
    for block in range((dimension + 7) // 8):
        digest = hashlib.sha256(seed + struct.pack(">I", block)).digest()
        values.extend(n / 2147483647.5 - 1 for n in struct.unpack(">8I", digest))
    return bits(values[:dimension])
def run(binary,file):
    p=port();base=f'http://127.0.0.1:{p}'
    with subprocess.Popen([str(binary),'-scenario',str(file),'-listen',f'127.0.0.1:{p}'],stdout=subprocess.DEVNULL,stderr=subprocess.PIPE) as process:
        try:
            deadline=time.monotonic()+10
            while time.monotonic()<deadline:
                if process.poll() is not None: raise RuntimeError(f'exit {process.returncode}')
                try: fetch(base,'/readyz');break
                except OSError: time.sleep(.1)
            else: raise RuntimeError('readiness timeout')
            assert fetch(base,'/v1/models')['data'][0]['id']=='fixture'
            caps=fetch(base,'/_fixture/capabilities');assert caps['embeddingDimensions']==12 and caps['embeddings'] is True
            initial={'consumed':0,'remaining':1,'mismatches':0}
            assert fetch(base,'/_fixture/state')==initial
            request={'model':'fixture','input':['same','same','different','Grüße'],'dimensions':8}
            floats=fetch(base,'/v1/embeddings',request)
            encoded=fetch(base,'/v1/embeddings',{**request,'encoding_format':'base64'})
            for result in (floats,encoded):
                assert result['object']=='list' and result['model']=='fixture' and result['usage']=={'prompt_tokens':0,'total_tokens':0}
                assert [e['index'] for e in result['data']]==list(range(4))
                assert all(e['object']=='embedding' for e in result['data'])
            expected=['vBpev15ear74uhq/PnksPkVjSD+lng0+HarQPpESOb0=','vBpev15ear74uhq/PnksPkVjSD+lng0+HarQPpESOb0=','1WWFvmBUcz+dLWW8++VAP9t8WL8Omg2/knFdPzqjEb8=','WGEqP0NHWL/Itlw/S29PvqNCTD8UlgK/MoBAP2BqkL4=']
            assert [e['embedding'] for e in encoded['data']]==expected
            assert [bits(e['embedding']) for e in floats['data']]==[base64.b64decode(e) for e in expected]
            default=fetch(base,'/v1/embeddings',{'model':'fixture','input':'same','encoding_format':'base64'})['data'][0]['embedding']
            assert len(base64.b64decode(default))==48 and base64.b64decode(default)[:32]==base64.b64decode(expected[0])
            single=fetch(base,'/v1/embeddings',{'model':'fixture','input':'same','dimensions':6,'encoding_format':'float'})['data'][0]['embedding']
            assert bits(single)==base64.b64decode(expected[0])[:24]
            batch = ["", "Grüße 🌈", "é", "e\u0301"] + [f"fixture-{i}" for i in range(60)]
            maximum = fetch(base, "/v1/embeddings", {"model": "fixture", "input": batch, "dimensions": 12})
            assert [e["index"] for e in maximum["data"]] == list(range(64))
            assert [bits(e["embedding"]) for e in maximum["data"]] == [expected_bits(s, 12) for s in batch]
            # Null optional fields use the same default as omitted fields.
            null_defaults = fetch(base, "/v1/embeddings", {"model": "fixture", "input": "", "dimensions": None, "encoding_format": None})
            assert bits(null_defaults["data"][0]["embedding"]) == expected_bits("", 12)
            for bad,code in [
                ({"model":"other","input":"same"},"invalid_model"),
                ({"model":"fixture","input":"same","dimensions":13},"invalid_dimensions"),
                ({"model":"fixture","input":"same","dimensions":0},"invalid_dimensions"),
                ({"model":"fixture","input":"same","encoding_format":"other"},"unsupported_encoding"),
                ({"model":"fixture","input":[]},"batch_size"),
                ({"model":"fixture","input":["fixture"] * 65},"batch_size"),
                ({"model":"fixture","input":"same","dimensions":True},"invalid_dimensions"),
                ({"model":"fixture","input":"same","dimensions":6.5},"invalid_dimensions"),
                ({"model":"fixture","input":[1]},"invalid_input"),
            ]:
                try:
                    fetch(base,"/v1/embeddings",bad)
                    raise AssertionError("invalid input accepted")
                except urllib.error.HTTPError as error:
                    assert error.code==400 and json.load(error)["error"]["code"]==code
            assert fetch(base,'/_fixture/state')==initial
            answer=fetch(base,'/v1/chat/completions',{'model':'fixture','messages':[{'role':'user','content':'hello'}]})
            assert answer['choices'][0]['message']['content']=='ok'
            assert fetch(base,'/_fixture/state')=={'consumed':1,'remaining':0,'mismatches':0}
            return expected,default,bits(single)
        finally:
            process.terminate()
            try:process.wait(timeout=5)
            except subprocess.TimeoutExpired:process.kill();process.wait()

if __name__=='__main__':
    with tempfile.TemporaryDirectory(prefix='llm-fixture-embedding-smoke-') as tmp:
        path=Path(tmp)/'scenario.json';path.write_text(json.dumps(SCENARIO))
        candidate=run(Path(sys.argv[1]).resolve(strict=True),path)
        if len(sys.argv)>2:assert candidate==run(Path(sys.argv[2]).resolve(strict=True),path)
    print('PASS deterministic float/base64 embeddings, dimensions, and unchanged scenario state')

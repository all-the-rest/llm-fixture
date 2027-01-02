"""Opaque local fixture metadata only, never fetch or decode."""
import json, subprocess, sys, tempfile, time
from pathlib import Path
from anthropic_tools_smoke import fetch
from smoke import port

URI = 'data:image/png;base64,AA=='
SCENARIO = {'version': 1, 'model': 'fixture', 'capabilities': {'imageInput': True}, 'steps': [
    {'api':'chat','name':'chat-image','match':{'/messages/0/content/1/image_url/url':URI},'reply':{'text':['chat ok']}},
    {'api':'anthropic','name':'anth-image','match':{'/messages/0/content/1/source/data':'AA=='},'reply':{'text':['anth ok']}},
    {'api':'responses','name':'response-image','match':{'/input/0/content/1/image_url':URI},'reply':{'text':['response ok']}},
    {'api':'responses','name':'tool-image','match':{'/input/0/output/0/image_url':URI},'reply':{'text':['tool image ok']}},
]}

def exercise(binary,path):
    p=port(); base=f'http://127.0.0.1:{p}'
    with subprocess.Popen([str(binary),'-scenario',str(path),'-listen',f'127.0.0.1:{p}'],stdout=subprocess.DEVNULL,stderr=subprocess.PIPE) as proc:
        try:
            deadline=time.monotonic()+10
            while time.monotonic()<deadline:
                if proc.poll() is not None: raise RuntimeError(f'exit {proc.returncode}: {proc.stderr.read().decode()}')
                try: fetch(base,'/readyz'); break
                except OSError: time.sleep(.1)
            else: raise RuntimeError('readiness timeout')
            assert fetch(base,'/_fixture/capabilities')['imageInput'] is True
            chat={'model':'fixture','messages':[{'role':'user','content':[{'type':'text','text':'fixture'},{'type':'image_url','image_url':{'url':URI}}]}]}
            anth={'model':'fixture','max_tokens':8,'messages':[{'role':'user','content':[{'type':'text','text':'fixture'},{'type':'image','source':{'type':'base64','media_type':'image/png','data':'AA=='}}]}]}
            res={'model':'fixture','store':False,'input':[{'role':'user','content':[{'type':'input_text','text':'fixture'},{'type':'input_image','image_url':URI}]}]}
            tool={'model':'fixture','store':False,'input':[{'type':'function_call_output','call_id':'synthetic','output':[{'type':'input_image','image_url':URI}]}]}
            values=[]
            for i,(route,body) in enumerate([('/v1/chat/completions',chat),('/v1/messages',anth),('/v1/responses',res),('/v1/responses',tool)]):
                got=fetch(base,route,body); values.append(got)
                assert fetch(base,'/_fixture/state')=={'consumed':i+1,'remaining':3-i,'mismatches':0}
            assert values[0]['choices'][0]['message']['content']=='chat ok'
            assert values[1]['content'][0]['text']=='anth ok'
            assert values[2]['output'][0]['content'][0]['text']=='response ok'
            assert values[3]['output'][0]['content'][0]['text']=='tool image ok'
            return values
        finally:
            proc.terminate()
            try: proc.wait(timeout=5)
            except subprocess.TimeoutExpired: proc.kill(); proc.wait()

if __name__=='__main__':
    with tempfile.TemporaryDirectory(prefix='llm-fixture-images-') as tmp:
        path=Path(tmp)/'scenario.json'; path.write_text(json.dumps(SCENARIO))
        candidate=exercise(Path(sys.argv[1]).resolve(strict=True),path)
        if len(sys.argv)>2: assert candidate==exercise(Path(sys.argv[2]).resolve(strict=True),path)
    print('PASS opaque synthetic image inputs in chat, Anthropic, Responses and function result')

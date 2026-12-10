#!/usr/bin/env python3
"""Before real provider configuration, exercise one service with a local no-op model."""
from http.server import BaseHTTPRequestHandler,HTTPServer
import json
import threading
import manage

node=1
path=manage.ROOT/'env/node-01.env'
original=path.read_text()
settings=dict(line.split('=',1) for line in original.splitlines() if '=' in line and not line.startswith('#'))
assert not settings.get('AI_BASE_URL') and not settings.get('AI_MODEL'),'Run only before a real provider is configured'
record={}
class Handler(BaseHTTPRequestHandler):
    def log_message(self,*args):pass
    def do_POST(self):
        try:
            assert self.path=='/v1/chat/completions'
            payload=json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            assert payload['model']=='local-smoke-test'
            data=json.loads(payload['messages'][1]['content'])
            assert data['controlled_validator_index']==0
            assert data['observation']['latest_block']['node_receipt']['received_at_unix_nano']
            assert data['observation']['latest_block']['attestations'] is not None
            assert data['observation']['earnings']['balance_gwei']
            record['input']=data
            body=json.dumps({'choices':[{'message':{'content':'{"slots":[]}'},'finish_reason':'stop'}]}).encode()
            self.send_response(200);self.send_header('Content-Type','application/json');self.send_header('Content-Length',str(len(body)));self.end_headers();self.wfile.write(body)
        except Exception as exc:
            record['error']=str(exc);self.send_error(500)
server=HTTPServer(('10.186.18.1',0),Handler);server.timeout=90
worker=threading.Thread(target=server.handle_request,daemon=True);worker.start()
try:
    replacement={'AI_BASE_URL':f'http://10.186.18.1:{server.server_port}/v1','AI_MODEL':'local-smoke-test','AI_API_KEY':'','AI_TOKEN':''}
    path.write_text('\n'.join(k+'='+replacement.get(k,v) for k,v in settings.items())+'\n');path.chmod(0o600)
    manage.reload_service(node)
    status=manage.wait(lambda:(lambda s:s if s['state']=='applied' else None)(manage.request(manage.service_url(node)+'/v1/ai/status')),'mock AI strategy application',90)
    strategy=manage.request(manage.service_url(node)+'/v1/strategy')
    assert strategy['uid']==status['last_applied_uid'] and strategy['category']=='ai' and strategy['slots']==[]
    record.update({'status':status,'strategy':strategy,'provider':'local HTTP fixture; not a real AI model','passed':True})
    (manage.ROOT/'logs/smoke-ai.json').write_text(json.dumps(record,indent=2))
    print(json.dumps({'passed':True,'uid':strategy['uid'],'input_head_slot':record['input']['observation']['head_slot']}),flush=True)
finally:
    path.write_text(original);path.chmod(0o600)
    server.server_close()
    manage.reload_service(node)
    assert manage.request(manage.service_url(node)+'/v1/ai/status')['state']=='waiting_for_configuration'

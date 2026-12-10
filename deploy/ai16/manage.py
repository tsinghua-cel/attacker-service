#!/usr/bin/env python3
"""Manage the fresh 16-node AI experiment on 1863 without changing env files."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import time
import urllib.request

ROOT=Path(os.environ.get('AI16_ROOT','/root/tscel/test-runs/attacker-ai16-20261210'))
FRESH=ROOT/'fresh'
NETWORK='attacker-ai16-20261210'
EGRESS='attacker-ai16-20261210-egress'
PREFIX='bfai16-20261210'

def docker(*args):return subprocess.check_output(['docker',*map(str,args)],text=True).strip()
def inspect(name):return json.loads(docker('inspect',name))[0]
def service_name(i):return f'{PREFIX}-attacker-{i:02d}'
def service_url(i):return f'http://10.186.18.{140+i}:19100'
def node_url(i):return f'http://10.186.18.{60+i}:3500'
def request(url):
    with urllib.request.urlopen(url,timeout=8) as response:return json.load(response)
def wait(fn,description,seconds=120):
    deadline=time.monotonic()+seconds;error=None
    while time.monotonic()<deadline:
        try:
            result=fn()
            if result:return result
        except Exception as exc:error=exc
        time.sleep(2)
    raise RuntimeError(f'{description}: {error}')

def reload_service(i):
    name=service_name(i)
    settings=dict(line.split('=',1) for line in (ROOT/f'env/node-{i:02d}.env').read_text().splitlines() if '=' in line and not line.startswith('#'))
    strategy=settings.get('AI_STRATEGY','ai')
    if strategy not in ('ai','ai-selfish'):raise ValueError('AI_STRATEGY must be ai or ai-selfish')
    docker('stop','-t','10',name);docker('rm',name)
    docker('run','-d','--name',name,'--network',NETWORK,'--ip',f'10.186.18.{140+i}',
           '--label',f'experiment={NETWORK}','--cpus','2','--memory','2g','--restart','unless-stopped',
           '--log-opt','max-size=10m','--log-opt','max-file=3','--env-file',ROOT/f'env/node-{i:02d}.env',
           '-v',f'{ROOT}/bin/attacker:/app/attacker:ro','-v',f'{FRESH}/config/node-{i:02d}.toml:/config/attacker.toml:ro',
           '-v',f'{FRESH}/data/attacker-{i:02d}:/data','-v','/etc/ssl/certs:/etc/ssl/certs:ro',
           'ubuntu:22.04','/app/attacker','--config=/config/attacker.toml',f'--strategy={strategy}',
           f'--min-hack-idx={i-1}',f'--max-hack-idx={i-1}',f'--project-id=ai16-node{i:02d}-fresh-20261210','--loglevel=info')
    docker('network','connect','--gw-priority','1',EGRESS,name)
    wait(lambda:request(service_url(i)+'/v1/ai/status').get('state'),f'service {i}')
    print(f'Service {i:02d} reloaded',flush=True)

def status():
    rows=[]
    for i in range(1,17):
        s=request(service_url(i)+'/v1/ai/status');o=request(service_url(i)+'/v1/ai/observation')
        rows.append({'node':i,'validator':o.get('validator_index'),'head_slot':o.get('head_slot'),'ai_state':s['state'],
                     'receipt_source':((o.get('latest_block') or {}).get('node_receipt') or {}).get('source'),
                     'attestations':(o.get('latest_block') or {}).get('attestation_count'),
                     'estimated_epoch_net_gwei':(o.get('earnings') or {}).get('estimated_current_epoch_consensus_net_gwei'),
                     'warnings':o.get('warnings')})
    print(json.dumps(rows,indent=2));return rows

if __name__=='__main__':
    p=argparse.ArgumentParser();p.add_argument('action',choices=['reload','status','stop','start']);p.add_argument('--node',type=int,choices=range(1,17));args=p.parse_args()
    if args.action=='reload':
        for i in ([args.node] if args.node else range(1,17)):reload_service(i)
    elif args.action=='status':status()
    else:
        ids=docker('ps','-aq','--filter',f'label=experiment={NETWORK}').split()
        if ids:docker(args.action,*ids)

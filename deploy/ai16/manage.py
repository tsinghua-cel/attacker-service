#!/usr/bin/env python3
"""Manage the fresh 16-node AI experiment on 1863 without changing env files."""
import argparse
import json
import os
from pathlib import Path
import subprocess
import time
import urllib.request

LEGACY = Path('/root/tscel/test-runs/attacker-ai16-20261210')
EGRESS = 'attacker-ai16-20261210-egress'


def configure(root=None, *, stage1=False):
    global ROOT, FRESH, NETWORK, PREFIX, SUBNET_PREFIX, PROJECT
    location = Path(root or os.environ.get('AI16_ROOT', LEGACY))
    manifest = location / 'fresh/deployment.json'
    if not manifest.exists():
        manifest = location / 'deployment.json'
    config = json.loads(manifest.read_text()) if manifest.exists() else {}

    def setting(key, default):
        return os.environ.get(key) or config.get(key) or config.get(key.lower()) or default

    ROOT = Path(root or setting('AI16_ROOT', config.get('root', location)))
    FRESH = ROOT / 'fresh'
    NETWORK = setting('NETWORK', config.get('experiment', 'attacker-ai16-20261210'))
    PREFIX = setting('PREFIX', 'bfai16-20261210')
    SUBNET_PREFIX = setting('SUBNET_PREFIX', '10.186.18')
    PROJECT = config.get('project', 'fresh-20261210')
    if stage1 and (ROOT.resolve() == LEGACY.resolve() or LEGACY.resolve() in ROOT.resolve().parents or
                   (NETWORK, PREFIX, SUBNET_PREFIX, PROJECT) !=
                   ('attacker-ai16-stage1', 'bfai16-stage1', '10.186.19', 'stage1')):
        raise ValueError('Stage 1 deployment manifest required, check network overrides')


configure()

def docker(*args):return subprocess.check_output(['docker',*map(str,args)],text=True).strip()
def inspect(name):return json.loads(docker('inspect',name))[0]
def service_name(i):return f'{PREFIX}-attacker-{i:02d}'
def service_url(i):return f'http://{SUBNET_PREFIX}.{140+i}:19100'
def node_url(i):return f'http://{SUBNET_PREFIX}.{60+i}:3500'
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

def reload_service(i, overrides=None):
    name=service_name(i)
    settings=dict(line.split('=',1) for line in (ROOT/f'env/node-{i:02d}.env').read_text().splitlines() if '=' in line and not line.startswith('#'))
    overrides = overrides if overrides is not None else (
        {'AI_MODEL': '', 'LLM_MODEL': ''} if PROJECT == 'stage1' else {})
    options = [arg for k,v in overrides.items() for arg in ('--env', f'{k}={v}')]
    settings.update(overrides)
    strategy=settings.get('AI_STRATEGY','ai')
    if strategy not in ('ai','ai-selfish'):raise ValueError('AI_STRATEGY must be ai or ai-selfish')
    if PROJECT != 'stage1' or docker('ps', '-aq', '--filter', f'name=^/{name}$'):
        docker('stop','-t','10',name)
        docker('rm',name)
    docker('run','-d','--name',name,'--network',NETWORK,'--ip',f'{SUBNET_PREFIX}.{140+i}',
           '--label',f'experiment={NETWORK}','--cpus','2','--memory','2g','--restart','unless-stopped',
           '--log-opt','max-size=10m','--log-opt','max-file=3','--env-file',ROOT/f'env/node-{i:02d}.env', *options,
           '-v',f'{ROOT}/bin/attacker:/app/attacker:ro','-v',f'{FRESH}/config/node-{i:02d}.toml:/config/attacker.toml:ro',
           '-v',f'{FRESH}/data/attacker-{i:02d}:/data','-v','/etc/ssl/certs:/etc/ssl/certs:ro',
           'ubuntu:22.04','/app/attacker','--config=/config/attacker.toml',f'--strategy={strategy}',
           f'--min-hack-idx={i-1}',f'--max-hack-idx={i-1}',f'--project-id=ai16-node{i:02d}-{PROJECT}','--loglevel=info')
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

#!/usr/bin/env python3
"""Manage the fresh 16-node AI experiment on 1863 without changing env files."""
import argparse
from contextlib import contextmanager, nullcontext
import fcntl
import ipaddress
import json
import os
import re
from pathlib import Path
import subprocess
import time
import urllib.request

LEGACY = Path('/root/tscel/test-runs/attacker-ai16-20261210')
EGRESS = 'attacker-ai16-20261210-egress'


PROTECTED = {LEGACY.name, EGRESS, 'bfai16-20261210', 'bfai16-20261210-egress'}
LEGACY_SUBNET = ipaddress.IPv4Network('10.186.18.0/24')


def safe_root(path):
    root = Path(path).resolve()
    for protected in (LEGACY.resolve(), LEGACY.with_name(EGRESS).resolve()):
        if root == protected or protected in root.parents or root in protected.parents:
            raise ValueError('Protected cluster path')
    return root


def validate_cluster(network, prefix, subnet):
    for name in (network, prefix):
        if not isinstance(name, str) or not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_.-]*', name) or name in PROTECTED:
            raise ValueError('Invalid or protected network or prefix')
    block = ipaddress.IPv4Network(subnet, strict=True)
    if block.prefixlen != 24 or block.overlaps(LEGACY_SUBNET) or str(block) != subnet:
        raise ValueError('Expected a non-legacy IPv4 /24 subnet')


@contextmanager
def cluster_lock(root):
    with open(safe_root(root) / '.stage1.lock', 'a', opener=lambda p, flags: os.open(p, flags | os.O_NOFOLLOW)) as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        yield


def stage1_settings(root, *, pending=False):
    root = safe_root(root)
    if (root / 'fresh/torn-down').exists():
        raise ValueError('Stage 1 cluster already removed')
    manifest = root / 'fresh' / ('pending.json' if pending else 'deployment.json')
    if not manifest.is_file() or manifest.resolve() != manifest:
        raise ValueError('Stage 1 deployment manifest required')
    config = json.loads(manifest.read_text())
    if config.get('project') != 'stage1' or Path(config.get('root', root)).resolve() != root:
        raise ValueError('Wrong project or deployment root')
    network = config.get('experiment', config.get('network'))
    if config.get('network', network) != network:
        raise ValueError('Conflicting network names')
    prefix = config.get('prefix')
    subnet = config.get('subnet_prefix')
    validate_cluster(network, prefix, f'{subnet}.0/24')
    return network, prefix, subnet


def configure(root=None, *, stage1=False):
    global ROOT, FRESH, NETWORK, PREFIX, SUBNET_PREFIX, PROJECT
    location = Path(root or os.environ.get('AI16_ROOT', LEGACY))
    if stage1:
        network, prefix, subnet = stage1_settings(location)
        ROOT = location.resolve()
        FRESH = ROOT / 'fresh'
        NETWORK, PREFIX, SUBNET_PREFIX, PROJECT = network, prefix, subnet, 'stage1'
        return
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
    env_file = ROOT/f'env/node-{i:02d}.env'
    settings=dict(line.split('=',1) for line in env_file.read_text().splitlines() if '=' in line and not line.startswith('#'))
    overrides = overrides if overrides is not None else (
        {'AI_MODEL': '', 'LLM_MODEL': ''} if PROJECT == 'stage1' else {})
    options = [f'--env={k}={v}' for k,v in overrides.items()]
    settings.update(overrides)
    strategy=settings.get('AI_STRATEGY','ai')
    if strategy not in ('ai','ai-selfish'):raise ValueError('AI_STRATEGY must be ai or ai-selfish')
    target = name
    if PROJECT == 'stage1':
        target = docker('ps', '-aq', '--no-trunc', '--filter', f'name=^/{re.escape(name)}$',
                        '--filter', f'label=experiment={NETWORK}')
    if target:
        docker('stop','-t','10',target)
        docker('rm',target)
    docker('run','-d',f'--name={name}',f'--network={NETWORK}',f'--ip={SUBNET_PREFIX}.{140+i}',
           f'--label=experiment={NETWORK}','--cpus=2','--memory=2g','--restart=unless-stopped',
           '--log-opt=max-size=10m','--log-opt=max-file=3',f'--env-file={env_file}', *options,
           f'--volume={ROOT}/bin/attacker:/app/attacker:ro',f'--volume={FRESH}/config/node-{i:02d}.toml:/config/attacker.toml:ro',
           f'--volume={FRESH}/data/attacker-{i:02d}:/data','--volume=/etc/ssl/certs:/etc/ssl/certs:ro',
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

def main(argv=None):
    p=argparse.ArgumentParser();p.add_argument('action',choices=['reload','status','stop','start']);p.add_argument('--node',type=int,choices=range(1,17))
    p.add_argument('--root', type=Path)
    args = p.parse_args(argv)
    root = args.root or (ROOT if PROJECT == 'stage1' else None)
    with cluster_lock(root) if root else nullcontext():
        if root:
            configure(root, stage1=True)
        perform(args)


def perform(args):
    if args.action=='reload':
        for i in ([args.node] if args.node else range(1,17)):reload_service(i)
    elif args.action=='status':status()
    else:
        ids=docker('ps','-aq','--filter',f'label=experiment={NETWORK}').split()
        if ids:docker(args.action,*ids)


if __name__ == '__main__':
    main()

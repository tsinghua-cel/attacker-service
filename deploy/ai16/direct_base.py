#!/usr/bin/env python3
"""Direct Docker baseline derived from bf_workspace/v5, without Kurtosis."""
import concurrent.futures
from dataclasses import dataclass
import hashlib
import ipaddress
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
import time
import urllib.request

from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.hazmat.primitives.serialization import Encoding, PublicFormat

ROOT = Path('/root/tscel/test-runs/attacker-baseline16-20261210')
REF = Path('/root/tscel/bf_workspace/v5/config')
NETWORK = 'attacker-baseline16-20261210'
PREFIX = 'bf16-20261210'
SUBNET = '10.186.18.0/24'
IMAGES = {
    'prysm': 'chengjia.vip:40501/tscel/bf.prysm:v5.2.0',
    'genesis': 'ubuntu:22.04',
    'geth': 'chengjia.vip:40501/tscel/geth:v1.13-base-v5',
    'mysql': 'chengjia.vip:40501/library/mysql:8.0',
    'service': 'ubuntu:22.04',
}

def command(args, **kwargs):
    return subprocess.check_output(args, text=True, **kwargs).strip()

def docker(*args):
    return command(['docker', *map(str, args)])

@dataclass(frozen=True)
class Deployment:
    root: Path
    ref: Path
    network: str
    prefix: str
    subnet: str
    seconds_per_slot: int = 6
    slots_per_epoch: int = 16

    def name(self, role, index=None):
        return f'{self.prefix}-{role}' + (f'-{index:02d}' if index is not None else '')

    def identity(self, index):
        key = hashlib.sha256(f'{self.prefix}-beacon-{index}'.encode()).digest()
        pubkey = ec.derive_private_key(int.from_bytes(key, 'big'), ec.SECP256K1()).public_key()
        encoded = pubkey.public_bytes(Encoding.X962, PublicFormat.CompressedPoint)
        peer_id = base58(b'\x00\x25\x08\x02\x12\x21' + encoded)
        return key.hex(), peer_id

    def run(self, role, ip, image, args, *, index=None, volumes=(), env=None, memory='2g', cpus='2', extra=()):
        container = self.name(role, index)
        cmd = ['run', '-d', f'--name={container}', f'--label=experiment={self.network}',
               f'--network={self.network}', f'--ip={ip}', f'--cpus={cpus}', f'--memory={memory}',
               '--restart=unless-stopped', '--log-opt=max-size=10m', '--log-opt=max-file=3']
        for source, target, readonly in volumes:
            cmd.append(f'--volume={source}:{target}' + (':ro' if readonly else ''))
        for key, value in (env or {}).items():
            cmd.append(f'--env={key}={value}')
        cmd += list(extra) + [image] + list(args)
        docker(*cmd)
        print(f'Started {container}', flush=True)

def request(url, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, headers={'Content-Type': 'application/json'})
    with urllib.request.urlopen(req, timeout=5) as response:
        return json.load(response)

def rpc(ip, method, params):
    result = request(f'http://{ip}:8545', {'jsonrpc':'2.0','id':1,'method':method,'params':params})
    if 'error' in result:
        raise RuntimeError(result['error'])
    return result['result']

def wait_for(fn, description, timeout=120):
    deadline = time.monotonic() + timeout
    last_error = None
    while time.monotonic() < deadline:
        try:
            result = fn()
            if result:
                return result
        except Exception as exc:
            last_error = exc
        time.sleep(2)
    raise RuntimeError(f'Timed out: {description}: {last_error}')

def base58(data):
    alphabet = '123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz'
    value = int.from_bytes(data, 'big')
    result = ''
    while value:
        value, remainder = divmod(value, 58)
        result = alphabet[remainder] + result
    return '1' * (len(data) - len(data.lstrip(b'\0'))) + result

def main(deployment=None, launch=None):
    cluster = deployment or Deployment(ROOT, REF, NETWORK, PREFIX, SUBNET)
    root, ref, network_name, subnet = cluster.root, cluster.ref, cluster.network, cluster.subnet
    if (root / 'deployment.json').exists():
        raise SystemExit('Deployment already recorded; inspect existing containers before another launch.')
    for image in IMAGES.values():
        docker('image', 'inspect', image)
    assert (root / 'bin/attacker').is_file()
    occupied = docker('ps', '-aq', '--filter', f'label=experiment={network_name}')
    if occupied:
        raise SystemExit('Existing experiment containers found; refusing to overwrite.')
    # A sibling teardown can invalidate the network list between Docker calls.
    for attempt in range(3):
        try:
            networks = json.loads(docker('network', 'inspect', *docker('network', 'ls', '-q').split()))
            break
        except subprocess.CalledProcessError:
            if attempt == 2:
                raise
    for network in networks:
        if network.get('Name') == network_name:
            raise RuntimeError(f'Network already exists: {network_name}')
        for config in network['IPAM'].get('Config') or []:
            if config.get('Subnet') and ipaddress.ip_network(config['Subnet']).version == 4:
                if ipaddress.ip_network(subnet).overlaps(ipaddress.ip_network(config['Subnet'])):
                    raise RuntimeError(f'Subnet conflicts with {network["Name"]}')
    labels = [f'--label=stage1.root={root.parent}'] if deployment else []
    docker('network', 'create', *labels, '--internal', '--subnet', subnet, '--label', f'experiment={network_name}', network_name)
    subnet_prefix = subnet.rsplit('.', 1)[0]
    config = root / 'config'
    config.mkdir(exist_ok=True)
    chain = (ref / 'config.yml').read_text()
    chain = re.sub(r'^SECONDS_PER_SLOT:\s*\d+', f'SECONDS_PER_SLOT: {cluster.seconds_per_slot}', chain, flags=re.M)
    chain = re.sub(r'^SLOTS_PER_EPOCH:\s*\d+', f'SLOTS_PER_EPOCH: {cluster.slots_per_epoch}', chain, flags=re.M)
    chain += '\nMIN_GENESIS_ACTIVE_VALIDATOR_COUNT: 16\nDEPOSIT_CHAIN_ID: 32383\nDEPOSIT_NETWORK_ID: 32383\n'
    (config / 'config.yml').write_text(chain)
    shutil.copy2(ref / 'genesis.json', config / 'genesis.json')
    (config / 'jwtsecret').write_text(secrets.token_hex(32))
    password = secrets.token_hex(24)
    credentials = root / 'mysql.env'
    credentials.write_text(f'MYSQL_ROOT_PASSWORD={secrets.token_hex(24)}\nMYSQL_DATABASE=eth\nMYSQL_USER=eth\nMYSQL_PASSWORD={password}\n')
    credentials.chmod(0o600)
    service_config = f'''rpc_port = 19000
http_port = 19100
execute_rpc = "http://{subnet_prefix}.21:8545"
beacon_rpc = "http://{subnet_prefix}.61:3500"
honest_beacon_rpc = "http://{subnet_prefix}.62:3500"
dbconnect = "eth:{password}@tcp({subnet_prefix}.3:3306)/eth"
swag_host = "127.0.0.1:19100"
enable_feedback = false
'''
    (config / 'attacker.toml').write_text(service_config)
    (config / 'attacker.toml').chmod(0o600)
    (root / 'data/mysql').mkdir(parents=True, exist_ok=True)
    cluster.run('mysql', f'{subnet_prefix}.3', IMAGES['mysql'], ['--default-authentication-plugin=mysql_native_password'],
        volumes=[(root / 'data/mysql','/var/lib/mysql',False)], extra=[f'--env-file={credentials}'])

    def initialize(index):
        folder = root / f'data/geth-{index:02d}'
        folder.mkdir(parents=True, exist_ok=True)
        return folder
    for index in range(1,17):
        initialize(index)
    print('Generating Deneb genesis with exactly 16 interop validators', flush=True)
    genesis_log = docker('run','--rm','--network=none',f'--volume={config}:/config',
                         f'--volume={root}/bin/prysmctl:/usr/bin/prysmctl:ro','--entrypoint=/usr/bin/prysmctl',IMAGES['genesis'],
                         'testnet','generate-genesis','--fork=deneb','--num-validators=16',
                         '--genesis-time-delay=180','--output-ssz=/config/genesis.ssz',
                         '--chain-config-file=/config/config.yml',
                         '--geth-genesis-json-in=/config/genesis.json',
                         '--geth-genesis-json-out=/config/genesis.json')
    (root / 'logs/genesis.log').write_text(genesis_log)
    genesis = json.loads((config / 'genesis.json').read_text())

    def init_geth(index):
        folder = root / f'data/geth-{index:02d}'
        output = docker('run','--rm','--network=none','--cpus=2',f'--volume={config}:/config:ro',
                        f'--volume={folder}:/data','--entrypoint=geth',IMAGES['geth'],
                        '--datadir=/data','init','/config/genesis.json')
        (root / f'logs/geth-init-{index:02d}.log').write_text(output)
    with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(init_geth, range(1,17)))
    for index in range(1,17):
        cluster.run('geth',f'{subnet_prefix}.{20+index}',IMAGES['geth'],[
            '--datadir=/data','--networkid=32383','--syncmode=full','--cache=256',
            '--http','--http.addr=0.0.0.0','--http.vhosts=*','--http.api=eth,net,web3,admin',
            '--authrpc.addr=0.0.0.0','--authrpc.port=8551','--authrpc.vhosts=*',
            '--authrpc.jwtsecret=/config/jwtsecret','--nodiscover','--maxpeers=20',
            f'--netrestrict={subnet}'], index=index,
            volumes=[(config,'/config',True),(root/f'data/geth-{index:02d}','/data',False)],
            extra=['--entrypoint=geth'])
    (launch or start_clients)(config, genesis)

def start_clients(config, genesis):
    raise RuntimeError('deploy.py must supply the per-node AI startup callback')

if __name__ == '__main__':
    raise SystemExit('Helper module; run deploy.py instead')

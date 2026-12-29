#!/usr/bin/env python3
"""Fresh direct-Docker AI experiment, using the bf_workspace/v5 genesis workflow."""
import json
import os
from pathlib import Path
import shutil
import time
import direct_base as base

ROOT=Path(os.environ.get('AI16_ROOT','/root/tscel/test-runs/attacker-ai16-20261210'))
FRESH=ROOT/'fresh'
EGRESS='attacker-ai16-20261210-egress'

def start_clients(config,genesis, *, root=ROOT, stage1=False, cluster=None):
    cluster = cluster or base.Deployment(base.ROOT, base.REF, base.NETWORK, base.PREFIX, base.SUBNET)
    subnet = cluster.subnet.rsplit('.', 1)[0]
    fresh = cluster.root
    strategy = 'ai-selfish' if stage1 else 'ai'
    project = 'stage1' if stage1 else 'fresh-20261210'
    idle = ['--env=AI_MODEL=', '--env=LLM_MODEL='] if stage1 else []
    enodes=[]
    for i in range(1,17):
        ip=f'{subnet}.{20+i}'
        info=base.wait_for(lambda:base.rpc(ip,'admin_nodeInfo',[]),f'geth {i}')
        key=info['enode'].split('://',1)[1].split('@',1)[0]
        enodes.append(f'enode://{key}@{ip}:30303')
    for i in range(1,17):
        for other in {(i%16),((i+6)%16),((i+10)%16)}:base.rpc(f'{subnet}.{20+i}','admin_addPeer',[enodes[other]])
    for i in range(1,17):
        folder=fresh/f'data/beacon-{i:02d}';folder.mkdir(parents=True,exist_ok=True)
        key,peer_id=cluster.identity(i)
        args=['/app/beacon-chain','--datadir=/data','--min-sync-peers=0','--genesis-state=/config/genesis.ssz',
              '--chain-config-file=/config/config.yml','--interop-eth1data-votes','--bootstrap-node=',
              '--no-discovery','--p2p-max-peers=32',f'--p2p-priv-hex={key}',f'--p2p-host-ip={subnet}.{60+i}',
              '--contract-deployment-block=0','--chain-id=32383','--rpc-host=0.0.0.0','--grpc-gateway-host=0.0.0.0',
              f'--execution-endpoint=http://{subnet}.{20+i}:8551','--accept-terms-of-use',
              '--jwt-secret=/config/jwtsecret','--suggested-fee-recipient=0x123463a4b065722e99115d6c222f267d9cabb524',
              '--minimum-peers-per-subnet=0']
        for other in range(1,17):
            if other!=i:args+=['--peer',f'/ip4/{subnet}.{60+other}/tcp/13000/p2p/{cluster.identity(other)[1]}']
        cluster.run('beacon',f'{subnet}.{60+i}',base.IMAGES['service'],args,index=i,
                 volumes=[(root/'bin/beacon-chain','/app/beacon-chain',True),(config,'/config',True),(folder,'/data',False),(folder,'/root/beacondata',False)],
                 env={'ATTACKER_SERVICE_URL':f'http://{subnet}.{140+i}:19000'})
    base.wait_for(lambda:'mysqld is alive' in base.docker('exec',cluster.name('mysql'),'sh','-c','MYSQL_PWD="$MYSQL_ROOT_PASSWORD" mysqladmin ping --silent'),'MySQL')
    template=(config/'attacker.toml').read_text()
    for i in range(1,17):
        text=template.replace(f'http://{subnet}.21:8545',f'http://{subnet}.{20+i}:8545')
        text='\n'.join(f'{line.split("=")[0].strip()} = "http://{subnet}.{60+i}:3500"' if line.startswith(('beacon_rpc','honest_beacon_rpc')) else line for line in text.splitlines())+'\n'
        path=config/f'node-{i:02d}.toml';path.write_text(text);path.chmod(0o600)
        folder=fresh/f'data/attacker-{i:02d}';(folder/'ai').mkdir(parents=True,exist_ok=True)
        env=root/f'env/node-{i:02d}.env';env.parent.mkdir(exist_ok=True)
        if not env.exists():
            env.write_text(f'AI_NODE_ID=node-{i:02d}\nAI_BASE_URL=\nAI_API_KEY=\nAI_TOKEN=\nAI_MODEL=\nAI_ROUND_SLOTS=16\nAI_REQUEST_TIMEOUT_SECONDS=45\nAI_MAX_TOKENS=2048\nAI_DATA_DIR=/data/ai\n');env.chmod(0o600)
        cluster.run('attacker',f'{subnet}.{140+i}',base.IMAGES['service'],[
            '/app/attacker','--config=/config/attacker.toml',f'--strategy={strategy}',f'--min-hack-idx={i-1}',f'--max-hack-idx={i-1}',
            f'--project-id=ai16-node{i:02d}-{project}','--loglevel=info'],index=i,
            volumes=[(root/'bin/attacker','/app/attacker',True),(path,'/config/attacker.toml',True),(folder,'/data',False),('/etc/ssl/certs','/etc/ssl/certs',True)],
            extra=[f'--env-file={env}',*idle])
        base.docker('network','connect','--gw-priority','1',EGRESS,cluster.name('attacker',i))
    for i in range(1,17):
        folder=fresh/f'data/validator-{i:02d}';folder.mkdir(parents=True,exist_ok=True)
        cluster.run('validator',f'{subnet}.{100+i}',base.IMAGES['prysm'],[
            '--datadir=/data','--accept-terms-of-use','--interop-num-validators=1',f'--interop-start-index={i-1}',
            '--chain-config-file=/config/config.yml',f'--beacon-rpc-provider={subnet}.{60+i}:4000',
            '--suggested-fee-recipient=0x123463a4b065722e99115d6c222f267d9cabb524'],index=i,
            volumes=[(config,'/config',True),(folder,'/data',False)],env={'ATTACKER_SERVICE_URL':f'http://{subnet}.{140+i}:19000'},
            memory='1g',cpus='1',extra=['--entrypoint=/usr/bin/validator'])
    manifest={'experiment':cluster.network,'prefix':cluster.prefix,'nodes':16,'validators':16,'attacker_services':16,
              'seconds_per_slot':cluster.seconds_per_slot,'slots_per_epoch':cluster.slots_per_epoch,'genesis_timestamp':int(genesis['timestamp'],16),
              'strategy':strategy,'subnet_prefix':subnet,'root':str(root),'project':project,'provider_configured':False,'env_dir':str(root/'env'),'fresh_data_dir':str(fresh/'data')}
    temporary = fresh/'deployment.json.tmp'
    temporary.write_text(json.dumps(manifest,indent=2))
    temporary.replace(fresh/'deployment.json')
    print(json.dumps(manifest,indent=2),flush=True)

if __name__=='__main__':
    base.ROOT=FRESH
    base.PREFIX='bfai16-20261210'
    base.NETWORK='attacker-ai16-20261210'
    base.SUBNET='10.186.18.0/24'
    base.REF=ROOT/'fresh-reference'
    FRESH.mkdir(parents=True,exist_ok=True)
    if (FRESH/'deployment.json').exists():raise SystemExit('Already deployed; use manage.py')
    for d in ['bin','logs']:(FRESH/d).mkdir(exist_ok=True)
    if not (FRESH/'bin/attacker').exists():(FRESH/'bin/attacker').symlink_to(ROOT/'bin/attacker')
    if not (ROOT/'bin/prysmctl').exists():shutil.copy2('/root/tscel/test-runs/attacker-baseline16-20261210/bin/prysmctl',ROOT/'bin/prysmctl')
    if not (FRESH/'bin/prysmctl').exists():(FRESH/'bin/prysmctl').symlink_to(ROOT/'bin/prysmctl')
    (FRESH/'attacker-source-commit.txt').write_text('82d75fc plus local AI observation/interface changes\n')
    base.REF.mkdir(exist_ok=True)
    reference=Path('/root/tscel/bf_workspace/v5/config')
    chain=(reference/'config.yml').read_text()
    # Separate fork domains from the archived baseline, although interop keys repeat.
    chain=chain.replace('0x200000','0x210000')
    (base.REF/'config.yml').write_text(chain)
    genesis=json.loads((reference/'genesis.json').read_text());genesis['config']['chainId']=32383
    (base.REF/'genesis.json').write_text(json.dumps(genesis))
    try:base.docker('network','inspect',EGRESS)
    except Exception:base.docker('network','create',EGRESS)
    base.start_clients=start_clients
    base.main()

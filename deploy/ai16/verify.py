#!/usr/bin/env python3
"""Verify one-to-one wiring, real node observations, chain timing and finality."""
import concurrent.futures
import datetime
import json
from pathlib import Path
import time
import manage

def check(i):
    s=manage.request(manage.service_url(i)+'/v1/ai/status')
    o=manage.request(manage.service_url(i)+'/v1/ai/observation')
    h=manage.request(manage.node_url(i)+'/eth/v1/beacon/headers/head')['data']
    f=manage.request(manage.node_url(i)+'/eth/v1/beacon/states/head/finality_checkpoints')['data']
    cfg=manage.request(manage.node_url(i)+'/eth/v1/config/spec')['data']
    assert int(cfg['SECONDS_PER_SLOT'])==6 and int(cfg['SLOTS_PER_EPOCH'])==16
    sync=manage.request(manage.node_url(i)+'/eth/v1/node/syncing')['data']
    assert not sync['is_syncing'] and not sync['is_optimistic'] and int(sync['sync_distance'])<=2
    assert o['node_id']==f'node-{i:02d}' and o['validator_index']==i-1
    assert o['earnings']['validator_index']==i-1
    assert o['earnings']['estimated_current_epoch_consensus_net_gwei'] is not None
    receipt=o['latest_block']['node_receipt'];assert receipt and int(receipt['received_at_unix_nano'])>0
    assert o['warnings']==[],o['warnings']
    assert o['latest_block']['attestations'] is not None
    assert s['state'] in ['waiting_for_configuration','generating','applied']
    observed=datetime.datetime.fromisoformat(o['observed_at'][:19]).replace(tzinfo=datetime.timezone.utc)
    assert (datetime.datetime.now(datetime.timezone.utc)-observed).total_seconds()<20
    root=manage.request(manage.node_url(i)+'/eth/v1/beacon/headers/'+o['head_root'])['data']
    assert root['root']==o['head_root']
    for role in ['beacon','validator']:
        info=manage.inspect(f'{manage.PREFIX}-{role}-{i:02d}')
        assert info['State']['Running'] and info['RestartCount']==0
        assert f'ATTACKER_SERVICE_URL=http://10.186.18.{140+i}:19000' in info['Config']['Env']
        if role=='validator':
            assert '--interop-num-validators=1' in info['Config']['Cmd']
            assert f'--interop-start-index={i-1}' in info['Config']['Cmd']
    service=manage.inspect(manage.service_name(i))
    assert service['State']['Running'] and service['RestartCount']==0
    assert '--strategy=ai' in service['Config']['Cmd']
    assert manage.EGRESS in service['NetworkSettings']['Networks']
    return {'node':i,'validator_index':i-1,'head_slot':int(h['header']['message']['slot']),
            'head_root':h['root'],'finalized_epoch':int(f['finalized']['epoch']),
            'finalized_root':f['finalized']['root'],'observation_slot':o['head_slot'],
            'receipt_source':receipt['source'],'receipt_unix_nano':receipt['received_at_unix_nano'],
            'attestations':o['latest_block']['attestation_count'],
            'estimated_current_epoch_consensus_net_gwei':o['earnings']['estimated_current_epoch_consensus_net_gwei'],
            'ai_state':s['state']}

def main():
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:rows=list(pool.map(check,range(1,17)))
    assert max(r['head_slot'] for r in rows)-min(r['head_slot'] for r in rows)<=1
    assert len({r['finalized_root'] for r in rows})==1
    assert min(r['finalized_epoch'] for r in rows)>=2
    validators=manage.request(manage.node_url(1)+'/eth/v1/beacon/states/head/validators')['data']
    assert len(validators)==16 and all(v['status']=='active_ongoing' for v in validators)
    assert not manage.docker('ps','-q','--filter','label=experiment=attacker-baseline16-20261210')
    running=manage.docker('ps','-q','--filter',f'label=experiment={manage.NETWORK}').split()
    assert len(running)==65,len(running)
    report={'verified_at':datetime.datetime.now(datetime.timezone.utc).isoformat(),
            'nodes':16,'validators':16,'attacker_services':16,'running_containers':65,
            'seconds_per_slot':6,'slots_per_epoch':16,'rows':rows,
            'real_provider_configured':any(r['ai_state']!='waiting_for_configuration' for r in rows)}
    path=manage.ROOT/'verification.json';path.write_text(json.dumps(report,indent=2))
    print(json.dumps(report,indent=2))

if __name__=='__main__':main()

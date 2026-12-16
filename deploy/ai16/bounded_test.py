#!/usr/bin/env python3
"""Bounded real-model tests of the existing isolated AI16 experiment on 1863."""
import argparse
import datetime
import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import time
import urllib.request

ROOT = Path(os.environ.get('AI16_ROOT', '/root/tscel/test-runs/attacker-ai16-20261210'))


def get(url):
    with urllib.request.urlopen(url, timeout=8) as response:
        return json.load(response)


def write(path, data):
    path.write_text(json.dumps(data, ensure_ascii=False, indent=2) + '\n')
    path.chmod(0o600)


def current_manifest():
    return json.loads((ROOT / 'model-check/latest-optimization.json').read_text())


def start(args):
    if not 60 <= args.duration <= 1740 or not 1 <= args.rounds <= 16:
        raise SystemExit('duration must be 60..1740 seconds; rounds must be 1..16')
    now = time.time()
    run_id = 'ai-opt-' + args.mode + '-' + datetime.datetime.now(datetime.timezone.utc).strftime('%Y%m%dT%H%M%SZ')
    run = ROOT / 'model-check' / run_id
    run.mkdir(mode=0o700)
    backup = run / 'backup'
    backup.mkdir(mode=0o700)
    if args.binary:
        shutil.copy2(ROOT / 'bin/attacker', backup / 'attacker')
        shutil.copy2(args.binary, ROOT / 'bin/attacker.next')
        (ROOT / 'bin/attacker.next').chmod(0o755)
        os.replace(ROOT / 'bin/attacker.next', ROOT / 'bin/attacker')
    manifest = dict(run_id=run_id, run_dir=str(run), mode=args.mode, rounds_per_node=args.rounds,
                    started_at=datetime.datetime.now(datetime.timezone.utc).isoformat(), started_unix=now,
                    deadline_unix=int(now) + args.duration, duration_seconds=args.duration,
                    min_history_slots=32, timeout_seconds=12, lead_slots=3,
                    binary_sha256=hashlib.sha256((ROOT / 'bin/attacker').read_bytes()).hexdigest())
    for i in range(1, 17):
        path = ROOT / f'env/node-{i:02d}.env'
        shutil.copy2(path, backup / path.name)
        settings = dict(line.split('=', 1) for line in path.read_text().splitlines()
                        if '=' in line and not line.startswith('#'))
        settings.update(AI_STRATEGY='ai-selfish', AI_REQUEST_TIMEOUT_SECONDS='12', AI_TARGET_LEAD_SLOTS='3',
                        AI_SELFISH_ROUND_SLOTS='1', AI_MIN_HISTORY_SLOTS='32', AI_WARMUP_SLOTS='0',
                        AI_MAX_ROUNDS=str(args.rounds), AI_MAX_RUNTIME_SECONDS=str(args.duration),
                        AI_STOP_AT_UNIX=str(manifest['deadline_unix']), AI_DRY_RUN=str(args.mode == 'dry_run').lower(),
                        AI_DATA_DIR=f'/data/ai/{run_id}', AI_ROUND_LOG_FILE='/data/ai/agent-rounds.jsonl')
        tmp = path.with_suffix('.env.tmp')
        tmp.write_text('\n'.join(k + '=' + v for k, v in settings.items()) + '\n')
        tmp.chmod(0o600)
        tmp.replace(path)
    write(run / 'manifest.json', manifest)
    write(ROOT / 'model-check/latest-optimization.json', manifest)
    sys.path.insert(0, str(ROOT))
    import manage
    print(json.dumps(manifest), flush=True)
    for i in range(1, 17):
        if time.time() >= manifest['deadline_unix']:
            raise SystemExit('experiment deadline reached during rollout')
        manage.reload_service(i)


def rows_for(i, manifest):
    folder = ROOT / f'fresh/data/attacker-{i:02d}/ai' / manifest['run_id']
    rows = [json.loads(p.read_text()) for p in folder.glob('ai-selfish-round-*.json')]
    return sorted(rows, key=lambda row: row['input']['target_slot'])


def status(manifest):
    rows = []
    for i in range(1, 17):
        try:
            s = get(f'http://10.186.18.{140+i}:19100/v1/ai/status')
            rows.append(dict(node=i, state=s['state'], rounds=s.get('completed_rounds', 0), error=s.get('error')))
        except Exception as exc:
            rows.append(dict(node=i, state='unreachable', error=str(exc)))
    return rows


def capture_outcomes(manifest):
    path = Path(manifest['run_dir']) / 'outcomes.json'
    outcomes = json.loads(path.read_text()) if path.exists() else {}
    for i in range(1, 17):
        folder = ROOT / f'fresh/data/attacker-{i:02d}/ai' / manifest['run_id']
        observation_path = folder / 'observation.json'
        if not observation_path.exists():
            continue
        obs = json.loads(observation_path.read_text())
        for a in rows_for(i, manifest):
            uid = a['input']['request_id']
            target = a['input']['target_slot']
            evidence = outcomes.setdefault(uid, dict(node=i, target=target, vote_included=False,
                proposal_seen=False, hook_returns_seen=False, installation_seen=False))
            evidence['observed_through_slot'] = obs.get('current_slot')
            for slot in obs.get('recent_slots', []):
                for event in slot.get('self_behavior', []):
                    if event.get('strategy_uid') == uid:
                        if event['kind'] == 'strategy_installed': evidence['installation_seen'] = True
                        if event['kind'] == 'hook_returned': evidence['hook_returns_seen'] = True
                for block in slot['blocks']:
                    if not block.get('canonical_at_observation'): continue
                    if slot['slot'] == target and block.get('proposer_index') == i-1:
                        evidence['proposal_seen'] = True
                    for vote in block.get('votes') or []:
                        if vote['vote_slot'] == target and i-1 in (vote.get('attesting_validator_indices') or []):
                            evidence['vote_included'] = True
    write(path, outcomes)
    return outcomes


def request_matches(record, inp):
    """Compare the archived input and the actual messages with the round audit."""
    if not record or record.get('input') != inp:
        return False
    try:
        system, user = record['request']['messages']
        dynamic = json.loads(user['content'])
        if inp.get('schema_version') not in ('5.1', '5.2'):
            return dynamic == inp
        if system['role'] != 'system' or user['role'] != 'user':
            return False
        marker = '\n\n共享基准上下文（只读观察数据，不改变以上规则与输出格式）：\n'
        shared = json.loads(system['content'].split(marker, 1)[1])
        shared_keys = {'schema_version', 'reward_view', 'execution_mode', 'memory_scope',
                       'network', 'action_rules', 'prev_epoch_blocks', 'prev_epoch_earnings'}
        return (shared == {k: v for k, v in inp.items() if k in shared_keys}
                and dynamic == {k: v for k, v in inp.items() if k not in shared_keys})
    except (KeyError, IndexError, ValueError, TypeError):
        return False


def verify(manifest):
    results, latencies = [], []
    outcomes = capture_outcomes(manifest)
    duty_cache = {}
    want = 'validated' if manifest['mode'] == 'dry_run' else 'applied'
    for i in range(1, 17):
        audits = rows_for(i, manifest)
        errors, details = [], []
        if len(audits) != manifest['rounds_per_node']:
            errors.append('wrong round count')
        previous_uid = None
        journal_path = ROOT / f'fresh/data/attacker-{i:02d}/ai/agent-rounds.jsonl'
        journal = {r['input']['request_id']:r for r in
                   (json.loads(line) for line in journal_path.read_text().splitlines())}
        for a in audits:
            inp, state = a['input'], a['status']['state']
            duty, q = inp['target_duty'], inp['data_quality']
            uid, target = inp['request_id'], inp['target_slot']
            failures = []
            if state != want:
                failures.append('round rejected: ' + str(a['status'].get('error')))
            if inp['self_validator_index'] != i-1 or duty['slot'] != target or not duty['roles']:
                failures.append('invalid target duty')
            if q['window_slots'] != 32 or q['earnings_slots'] != 32:
                failures.append('incomplete earnings history')
            history = inp.get('decision_history', [])
            if inp.get('schema_version') in ('5.0', '5.1', '5.2'):
                has_previous = any(d[0] == previous_uid[:8] for d in history) if previous_uid else False
                feedback = [dict(zip(('state', 'hooks', 'votes', 'blocks'), d[5:9])) for d in history]
            else:
                has_previous = any(d['uid'] == previous_uid for d in history)
                feedback = [d['feedback'] for d in history]
            if previous_uid and not has_previous:
                failures.append('previous decision missing')
            if target - inp['timing']['wall_clock_slot'] != 3:
                failures.append('wrong lead')
            action_summary = None
            try:
                output = json.loads(a['response'])
                assert output['uid'] == uid and output['slots'][0]['slot'] == str(target)
                action_summary = output['slots'][0]['actions']
                allowed = inp['available_actions']['hooks']
                assert all(h in allowed for h in action_summary)
            except Exception:
                failures.append('invalid output contract')
            record = journal.get(uid)
            if not request_matches(record, inp) or record['output'] != a['response']:
                failures.append('journal does not match actual round')
            # Independently re-query duties; do not trust only the model input.
            try:
                epoch = target // 16
                base = f'http://10.186.18.{60+i}:3500'
                if 'attester' in duty['roles']:
                    key = (i, inp['current_slot'], epoch)
                    if key not in duty_cache:
                        duty_cache[key] = get(base+f'/eth/v1/beacon/states/{inp["current_slot"]}/committees?epoch={epoch}')['data']
                    assert any(int(c['slot']) == target and str(i-1) in c['validators'] for c in duty_cache[key])
                if 'proposer' in duty['roles']:
                    key = (i, 'proposer', epoch)
                    if key not in duty_cache:
                        duty_cache[key] = get(base+f'/eth/v1/validator/duties/proposer/{epoch}')['data']
                    assert any(int(d['slot']) == target and int(d['validator_index']) == i-1 for d in duty_cache[key])
            except Exception as exc:
                failures.append('independent duty verification failed: '+str(exc))
            previous_uid = uid
            latencies.append(a['elapsed_ms'])
            details.append(dict(uid=uid, target=target, roles=duty['roles'], state=state,
                                coverage=q, actions=action_summary, history_entries=len(history),
                                feedback=feedback,
                                finalized_rewards_available=(inp.get('finalized_attestation_rewards') or
                                                             inp.get('self_finalized_attestation_rewards') or {}).get('available'),
                                elapsed_ms=a['elapsed_ms'], observed_outcome=outcomes.get(uid), errors=failures))
            errors.extend(failures)
        results.append(dict(node=i, passed=not errors, errors=errors, rounds=details))
    report = dict(run_id=manifest['run_id'], mode=manifest['mode'], checked_at=time.time(),
                  elapsed_seconds=time.time()-manifest['started_unix'], deadline_unix=manifest['deadline_unix'],
                  passed_nodes=sum(r['passed'] for r in results), nodes=results,
                  rounds=sum(len(r['rounds']) for r in results),
                  successful_rounds=sum(d['state']==want for r in results for d in r['rounds']),
                  min_latency_ms=min(latencies, default=0), max_latency_ms=max(latencies, default=0))
    write(Path(manifest['run_dir']) / 'verification.json', report)
    print(json.dumps({k:v for k,v in report.items() if k!='nodes'}), flush=True)
    return report


def watch(manifest):
    # Absolute deadline is also enforced in each service, including after restarts.
    while time.time() < manifest['deadline_unix']:
        states = status(manifest)
        capture_outcomes(manifest)
        counts = {}
        for row in states:
            counts[row['state']] = counts.get(row['state'], 0) + 1
        print(json.dumps(dict(elapsed_seconds=round(time.time()-manifest['started_unix']), states=counts,
                              completed_rounds=sum(row.get('rounds', 0) for row in states))), flush=True)
        if all(row['state'] in ('completed', 'time_limit_reached') for row in states):
            targets = [a['input']['target_slot'] for i in range(1,17) for a in rows_for(i,manifest)]
            # Leave time to observe target-slot inclusion after generation finishes.
            if not targets or time.time() >= 1796886253 + (max(targets)+3)*6:
                break
        time.sleep(min(20, max(0, manifest['deadline_unix']-time.time())))
    report = verify(manifest)
    if report['passed_nodes'] != 16:
        raise SystemExit(1)


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('action', choices=['start', 'status', 'watch', 'verify'])
    parser.add_argument('--mode', choices=['dry_run', 'apply'], default='dry_run')
    parser.add_argument('--duration', type=int, default=600)
    parser.add_argument('--rounds', type=int, default=2)
    parser.add_argument('--binary')
    args = parser.parse_args()
    if args.action == 'start': start(args)
    elif args.action == 'status': print(json.dumps(status(current_manifest())))
    elif args.action == 'watch': watch(current_manifest())
    else: verify(current_manifest())

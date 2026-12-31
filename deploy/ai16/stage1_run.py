#!/usr/bin/env python3
"""Run one Stage 1 scenario or a JSON schedule on the isolated Docker host."""

import argparse
import gzip
import hashlib
import json
import re
import shutil
import time
import urllib.request
import uuid
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

import manage
from stage1_deploy import ROOT

VALIDATORS = range(16)
SCENARIOS = ("C", "B1", "B2", "V2", "H0", "H2")
VALID_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")
LOCAL = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def write(path, obj):
    tmp = path.with_suffix(".tmp")
    tmp.write_text(json.dumps(obj, indent=2, ensure_ascii=False) + "\n")
    tmp.replace(path)


def request(url, body=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, headers={"Content-Type": "application/json"})
    with LOCAL.open(req, timeout=8) as response:
        return json.load(response)


def beacon(path, body=None, node=1):
    response = request(manage.node_url(node) + "/eth/v1/" + path, body)
    if response.get("execution_optimistic"):
        raise ValueError("optimistic beacon response")
    return response


def duties(epoch, spe=16):
    proposals = beacon(f"validator/duties/proposer/{epoch}")["data"]
    committees = beacon(f"beacon/states/{epoch * spe}/committees?epoch={epoch}")["data"]
    rows = [
        {"slot": int(d["slot"]), "validator_index": int(d["validator_index"]), "role": "proposer"}
        for d in proposals
    ]
    rows += [
        {"slot": int(c["slot"]), "validator_index": int(v), "role": "attester"}
        for c in committees
        for v in (c.get("validators") or [])
    ]
    if (
        len(rows) != spe + len(VALIDATORS)
        or sorted(int(d["slot"]) for d in proposals) != list(range(epoch * spe, epoch * spe + spe))
        or sorted(d["validator_index"] for d in rows if d["role"] == "attester") != list(VALIDATORS)
        or any(d["slot"] // spe != epoch or d["validator_index"] not in VALIDATORS for d in rows)
    ):
        raise ValueError(f"incomplete duty map for epoch {epoch}")
    return rows


def summarize_rewards(attestations, blocks):
    """Sum signed components by earning epoch. Prysm aggregates sync positions per validator."""
    rows = {}
    for reward in attestations:
        v = int(reward["validator_index"])
        net = sum(int(reward[k]) for k in ("source", "target", "head", "inactivity"))
        rows[v] = {"attestation_gwei": net, "proposer_gwei": 0, "sync_gwei": 0}
    if len(attestations) != 16 or set(rows) != set(VALIDATORS):
        raise ValueError("incomplete attestation rewards")
    for block in blocks:
        rows[block["proposer_index"]]["proposer_gwei"] += int(block["reward"]["total"])
        if sorted(int(r["validator_index"]) for r in block["sync"]) != list(VALIDATORS):
            raise ValueError("missing committee rewards")
        for item in block["sync"]:
            rows[int(item["validator_index"])]["sync_gwei"] += int(item["reward"])
    return [
        dict(validator_index=v, settled_gwei=sum(parts.values()), **parts)
        for v, parts in sorted(rows.items())
    ]


def balances(slot):
    values = beacon(f"beacon/states/{slot}/validator_balances")["data"]
    if sorted(int(x["index"]) for x in values) != list(VALIDATORS):
        raise ValueError("incomplete balance snapshot")
    return values


def settle_epoch(epoch, canonical, checkpoint=None, spe=16):
    response = beacon(f"beacon/rewards/attestations/{epoch}", [])
    blocks = []
    for slot in range(epoch * spe, epoch * spe + spe):
        if slot not in canonical:
            continue
        root, proposer = canonical[slot]
        proposal = beacon("beacon/rewards/blocks/" + root)
        committee = beacon("beacon/rewards/sync_committee/" + root, [])
        if proposal.get("finalized") is not True or committee.get("finalized") is not True:
            raise ValueError("block rewards still provisional")
        reward, sync = proposal["data"], committee["data"]
        if int(reward["proposer_index"]) != proposer:
            raise ValueError("proposer mismatch")
        blocks.append(
            {"slot": slot, "root": root, "proposer_index": proposer, "reward": reward, "sync": sync}
        )
    # Prysm v5.2.0 can report provisional attestations even well past E+2.
    if response.get("finalized") is not True and not (
        checkpoint is not None and int(checkpoint["epoch"]) >= epoch + 2 and blocks
    ):
        raise ValueError("attestation rewards still provisional")
    return {
        "epoch": epoch,
        "attestation_api_finalized": response.get("finalized"),
        "attestations": response["data"],
        "blocks": blocks,
        "balances_before": balances(epoch * spe - 1),
        "balances_after": balances(epoch * spe + spe - 1),
        "validators": summarize_rewards(response["data"]["total_rewards"], blocks),
    }


def finalized_history(first, checkpoint, spe=16):
    # Walk actual parents. A failed lookup must never turn into a zero-reward missed slot.
    canonical = {}
    root = checkpoint["root"]
    previous = int(checkpoint["epoch"]) * spe + 1
    while previous > first:
        header = beacon("beacon/headers/" + root)["data"]["header"]["message"]
        slot = int(header["slot"])
        if slot >= previous:
            raise ValueError("invalid finalized ancestry")
        if slot >= first:
            canonical[slot] = (root, int(header["proposer_index"]))
        previous, root = slot, header["parent_root"]
    return canonical


def settle(run, start, summary, sps=6, spe=16):
    def finalized():
        cp = beacon("beacon/states/head/finality_checkpoints")["data"]["finalized"]
        return cp if int(cp["epoch"]) >= start // spe + 17 else None

    checkpoint = manage.wait(finalized, "final settlement checkpoint", max(1200, 8 * spe * sps))
    canonical = manage.wait(lambda: finalized_history(start, checkpoint, spe), "finalized headers", 300)
    summary.update(
        finalized=checkpoint,
        canonical=canonical,
        missed=[s for s in range(start, start + 16 * spe) if s not in canonical],
    )
    write(run / "chain_summary.json", summary)
    # Decode votes only against their finalized containing block, separate
    # from the earlier observer-specific arrival and inclusion measurements.
    included = {}
    unavailable = []
    for slot, (root, _) in canonical.items():
        block = summary["local_blocks"].get(root)
        if not block or block["votes"] is None:
            unavailable.append(slot)
            continue
        for vote in block["votes"]:
            if vote.get("attesting_validator_indices") is None:
                unavailable.append(slot)
            for v in vote.get("attesting_validator_indices") or []:
                key = f"{v}:{vote['vote_slot']}"
                included[key] = min(slot, included.get(key, slot))
    summary.update(first_canonical_inclusion=included, unavailable_vote_slots=sorted(set(unavailable)))
    result = {"finalized": checkpoint, "epochs": [], "pending": {}}
    for epoch in range(start // spe + 2, start // spe + 16):
        try:
            settled = manage.wait(
                lambda epoch=epoch: settle_epoch(epoch, canonical, checkpoint, spe), f"epoch {epoch}", 180
            )
            result["epochs"].append(settled)
        except RuntimeError as exc:
            result["pending"][epoch] = str(exc)
        write(run / "settlement.json", result)
    summary["epochs"] = [
        {
            "epoch": e["epoch"],
            "timely_target_validators": sum(int(r["target"]) > 0 for r in e["attestations"]["total_rewards"]),
        }
        for e in result["epochs"]
    ]
    return not result["pending"]


def background_strategy(args, validator, start, spe=16):
    if args.scenario in ("C", "H0") or (args.scenario == "B1" and validator != args.bg[0]):
        return None
    vote = args.scenario == "V2"
    delay = args.vote_delay_ms if vote else args.block_delay_ms
    actions = {("Attest" if vote else "Block") + "BeforeBroadCast": f"delayWithMilliSecond:{delay}"}
    change_start = start + 6 * spe
    change_end = start + 10 * spe - 1
    scope = {
        "validator_index": validator,
        "attacker_start_slot": change_start,
        "attacker_end_slot": change_end,
    }
    return {
        "uid": str(uuid.uuid4()),
        "category": "background",
        "validator": [scope],
        "slots": [{"slot": str(s), "level": 0, "actions": actions} for s in range(change_start, change_end + 1)],
    }


def observation_only(args):
    return args.proposer_mode == args.attester_mode == "default"


def overrides(args, validator, start, sps=6, spe=16):
    folder = f"/data/ai/{args.run_id}"
    runtime_sec = 3600 if (sps, spe) == (6, 16) else max(3600, (16 + getattr(args, "post_settle_epochs", 4) + 6) * spe * sps)
    env = {
        "AI_STRATEGY": "ai-selfish",
        "AI_ALLOW_ATTEST_GET_DATA": str(args.allow_attest_wait).lower(),
        "AI_PROPOSER_MODE": args.proposer_mode,
        "AI_ATTESTER_MODE": args.attester_mode,
        "AI_START_OBSERVE_SLOT": start + 2 * spe,
        "AI_END_TARGET_SLOT": start + 16 * spe - 1,
        "AI_MIN_HISTORY_SLOTS": 32,
        "AI_HISTORY_LIMIT": 64,
        "AI_MAX_ROUNDS": 0,
        "AI_WARMUP_SLOTS": 0,
        "AI_SELFISH_ROUND_SLOTS": 1,
        "AI_MAX_RUNTIME_SECONDS": runtime_sec,
        "AI_STOP_AT_UNIX": "",
        "AI_DRY_RUN": "false",
        "AI_REWARD_VIEW": "self_only" if args.scenario.startswith("H") else "all",
        "AI_TARGET_LEAD_SLOTS": args.lead_slots,
        "AI_REQUEST_TIMEOUT_SECONDS": args.timeout,
        "AI_DATA_DIR": folder,
        "AI_ROUND_LOG_FILE": folder + "/agent-rounds.jsonl",
    }
    if validator in args.bg or observation_only(args):
        env.update(AI_MODEL="", LLM_MODEL="")
    if validator not in args.bg:
        ms = getattr(args, "allow_ms_delay", False)
        rate = getattr(args, "el_mev_rate", 0)
        blind = getattr(args, "el_mev_blind", False)
        threshold = getattr(args, "el_mev_threshold_ms", 0)
        key = getattr(args, "prompt_cache_key", None)
        if key is None:
            label = "rate" if blind else "mev"
            key = f"ai-selfish-v52-{env['AI_REWARD_VIEW']}-{label}{rate}-ms{int(ms)}"
            if threshold > 0:
                key += f"-thr{threshold}"
            if blind:
                key += "-blind"
            if args.allow_attest_wait or args.proposer_mode != "auto" or args.attester_mode != "auto":
                key += f"-aw{int(args.allow_attest_wait)}-pm{args.proposer_mode}-am{args.attester_mode}"
            if (sps, spe) != (6, 16):
                key += f"-sps{sps}-spe{spe}-cap{getattr(args, 'el_mev_cap_ms', 2500)}"
        env.update(
            AI_PROMPT_CACHE_KEY=key,
            AI_PROMPT_CACHE_RETENTION=("24h" if key else ""),
            AI_ALLOW_MS_DELAY=str(ms).lower(),
            AI_EL_MEV_BLIND=str(blind).lower(),
            AI_EL_MEV_RATE_GWEI_PER_MS=rate,
            AI_EL_MEV_THRESHOLD_MS=threshold,
            AI_EL_MEV_CAP_MS=getattr(args, "el_mev_cap_ms", 2500),
        )
    return env


def data_path(run, v):
    return manage.FRESH / f"data/attacker-{v + 1:02d}/ai" / run.name


def reload_node(args, start, v, sps=6, spe=16):
    manage.reload_service(v + 1, overrides(args, v, start, sps, spe))
    url = manage.service_url(v + 1)
    state = request(url + "/v1/ai/status")
    idle = v in args.bg or observation_only(args)
    if (state["state"] == "waiting_for_configuration") != idle or state["state"] == "error":
        raise RuntimeError(f"check model configuration on validator {v}")

    def observed():
        snapshot = request(url + "/v1/ai/observation")
        return snapshot.get("validator_index") == v and bool(snapshot.get("recent_slots"))

    manage.wait(observed, f"observation for validator {v}", max(60, 6 * sps))
    strategy = background_strategy(args, v, start, spe) if v in args.bg else None
    if strategy and request(url + "/v1/update-strategy", strategy) != "ok":
        raise RuntimeError(f"background strategy {v} rejected")
    return {"validator_index": v, "model": state.get("model"), "background_strategy": strategy}


def capture(run, start, end, genesis, summary, sps=6, spe=16):
    stamps = {}
    snapshots = {v: set() for v in VALIDATORS}
    coverage = {v: set() for v in VALIDATORS}
    events = {v: set() for v in VALIDATORS}
    local_blocks = {}
    for v in VALIDATORS:
        (run / "observations" / str(v)).mkdir()
        (run / "behavior" / f"{v}.jsonl").touch()
    job = None
    epoch = start // spe
    table = []
    write(run / "duties.json", table)
    with ThreadPoolExecutor(max_workers=1) as pool:
        while True:
            now = int((time.time() - genesis) // sps)
            if epoch * spe + 1 <= min(now, end) and epoch < start // spe + 16 and job is None:
                job = pool.submit(duties, epoch, spe)
            if job and job.done():
                try:
                    table.extend(job.result())
                    write(run / "duties.json", table)
                    epoch += 1
                except (OSError, ValueError, KeyError) as exc:
                    summary["errors"].append({"slot": now, "duty_epoch": epoch, "error": str(exc)})
                    if now >= (epoch + 1) * spe:
                        epoch += 1
                job = None
            for v in VALIDATORS:
                path = data_path(run, v) / "observation.json"
                if not path.exists() or path.stat().st_mtime_ns == stamps.get(v):
                    continue
                stamps[v] = path.stat().st_mtime_ns
                raw = path.read_bytes()
                obs = json.loads(raw)
                slot = obs.get("current_slot", -1)
                if not start <= slot <= end or obs.get("validator_index") != v:
                    continue
                snapshots[v].add(slot)
                archive = run / "observations" / str(v) / f"{slot}.json.gz"
                archive.write_bytes(gzip.compress(raw, compresslevel=2))
                for entry in obs["recent_slots"]:
                    if entry["slot"] < start:
                        continue
                    coverage[v].add(entry["slot"])
                    for block in entry.get("blocks") or []:
                        if block["root"] not in local_blocks or block["votes"] is not None:
                            local_blocks[block["root"]] = {"slot": entry["slot"], "votes": block["votes"]}
                    for event in entry["self_behavior"] or []:
                        line = json.dumps(event, sort_keys=True)
                        if line not in events[v]:
                            events[v].add(line)
                            with (run / "behavior" / f"{v}.jsonl").open("a") as log:
                                log.write(line + "\n")
            if now > end and (all(end in s for s in snapshots.values()) or now > end + 3):
                break
            time.sleep(1)
    expected = set(range(start, end + 1))
    summary["missing_snapshots"] = {v: sorted(expected - s) for v, s in snapshots.items()}
    summary["missing_slots"] = {v: sorted(expected - s) for v, s in coverage.items()}
    summary["local_blocks"] = local_blocks
    summary["duty_count"] = len(table)
    if table:
        summary["duty_map_id"] = hashlib.sha256((run / "duties.json").read_bytes()).hexdigest()
    write(run / "chain_summary.json", summary)


def ready(v):
    sync = beacon("node/syncing", node=v + 1)["data"]
    if sync["is_syncing"] or sync.get("is_optimistic") or int(sync["sync_distance"]) > 2:
        raise ValueError(f"node {v + 1} not synced")
    return beacon("beacon/headers/head", node=v + 1)["data"]


def execute(args):
    run = args.root / "stage1-runs" / args.run_id
    if any(data_path(run, v).exists() for v in VALIDATORS):
        raise ValueError("per-node data for this run ID already exists")
    run.mkdir(mode=0o700, parents=True)
    for directory in ("observations", "rounds", "behavior"):
        (run / directory).mkdir()
    agents = sorted(set(VALIDATORS) - set(args.bg))
    manifest = dict(
        vars(args),
        root=str(args.root),
        network=manage.NETWORK,
        prefix=manage.PREFIX,
        subnet_prefix=manage.SUBNET_PREFIX,
        schedule=None,
        agent_ids=agents,
        background_ids=args.bg,
        status="failed",
        started_at=time.time(),
    )
    summary = {"errors": []}
    rollout = False
    write(run / "manifest.json", manifest)
    try:
        spec = beacon("config/spec")["data"]
        sps, spe = int(spec["SECONDS_PER_SLOT"]), int(spec["SLOTS_PER_EPOCH"])
        if (sps, spe) not in ((6, 16), (12, 16), (12, 32)):
            raise ValueError("unexpected chain timing")
        with ThreadPoolExecutor(max_workers=8) as pool:
            summary["initial_heads"] = list(pool.map(ready, VALIDATORS))
            active = beacon("beacon/states/head/validators")["data"]
            if len(active) != 16 or any(v["status"] != "active_ongoing" for v in active):
                raise ValueError("expected 16 active validators")
            genesis = beacon("beacon/genesis")["data"]
            t0 = int(genesis["genesis_time"])
            now = int((time.time() - t0) // sps)
            if any(abs(now - int(h["header"]["message"]["slot"])) > 3 for h in summary["initial_heads"]):
                raise ValueError("beacon heads differ from chain clock by more than three slots")
            align_lead = 32 if sps == 6 else 16
            start = ((max(0, now) + align_lead + spe - 1) // spe) * spe
            end = start + 16 * spe - 1 + spe * args.post_settle_epochs
            agent_env = overrides(args, agents[0], start, sps, spe)
            manifest.update(
                seconds_per_slot=sps,
                slots_per_epoch=spe,
                genesis=genesis,
                start_slot=start,
                end_slot=start + 16 * spe - 1,
                capture_end_slot=end,
                start_epoch=start // spe,
                reward_view=agent_env["AI_REWARD_VIEW"],
                prompt_cache_key=agent_env["AI_PROMPT_CACHE_KEY"],
                broadcast_jitter_min_ms=int(dict(l.split("=", 1) for l in (args.root / "env/node-01.env").read_text().splitlines() if "=" in l and not l.startswith("#")).get("BROADCAST_JITTER_MIN_MS", "0") or 0) if (args.root / "env/node-01.env").exists() else 0,
                broadcast_jitter_max_ms=int(dict(l.split("=", 1) for l in (args.root / "env/node-01.env").read_text().splitlines() if "=" in l and not l.startswith("#")).get("BROADCAST_JITTER_MAX_MS", "0") or 0) if (args.root / "env/node-01.env").exists() else 0,
                prysm_version=beacon("node/version")["data"],
                beacon_binary_sha256=hashlib.sha256((args.root / "bin/beacon-chain").read_bytes()).hexdigest(),
                binary_sha256=hashlib.sha256((args.root / "bin/attacker").read_bytes()).hexdigest(),
            )
            write(run / "manifest.json", manifest)
            rollout = True
            manifest["nodes"] = list(pool.map(lambda v: reload_node(args, start, v, sps, spe), VALIDATORS))
        if time.time() >= t0 + start * sps:
            raise RuntimeError("service reload missed aligned start")
        manifest["status"] = "running"
        write(run / "manifest.json", manifest)
        print(f"{run.name} slots {start}..{end} ({sps}s/slot, {spe} slots/epoch)", flush=True)
        capture(run, start, end, t0, summary, sps, spe)
    except BaseException as exc:
        manifest.update(status="failed", failure=type(exc).__name__)
        if rollout:
            # A partial rollout must not leave unmonitored model calls scheduled.
            manifest["idle_reset_failed"] = reset_services()
        finish_archive(run, manifest, summary)
        raise
    settle_capture(run, manifest, summary)


def reset_services(skip_idle=False):
    def reset(node):
        if skip_idle:
            try:
                status = request(manage.service_url(node) + "/v1/ai/status")
                if status.get("state") == "waiting_for_configuration" and not status.get("model"):
                    return
            except (OSError, ValueError):
                pass  # Reload unreachable services too.
        manage.reload_service(node)  # Stage 1 defaults clear AI_MODEL and LLM_MODEL.

    with ThreadPoolExecutor(max_workers=8) as pool:
        jobs = {v: pool.submit(reset, v + 1) for v in VALIDATORS}
    return [v for v, job in jobs.items() if job.exception()]


def archive_file(run, v, name, directory):
    archive = run / directory / f"{v}.jsonl"
    source = data_path(run, v) / name
    if not archive.is_file() and source.is_file():
        tmp = archive.with_suffix(".tmp")
        shutil.copyfile(source, tmp)
        tmp.replace(archive)
    return archive


def finish_archive(run, manifest, summary):
    (run / "attestation_events").mkdir(exist_ok=True)
    for v in VALIDATORS:
        archive_file(run, v, "attestation-events.jsonl", "attestation_events")
    # A filtered validator may have no eligible duties during the window.
    require_rounds = manifest.get("proposer_mode", "auto") == manifest.get("attester_mode", "auto") == "auto"
    (run / "rounds").mkdir(exist_ok=True)
    missing = []
    prompts = {}
    for v in manifest["agent_ids"]:
        archive = archive_file(run, v, "agent-rounds.jsonl", "rounds")
        if not archive.is_file():
            if require_rounds:
                missing.append(v)
            continue
        with archive.open() as log:
            line = log.readline()
        if not line.endswith("\n"):
            missing.append(v)
            continue
        system = json.loads(line)["request"]["messages"][0]["content"]
        prompts[v] = hashlib.sha256(system.encode()).hexdigest()
    manifest.update(missing_round_logs=missing, system_prompt_sha256=prompts, finished_at=time.time())
    spe = int(manifest.get("slots_per_epoch", 16))
    expected_duties = 16 * (spe + len(VALIDATORS))
    if manifest["status"] == "completed" and (
        missing or summary["duty_count"] != expected_duties or any(summary["missing_snapshots"].values())
    ):
        manifest["status"] = "incomplete"
    write(run / "chain_summary.json", summary)
    write(run / "manifest.json", manifest)


def settle_capture(run, manifest, summary, *, rescan=False):
    manifest.pop("failure", None)
    manifest["status"] = "settling"
    summary["settled_complete"] = False
    write(run / "manifest.json", manifest)
    try:
        complete = settle(run, manifest["start_slot"], summary, int(manifest.get("seconds_per_slot", 6)), int(manifest.get("slots_per_epoch", 16)))
        summary["settled_complete"] = complete
        manifest["status"] = "completed" if complete else "pending_settlement"
    except BaseException as exc:
        manifest.update(status="failed", failure=type(exc).__name__)
        raise
    finally:
        if rescan:
            manifest["idle_reset_failed"] = reset_services(skip_idle=True)
        finish_archive(run, manifest, summary)
    if manifest.get("idle_reset_failed"):
        raise RuntimeError(f"failed to reset validators {manifest['idle_reset_failed']}")


def rescan_settle(root, run_id):
    if not VALID_ID.fullmatch(run_id):
        raise ValueError("valid run_id required")
    run = root / "stage1-runs" / run_id
    manifest = json.loads((run / "manifest.json").read_text())
    for field, value in (("network", manage.NETWORK), ("prefix", manage.PREFIX),
                         ("subnet_prefix", manage.SUBNET_PREFIX)):
        if manifest.get(field, value) != value:
            raise ValueError("Run belongs to another cluster")
    summary = json.loads((run / "chain_summary.json").read_text())
    # Capture writes these together, even if interrupted before status changed to settling.
    capture_fields = {"local_blocks", "duty_count", "missing_snapshots"}
    if manifest["run_id"] != run_id or not capture_fields <= summary.keys():
        raise ValueError("expected a matching run with finished capture")
    settle_capture(run, manifest, summary, rescan=True)


def plans(args):
    rows = json.loads(args.schedule.read_text()) if args.schedule else [{}]
    seen = set()
    for row in rows:
        if set(row) - {"scenario", "run_id", "pair_id", "bg"}:
            raise ValueError("unexpected schedule key")
        plan = argparse.Namespace(**{**vars(args), **row})
        if plan.scenario not in SCENARIOS:
            raise ValueError("unknown scenario")
        for name in (plan.run_id, plan.pair_id):
            if not name or not VALID_ID.fullmatch(name):
                raise ValueError("valid run_id and pair_id required")
        if plan.run_id in seen:
            raise ValueError("duplicate run ID")
        seen.add(plan.run_id)
        if isinstance(plan.bg, str):
            plan.bg = [int(x) for x in plan.bg.split(",")]
        if len(plan.bg) != 2 or len(set(plan.bg)) != 2 or not set(plan.bg) <= set(VALIDATORS):
            raise ValueError("expected two distinct validator indices 0..15")
        yield plan


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--rescan-settle", metavar="RUN_ID", help="retry settlement for a finished capture")
    parser.add_argument("--run-id")
    parser.add_argument("--pair-id")
    parser.add_argument("--scenario", choices=SCENARIOS)
    parser.add_argument("--schedule", type=Path, help="JSON list of run_id, pair_id, scenario, bg objects")
    parser.add_argument("--bg", default="0,1")
    parser.add_argument("--block-delay-ms", type=int, default=1500)
    parser.add_argument("--vote-delay-ms", type=int, default=6500)
    parser.add_argument("--prompt-cache-key", help="shared agent cache key (default by view, MEV rate and delay mode; empty disables)")
    parser.add_argument("--allow-attest-wait", action="store_true")
    parser.add_argument("--proposer-mode", choices=("auto", "default"), default="auto")
    parser.add_argument("--attester-mode", choices=("auto", "default"), default="auto")
    parser.add_argument("--allow-ms-delay", action="store_true", help="enable millisecond waits for agents")
    parser.add_argument("--el-mev-blind", action="store_true", help="fold simulated EL/MEV silently into proposer/est rewards without mentioning MEV in prompts or schema")
    parser.add_argument("--el-mev-rate", type=int, default=0, help="simulated proposer Gwei/ms (0 disables)")
    parser.add_argument("--el-mev-cap-ms", type=int, default=2500, help="receipt offset cap (100..60000 ms)")
    parser.add_argument("--el-mev-threshold-ms", type=int, default=0, help="initial receipt delay earning no EL/MEV (ms)")
    parser.add_argument("--lead-slots", type=int, default=3)
    parser.add_argument("--timeout", type=int, default=15)
    parser.add_argument("--root", type=Path, default=ROOT)
    parser.add_argument("--post-settle-epochs", type=int, default=4)
    args = parser.parse_args()
    if args.el_mev_blind and args.el_mev_rate <= 0:
        parser.error("--el-mev-blind requires --el-mev-rate > 0")
    if not 0 <= args.el_mev_rate < 2**63 or not 100 <= args.el_mev_cap_ms <= 60000:
        parser.error("expected a nonnegative int64 EL/MEV rate and a cap of 100..60000 ms")
    if args.el_mev_threshold_ms < 0 or (args.el_mev_rate > 0 and args.el_mev_threshold_ms > args.el_mev_cap_ms):
        parser.error("EL/MEV threshold must be nonnegative and cannot exceed the cap when the rate is positive")
    if not (
        1 <= args.lead_slots <= 256
        and 1 <= args.timeout <= 300
        and min(args.post_settle_epochs, args.block_delay_ms, args.vote_delay_ms) >= 0
    ):
        parser.error("invalid delay, timeout, lead or settlement window")
    rescan = vars(args).pop("rescan_settle")
    if rescan is not None and (args.schedule or args.run_id or args.scenario or args.pair_id):
        parser.error("--rescan-settle cannot be combined with a schedule or new run")
    jobs = list(plans(args)) if rescan is None else []
    with manage.cluster_lock(args.root):
        manage.configure(args.root, stage1=True)
        if rescan is not None:
            rescan_settle(args.root, rescan)
        for job in jobs:
            execute(job)


if __name__ == "__main__":
    main()

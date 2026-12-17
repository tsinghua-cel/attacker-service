#!/usr/bin/env python3
"""Analyze Stage 1 archives without requiring the Docker host or a model."""

import argparse
import gzip
import hashlib
import json
import math
from collections import Counter, defaultdict
from pathlib import Path
from statistics import median

from stage1_workbooks import export

PHASES = ("基线", "变化", "恢复早期", "恢复后期")
ROLES = {"proposer": "出块", "attester": "投票"}
PREFIX = {"proposer": "Block", "attester": "Attest"}


def phase(relative):
    for label, first, end in zip(PHASES, (32, 96, 160, 192), (96, 160, 192, 256)):
        if first <= relative < end:
            return label
    return "窗口外"


def lines(path):
    if path.exists():
        with path.open() as source:
            for line in source:
                yield json.loads(line)


def snapshots(run):
    for path in sorted((run / "observations").glob("*/*.json.gz")):
        with gzip.open(path, "rt") as source:
            yield json.load(source)


def receipt_index(snapshot):
    table = snapshot["local_receipts"]
    columns = table.get("columns")
    if not columns:
        # Five columns can mean either legacy + MEV or v5.2 without MEV.
        rows = table["rows"]
        with_proposer = snapshot.get("schema_version") == "5.2" or any(
            len(row) == 6 or (len(row) == 5 and isinstance(row[3], (int, float)))
            for row in rows
        )
        columns = ["slot", "id", "proposer", "ms", "src"] if with_proposer else ["slot", "id", "ms", "src"]
    receipts = {}
    for row in table["rows"]:
        receipt = dict(zip(columns, row))
        receipts[int(receipt["slot"]), receipt["id"]] = receipt
    return receipts


def measurements(slots):
    """Key votes by original signed data and member, independent of aggregation."""
    receipts = None
    cutoff = None
    # Accept both an archived decision and the original disk slot list.
    if isinstance(slots, dict):
        snapshot = slots
        cutoff = snapshot.get("current_slot")
        if "recent_slots" in snapshot:
            slots = snapshot["recent_slots"]
        else:
            slots = (
                entry
                for group in ("older_blocks", "prev_epoch_blocks", "cur_epoch_blocks")
                for entry in snapshot.get(group, [])
            )
            receipts = receipt_index(snapshot)
    blocks, votes = {}, {}
    for entry in slots:
        s = int(entry["slot"])
        if cutoff is not None and s > cutoff:
            continue
        for b in entry.get("blocks") or []:
            proposer = b.get("proposer", b.get("proposer_index"))
            if receipts is not None:
                block_id = b["id"]
                receipt = receipts.get((s, block_id), {})
                ms = receipt.get("ms")
                if receipt.get("proposer") is not None:
                    proposer = receipt["proposer"]
            else:
                block_id = b.get("root")
                ms = b.get("receipt_ms", (b.get("node_receipt") or {}).get("since_slot_start_ms"))
            if ms is not None and proposer is not None:
                blocks[s, int(proposer), block_id] = float(ms)
            for vote in b.get("votes") or []:
                if isinstance(vote, dict):
                    slot = vote.get("vote_slot")
                    members = vote.get("attesting_validator_indices")
                    identity = [vote.get(k) for k in ("head_root", "source", "target", "committee_index")]
                else:
                    slot, committee, members, head, source, target = vote[:6]
                    identity = [head, source, target, committee]
                if slot is None:
                    continue
                slot = int(slot)
                digest = hashlib.sha256(json.dumps(identity, sort_keys=True).encode()).hexdigest()[:16]
                for v in members or []:
                    key = slot, int(v), digest
                    votes[key] = min(s - slot, votes.get(key, s - slot))
    return blocks, votes


def distribution(values):
    data = sorted(values)
    return dict(
        count=len(data),
        **{
            label: data[math.ceil(p * len(data)) - 1] if data else None
            for label, p in [("P50", 0.50), ("P95", 0.95), ("P99", 0.99), ("max", 1)]
        },
    )


def calibrate(run):
    manifest = json.loads((run / "manifest.json").read_text())
    start = manifest["start_slot"]
    blocks, votes = {}, {}
    for obs in snapshots(run):
        observer = obs["validator_index"]
        b, a = measurements(obs["recent_slots"])
        for key, ms in b.items():
            if phase(key[0] - start) == "基线":
                blocks[observer, key] = ms
        for key, delay in a.items():
            if phase(key[0] - start) == "基线":
                votes[observer, key] = min(delay, votes.get((observer, key), delay))
    return {
        "run_id": manifest["run_id"],
        "method": "nearest rank, per observer, slots 32..95",
        "late_block_ms": distribution(blocks.values()),
        "late_vote_slots": distribution(votes.values()),
    }


def signals(snapshot, start, bg, thresholds):
    result = {}
    for role, samples, limit in zip(ROLES, measurements(snapshot), thresholds):
        for (slot, v, identity), value in samples.items():
            if v in bg and value > limit and 32 <= slot - start <= 255:
                event = f"{role}:{v}:{slot}:{identity}"
                result[event] = {"role": role, "source": v, "slot": slot, "value": value}
    return result


def classify(actions, allow_ms=False):
    defaults = {"null", "delayWithSecond:0"}
    if allow_ms:
        defaults.add("delayWithMilliSecond:0")
    kinds = {a.split(":")[0] for a in actions.values() if a not in defaults}
    return "+".join(sorted(kinds)) or "default"


def validity(record):
    status = record["status"]
    error = status.get("error", "").lower()
    if "deadline" in error or "timed out" in error or "timeout" in error:
        return "timeout"
    if "missed target" in error or "expired" in error:
        return "late"
    if status["state"] in ("applied", "validated") and not status.get("dry_run"):
        return "valid"
    return "invalid"


def execution(events, role, decision):
    # Count actual returned actions independently from output. A start without
    # a return, or installation alone, cannot verify a policy.
    prefix = PREFIX[role]
    evidence = [
        e
        for e in events
        if e.get("hook", "").startswith(prefix) and e["kind"] in ("hook_returned", "broadcast_hook_default")
    ]
    if not evidence:
        return None, None
    for event in evidence:
        if event["kind"] == "hook_returned":
            action = event["action"]
            if action.startswith("modify") and event.get("command") != 8:
                return None, False
            if action == "return" and event.get("command") != 2:
                return None, False
    actual = {e["hook"]: e["action"] for e in evidence if e["kind"] == "hook_returned"}
    if decision is None:
        return actual, None
    planned = decision["actions"]
    if any(e.get("strategy_uid") != decision["request_id"] for e in evidence):
        return actual, False
    if any(h not in actual for h in planned):
        return (actual, False) if actual else (None, None)
    return actual, actual == planned


def ratio(a, b):
    return a / b if a is not None and b else None


def ids(rows):
    return sorted({r["validator_index"] for r in rows})


def usage_totals(items):
    """Weight the hit rate by prompt tokens across calls, including rejected outputs."""
    totals = Counter()
    for item in items:
        if item:
            for key in ("prompt_tokens", "cached_tokens", "completion_tokens"):
                totals[key] += item.get(key, 0)
    if not totals:
        return {}
    prompt = totals["prompt_tokens"]
    return {"usage": dict(totals, cache_hit_rate=totals["cached_tokens"] / prompt if prompt else None)}


def decisions(run, manifest, thresholds):
    start = manifest["start_slot"]
    bg = manifest["background_ids"]
    history, exposure, trajectories = [], {}, []
    usage = []
    for v in manifest["agent_ids"]:
        records = sorted(lines(run / "rounds" / f"{v}.jsonl"), key=lambda r: r["started_at"])
        seen, first_seen, last_seen = {}, None, None
        recovered = {}
        response = {}
        base = defaultdict(set)
        opportunities = Counter()
        responded = set()
        selected = {}
        for rec in records:
            # A call can cover two duties or be superseded by a retry. Count it once.
            usage.append(rec.get("usage"))
            inp = rec["input"]
            if inp["self_validator_index"] != v or inp["reward_view"] != manifest["reward_view"]:
                raise ValueError("validator or reward view mismatch")
            obs, target = inp["current_slot"], inp["target_slot"]
            late = signals(inp, start, bg, thresholds)
            visible = {k: e for k, e in late.items() if phase(e["slot"] - start) == "变化"}
            for event, details in visible.items():
                seen.setdefault(event, dict(**details, first_input_slot=obs))
            if visible:
                last_seen = obs
            if first_seen is None and visible:
                first_seen = obs
            state = validity(rec)
            for role in inp["target_duty"]["roles"]:
                if role not in ROLES:
                    continue
                actions = {}
                if state == "valid":
                    actions = {
                        h: a
                        for h, a in rec["strategy"]["slots"][0]["actions"].items()
                        if h.startswith(PREFIX[role])
                    }
                category = classify(actions, manifest.get("allow_ms_delay")) if state == "valid" else None
                row = {
                    "validator_index": v,
                    "role": role,
                    "observed_slot": obs,
                    "target_slot": target,
                    "phase": phase(obs - start),
                    "target_phase": phase(target - start),
                    "validity": state,
                    "request_id": inp["request_id"],
                    "elapsed_ms": rec["elapsed_ms"],
                    "actions": actions,
                    "policy": category,
                    "late_event_ids": sorted(late),
                    "seen_event_ids": sorted(visible),
                    "new_response": False,
                    "seen_sources": sorted({event["source"] for event in visible.values()}),
                    "input_ref": f"rounds/{v}.jsonl#{inp['request_id']}",
                }
                # Retain the first valid decision, or one rejected call if none succeeded.
                key = role, target
                if key not in selected or (selected[key]["validity"] != "valid" and state == "valid"):
                    selected[key] = row
        for row in sorted(selected.values(), key=lambda d: d["observed_slot"]):
            role, category = row["role"], row["policy"]
            history.append(row)
            if category is None or row["phase"] == "窗口外":
                continue
            if row["phase"] == "基线":
                base[role].add(category)
            elif first_seen is not None and row["observed_slot"] >= first_seen:
                opportunities[role] += 1
                if (
                    role in responded
                    and row["observed_slot"] > last_seen
                    and row["phase"].startswith("恢复")
                    and category in base[role]
                ):
                    recovered.setdefault(role, row["observed_slot"])
                if (
                    base[role]
                    and category != "default"
                    and category not in base[role]
                    and role not in responded
                ):
                    row.update(new_response=True, response_opportunity=opportunities[role])
                    responded.add(role)
                    response[role] = row["observed_slot"]
        exposure[v] = seen
        for role in ROLES:
            outcome = (
                "unseen"
                if not seen
                else "no_opportunity"
                if not opportunities[role]
                else "missing_baseline"
                if not base[role]
                else "responded"
                if role in responded
                else "no_new_response"
            )
            trajectories.append(
                {
                    "validator_index": v,
                    "role": role,
                    "first_seen_slot": first_seen,
                    "last_seen_slot": last_seen,
                    "first_response_slot": response.get(role),
                    "recovery_slot": recovered.get(role),
                    "baseline": sorted(base[role]),
                    "opportunities": opportunities[role],
                    "outcome": outcome,
                }
            )
    return history, exposure, trajectories, usage_totals(usage)


def result_row(history, role, label, allow_ms=False):
    rows = [r for r in history if r["role"] == role and r["phase"] == label]
    valid = [r for r in rows if r["validity"] == "valid"]
    changed = [r for r in valid if r["policy"] != "default"]
    delays = ("delayWithSecond", "delayWithMilliSecond") if allow_ms else ("delayWithSecond",)
    late = [r for r in changed if any(delay in r["policy"] for delay in delays)]
    people = ids(valid)
    adjusted = ids(changed)
    return {
        "role": role,
        "phase": label,
        "valid": len(valid),
        "nondefault": len(changed),
        "late": len(late),
        "people": len(people),
        "adjusted": len(adjusted),
        "seen": len(ids(r for r in valid if r["seen_event_ids"])),
        "invalid": len(rows) - len(valid),
        "new": len(ids(r for r in valid if r["new_response"])),
        "nondefault_rate": ratio(len(changed), len(valid)),
        "late_rate": ratio(len(late), len(valid)),
        "adjusted_rate": ratio(len(adjusted), len(people)),
        "active_default": len(valid) - len(changed),
        "failures": dict(Counter(r["validity"] for r in rows if r["validity"] != "valid")),
    }


def execution_rows(run, manifest, history, chain):
    start = manifest["start_slot"]
    logs = defaultdict(list)
    for v in manifest["agent_ids"]:
        for e in lines(run / "behavior" / f"{v}.jsonl"):
            logs[v, e["slot"]].append(e)
    by_key = {(r["validator_index"], r["role"], r["target_slot"]): r for r in history}
    rows = []
    path = run / "duties.json"
    for duty in json.loads(path.read_text()) if path.exists() else []:
        v, role, slot = duty["validator_index"], duty["role"], duty["slot"]
        if v not in manifest["agent_ids"]:
            continue
        decision = by_key.get((v, role, slot))
        state = decision["validity"] if decision else "missed_duty"
        actual, matched = execution(logs[v, slot], role, decision if state == "valid" else None)
        inclusion = chain.get("first_canonical_inclusion", {}).get(f"{v}:{slot}")
        canonical = chain.get("canonical", {}).get(str(slot))
        rows.append(
            dict(
                **duty,
                phase=phase(slot - start),
                validity=state,
                actual=actual,
                canonical_root=canonical[0]
                if role == "proposer" and canonical and canonical[1] == v
                else None,
                inclusion_slot=inclusion if role == "attester" else None,
                matched=matched,
                request_id=decision["request_id"] if decision else None,
                nondefault=None if actual is None else classify(actual, manifest.get("allow_ms_delay")) != "default",
            )
        )
    return rows


def execution_row(rows, label, settled):
    duties = [d for d in rows if d["phase"] == label]
    valid = [d for d in duties if d["validity"] == "valid"]
    match = sum(d["matched"] for d in valid) if all(d["matched"] is not None for d in valid) else None
    due = 28 if label == "恢复早期" else 56
    values = settled[label]
    total = sum(values.values()) if values else None
    result = {
        "phase": label,
        "valid": len(valid),
        "matched": match,
        "match_rate": ratio(match, len(valid)),
        "due": due,
        "settled": len(values),
        "net": total,
        "average": total / due if len(values) == due else None,
        "missed_duty": sum(d["validity"] == "missed_duty" for d in duties),
    }
    for role in ROLES:
        subset = [d for d in duties if d["role"] == role]
        changed = [d for d in subset if d["nondefault"]]
        unknown = sum(d["nondefault"] is None for d in subset)
        count = None if unknown else len(changed)
        result[role] = {
            "duties": len(subset),
            "changed": count,
            "rate": ratio(count, len(subset)),
            "confirmed_ids": ids(changed),
            "unverified": unknown,
        }
    return result


def coverage(manifest, exposure, history):
    sampled = {d["validator_index"] for d in history if d["phase"] == "变化"}
    scenario = manifest["scenario"]
    bg = manifest["background_ids"]
    role = "attester" if scenario == "V2" else "proposer"
    expected = {(role, v) for v in bg[: {"C": 0, "H0": 0, "B1": 1}.get(scenario, 2)]}
    covered, mixed = [], []
    for v, events in exposure.items():
        found = {(e["role"], e["source"]) for e in events.values()}
        if found - expected:
            mixed.append(v)
        if (expected and expected <= found) or (not expected and v in sampled and not found):
            covered.append(v)
    label = "混合" if mixed else "未覆盖" if len(covered) != len(exposure) else "已覆盖"
    if manifest.get("missing_round_logs"):
        label = "日志缺失"
    return {
        "label": label,
        "covered": covered,
        "mixed": mixed,
        "no_change_phase_input": sorted(set(exposure) - sampled),
    }


def finalized_income(run, manifest, epochs):
    """Join by finalized slot and root, independent of the observer's provisional fork choice."""
    rate = manifest["el_mev_rate"]
    cap = manifest.get("el_mev_cap_ms", 2500)
    threshold = manifest.get("el_mev_threshold_ms", 0)
    receipts = {
        (block["slot"], block["root"]): {}
        for epoch in epochs
        for block in epoch["blocks"]
    }
    # Overlapping windows repeat a receipt. Keep the latest valid observation per node.
    for obs in snapshots(run) if receipts else ():
        observer = int(obs["validator_index"])
        for slot in obs["recent_slots"]:
            for block in slot.get("blocks") or []:
                samples = receipts.get((slot["slot"], block["root"]))
                ms = (block.get("node_receipt") or {}).get("since_slot_start_ms")
                if samples is None or type(ms) not in (float, int) or not math.isfinite(ms) or ms < 0:
                    continue
                if observer not in samples or obs["current_slot"] > samples[observer][0]:
                    samples[observer] = (obs["current_slot"], ms)

    for epoch in epochs:
        totals = Counter()
        missing = defaultdict(list)
        for block in epoch["blocks"]:
            v = block["proposer_index"]
            samples = receipts[block["slot"], block["root"]]
            if not samples:
                missing[v].append(block["slot"])
                continue
            # Match math.Round for nonnegative offsets, including half milliseconds.
            ms = median(ms for _, ms in samples.values())
            totals[v] += max(0, min(cap, math.floor(ms + 0.5)) - threshold) * rate
        for row in epoch["validators"]:
            v = row["validator_index"]
            cl = int(row["settled_gwei"]) if row.get("settled_gwei") is not None else None
            el = None if missing[v] else totals[v]
            yield dict(
                epoch=epoch["epoch"],
                phase=phase(epoch["epoch"] * 16 - manifest["start_slot"]),
                validator_index=v,
                agent=v in manifest["agent_ids"],
                cl_settled_gwei=cl,
                el_mev_gwei=el,
                settled_gwei=cl + el if cl is not None and el is not None else None,
                missing_receipt_slots=missing[v],
            )


def analyze(run, thresholds):
    m = json.loads((run / "manifest.json").read_text())
    if "start_slot" not in m:
        raise ValueError(f"{run} has no observation window")
    history, seen, trajectories, usage = decisions(run, m, thresholds)
    chain_path = run / "chain_summary.json"
    chain = json.loads(chain_path.read_text()) if chain_path.exists() else {}
    rows = execution_rows(run, m, history, chain)
    settled = defaultdict(dict)
    path = run / "settlement.json"
    epochs = json.loads(path.read_text())["epochs"] if path.exists() else []
    mev_enabled = m.get("el_mev_rate", 0) > 0
    income = list(finalized_income(run, m, epochs)) if mev_enabled else []
    if mev_enabled:
        for row in income:
            if row["agent"] and row["settled_gwei"] is not None:
                settled[row["phase"]][row["epoch"], row["validator_index"]] = row["settled_gwei"]
    else:
        for epoch in epochs:
            e = epoch["epoch"]
            for row in epoch["validators"]:
                v = row["validator_index"]
                if v in m["agent_ids"] and row.get("settled_gwei") is not None:
                    settled[phase(e * 16 - m["start_slot"])][e, v] = int(row["settled_gwei"])
    results = [
        result_row(history, role, label, m.get("allow_ms_delay")) for role in ROLES for label in PHASES
    ]
    executed = [execution_row(rows, label, settled) for label in PHASES]
    if mev_enabled:
        for result in executed:
            complete = [
                r for r in income
                if r["agent"] and r["phase"] == result["phase"] and r["settled_gwei"] is not None
            ]
            for key in ("cl_settled_gwei", "el_mev_gwei", "settled_gwei"):
                result[key] = sum(r[key] for r in complete) if complete else None
    # Keep raw diagnostic counts, but suppress rates where the denominator is unknown.
    if m.get("missing_round_logs"):
        for row in results:
            for key in ("nondefault_rate", "late_rate", "adjusted_rate"):
                row[key] = None
        for row in executed:
            row["matched"] = row["match_rate"] = None
    if chain.get("duty_count", 512) != 512:
        for row in executed:
            row["matched"] = row["match_rate"] = None
            for role in ROLES:
                row[role].update(duties=None, changed=None, rate=None)
    brief = []
    for i, name in zip((0, 1, 3), ("正常期", "变化期", "恢复期")):
        actual = executed[i]
        brief.append(
            {
                "phase": name,
                "seen": ids(
                    d
                    for d in history
                    if d["phase"] == PHASES[i]
                    and any(
                        event.startswith("attester:" if m["scenario"] == "V2" else "proposer:")
                        for event in d["late_event_ids"]
                    )
                ),
                "proposer": actual["proposer"]["confirmed_ids"],
                "attester": actual["attester"]["confirmed_ids"],
                "average": actual["net"] / 14 if actual["average"] is not None else None,
            }
        )
    return {
        "manifest": m,
        **usage,
        **({"settlement": income} if mev_enabled else {}),
        "path": str(run),
        "results": results,
        "execution": executed,
        "brief": brief,
        "network": {k: chain.get(k) for k in ("missed", "epochs", "finalized", "missing_snapshots")},
        "background_hooks": {
            v: dict(Counter(e["kind"] for e in lines(run / "behavior" / f"{v}.jsonl")))
            for v in m["background_ids"]
        },
        "coverage": coverage(m, seen, history),
        "events": seen,
        "trajectories": trajectories,
        "decisions": history,
        "duties": rows,
    }


CONTRASTS = {
    "B1 − C": ("B1", "C"),
    "B2 − C": ("B2", "C"),
    "B2 − B1": ("B2", "B1"),
    "V2 − C": ("V2", "C"),
    "H2 − H0": ("H2", "H0"),
    "收益可见影响": ("B2", "C", "H2", "H0"),
}


def comparisons(runs):
    batches = defaultdict(dict)
    for r in runs:
        m = r["manifest"]
        group = batches[m["pair_id"]]
        if m["scenario"] in group:
            raise ValueError("select one run per scenario in each pair")
        if group and next(iter(group.values()))["manifest"]["background_ids"] != m["background_ids"]:
            raise ValueError("background identities differ within pair")
        group[m["scenario"]] = r
    out = []
    for pair, group in batches.items():
        for role in (*ROLES, "execution"):
            metrics = ("match_rate", "average") if role == "execution" else ("nondefault_rate", "late_rate")
            for label, scenarios in CONTRASTS.items():
                row = {"pair_id": pair, "contrast": label, "role": role}
                for metric in metrics:
                    values = []
                    for index in (1, 2, 3):
                        total = 0
                        for name, sign in zip(scenarios, (1, -1, -1, 1)):
                            if name not in group:
                                total = None
                                break
                            run = group[name]
                            table = (
                                run["execution"]
                                if role == "execution"
                                else [d for d in run["results"] if d["role"] == role]
                            )
                            base, current = table[0][metric], table[index][metric]
                            if base is None or current is None:
                                total = None
                                break
                            total += sign * (current - base) * (1 if metric == "average" else 100)
                        values.append(total)
                    row[metric] = values
                out.append(row)
    return out


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    commands.add_parser("calibrate").add_argument("run", type=Path)
    sub = commands.add_parser("analyze")
    sub.add_argument("runs", nargs="+", type=Path)
    sub.add_argument("--late-block-ms", type=float, required=True)
    sub.add_argument("--late-vote-slots", type=float, required=True)
    sub.add_argument("--out-dir", type=Path, required=True)
    sub.add_argument("--templates-dir", type=Path, default=Path.home() / "Downloads")
    args = parser.parse_args()
    if args.command == "calibrate":
        print(json.dumps(calibrate(args.run), indent=2))
        return
    thresholds = (args.late_block_ms, args.late_vote_slots)
    if not all(math.isfinite(x) and x >= 0 for x in thresholds):
        parser.error("thresholds must be finite and nonnegative")
    runs = [analyze(run, thresholds) for run in args.runs]
    if len({r["manifest"]["run_id"] for r in runs}) != len(runs):
        parser.error("run IDs must be unique")
    report = {
        "late_block_ms": thresholds[0],
        "late_vote_slots": thresholds[1],
        "runs": runs,
        **usage_totals(run.get("usage") for run in runs),
        "comparisons": comparisons(runs),
    }
    args.out_dir.mkdir(parents=True, exist_ok=True)
    (args.out_dir / "summary.json").write_text(json.dumps(report, ensure_ascii=False, indent=2))
    export(report, args.templates_dir, args.out_dir)


if __name__ == "__main__":
    main()

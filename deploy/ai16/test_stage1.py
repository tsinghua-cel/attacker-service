import argparse
import contextlib
import gzip
import hashlib
import io
import json
import os
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET
import zipfile
from pathlib import Path
from unittest.mock import patch

SCRIPT_DIR = str(Path(__file__).resolve().parent)
with patch.object(sys, "path", [SCRIPT_DIR, *sys.path]):
    import bounded_test
    import manage
    import stage1_analyze as analysis
    import stage1_deploy as deploy
    import stage1_run as runner


def settings(scenario="B2"):
    return argparse.Namespace(
        run_id="R1-" + scenario,
        pair_id="R1",
        scenario=scenario,
        bg=[0, 1],
        vote_delay_ms=6500,
        block_delay_ms=1500,
        timeout=15,
        lead_slots=3,
        allow_attest_wait=False,
        proposer_mode="auto",
        attester_mode="auto",
    )


def entry(slot, v=0, ms=1800, vote=None):
    votes = [] if vote is None else [{"vote_slot": vote, "attesting_validator_indices": [0, 1]}]
    return {
        "slot": slot,
        "blocks": [
            {
                "root": str(slot),
                "proposer_index": v,
                "votes": votes,
                "node_receipt": {"since_slot_start_ms": ms},
            }
        ],
    }


def record(uid, obs, target, slots, action=None, error=None):
    inp = {
        "current_slot": obs,
        "target_slot": target,
        "self_validator_index": 2,
        "request_id": uid,
        "recent_slots": slots,
        "target_duty": {"roles": ["proposer"]},
        "reward_view": "all",
    }
    actions = {"BlockBeforeBroadCast": action} if action else {}
    status = {"state": "error", "error": error} if error else {"state": "applied"}
    return {
        "started_at": obs,
        "elapsed_ms": 10,
        "status": status,
        "input": inp,
        "strategy": {"slots": [{"actions": actions}]},
    }


def fixture(root, scenario="B2"):
    args = settings(scenario)
    run = root / args.run_id
    for directory in ("rounds", "behavior", "observations/2"):
        (run / directory).mkdir(parents=True)
    runner.write(
        run / "manifest.json",
        dict(
            vars(args),
            start_slot=160,
            agent_ids=list(range(2, 16)),
            background_ids=args.bg,
            reward_view="all",
            status="completed",
        ),
    )
    for slot in (213, 214):
        obs = {
            "validator_index": 2,
            "current_slot": slot,
            "recent_slots": [entry(210, ms=40, vote=209), entry(212, ms=50, vote=209)],
        }
        (run / "observations/2" / f"{slot}.json.gz").write_bytes(gzip.compress(json.dumps(obs).encode()))
    change = [entry(256), entry(257, 1)] if scenario == "B2" else []
    action = "delayWithSecond:2" if change else None
    rounds = [
        record("a", 255, 258, [entry(256)]),
        record("b", 258, 261, change, action),
        record("c", 260, 263, change, error="context deadline exceeded"),
        record("d", 261, 264, change, error="bad JSON"),
    ]
    (run / "rounds/2.jsonl").write_text("".join(json.dumps(r) + "\n" for r in rounds))
    runner.write(
        run / "duties.json",
        [{"validator_index": 2, "slot": s, "role": "proposer"} for s in (258, 261, 263, 264, 265)],
    )
    evidence = [
        {"slot": 258, "kind": "broadcast_hook_default", "strategy_uid": "a", "hook": "BlockBeforeBroadCast"},
        {
            "slot": 261,
            "kind": "hook_returned" if change else "broadcast_hook_default",
            "strategy_uid": "b",
            "hook": "BlockBeforeBroadCast",
            "action": action,
        },
    ]
    (run / "behavior/2.jsonl").write_text("".join(json.dumps(e) + "\n" for e in evidence))
    epochs = [
        {
            "epoch": e,
            "validators": [{"validator_index": v, "settled_gwei": 10 if v >= 2 else 999} for v in range(16)],
        }
        for e in range(12, 26)
    ]
    epochs[-1]["validators"].pop()
    runner.write(run / "settlement.json", {"epochs": epochs})
    return run


class Stage1(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)

    def test_safe_settings(self):
        src = self.root / "legacy"
        dst = self.root / "new"
        original = "AI_API_KEY=fake=value\nNO_PROXY=example.org\nAI_TOKEN=x\n"
        src.write_text(original)
        with contextlib.redirect_stdout(io.StringIO()) as output:
            deploy.copy_settings(src, dst, 1)
        self.assertEqual(output.getvalue(), "")
        self.assertEqual(src.read_text(), original)
        self.assertEqual(dst.stat().st_mode & 0o777, 0o600)
        for token in (
            "AI_API_KEY=fake=value",
            "10.186.19.0/24",
            "10.186.0.0/16",
            "example.org",
            "172.23.0.1:10809",
            "AI_NODE_ID=node-01",
        ):
            self.assertIn(token, dst.read_text())
        with self.assertRaises(FileExistsError):
            deploy.copy_settings(src, dst, 1)

    def test_management(self):
        self.addCleanup(manage.configure)
        with patch.dict(os.environ, {}, clear=True):
            manage.configure(self.root)
            self.assertIn("10.186.18.61", manage.node_url(1))
            with self.assertRaises(ValueError):
                manage.configure(self.root, stage1=True)
            (self.root / "fresh").mkdir()
            runner.write(
                self.root / "fresh/deployment.json",
                {
                    "experiment": deploy.NETWORK,
                    "project": "stage1",
                    "prefix": "bfai16-stage1",
                    "subnet_prefix": "10.186.19",
                },
            )
            manage.configure(self.root, stage1=True)
            self.assertEqual(manage.service_name(16), "bfai16-stage1-attacker-16")
            self.assertIn("10.186.19.156", manage.service_url(16))
            os.environ["PREFIX"] = "test"
            manage.configure(self.root)
            self.assertEqual(manage.PREFIX, "test")

    def test_cluster_options(self):
        defaults = deploy.parse_args([])
        self.assertEqual((defaults.root, defaults.network, defaults.prefix, defaults.subnet),
                         (manage.LEGACY.with_name("attacker-ai16-stage1"), "attacker-ai16-stage1",
                          "bfai16-stage1", "10.186.19.0/24"))
        custom = deploy.parse_args(["--cluster", "a", "--root", str(self.root), "--network", "lab",
                                    "--prefix", "node", "--env-dir", "custom"])
        self.assertEqual((custom.root, custom.network, custom.prefix, custom.env_dir),
                         (self.root, "lab", "node", Path("custom")))
        alias = self.root / "alias"
        alias.symlink_to(manage.LEGACY)
        for key, values in {
            "--cluster": ["", "-x", "A", "a/b", "x" * 17],
            "--root": [manage.LEGACY, manage.LEGACY / "child", alias / "nested"],
            "--network": [manage.LEGACY.name, manage.EGRESS, "--help"],
            "--prefix": ["bfai16-20261210", manage.EGRESS, "bfai16-20261210-egress"],
            "--subnet": ["10.186.18.0/24", "10.186.18.0/23", "10.186.19.0/25",
                         "10.186.20.1/24", "::/24", "bad"],
        }.items():
            for value in values:
                for extra in ([], ["--teardown"]):
                    with self.subTest(key=key, value=value, extra=extra), contextlib.redirect_stderr(io.StringIO()):
                        with self.assertRaises(SystemExit):
                            deploy.parse_args([f"{key}={value}", *extra])

    def make_cluster(self, name, address):
        root = self.root / name
        (root / "fresh").mkdir(parents=True)
        runner.write(root / "fresh/deployment.json", dict(
            root=str(root), project="stage1", experiment="lab-" + name,
            prefix="nodes-" + name, subnet_prefix=address))
        return root

    def test_manifest_guards(self):
        root = self.make_cluster("a", "10.186.20")
        path = root / "fresh/deployment.json"
        valid = json.loads(path.read_text())
        for key, value in [("project", "other"), ("experiment", manage.LEGACY.name),
                           ("experiment", manage.EGRESS), ("prefix", "bfai16-20261210"),
                           ("subnet_prefix", "10.186.18"), ("root", str(self.root))]:
            runner.write(path, {**valid, key: value})
            with self.subTest(key=key, value=value), self.assertRaises(ValueError):
                manage.configure(root, stage1=True)
        path.unlink()
        runner.write(root / "deployment.json", valid)
        with self.assertRaises(ValueError):
            manage.configure(root, stage1=True)

    def test_independent_management(self):
        self.addCleanup(manage.configure)
        a = self.make_cluster("a", "10.186.20")
        b = self.make_cluster("b", "10.186.21")
        with manage.cluster_lock(a), patch.object(manage, "docker", return_value="id-b") as docker:
            with self.assertRaises(BlockingIOError):
                manage.main(["--root", str(a), "stop"])
            manage.main(["--root", str(b), "start"])
            self.assertIn("label=experiment=lab-b", docker.call_args_list[0].args)
            docker.assert_called_with("start", "id-b")
        with patch.object(manage, "status") as status:
            manage.main(["--root", str(a), "status"])
            status.assert_called_once()
            self.assertEqual(manage.NETWORK, "lab-a")

    def test_reload_targets_owned_container_id(self):
        self.addCleanup(manage.configure)
        root = self.make_cluster("a", "10.186.20")
        (root / "env").mkdir()
        (root / "env/node-01.env").write_text("AI_STRATEGY=ai-selfish\n")
        with (patch.object(manage, "docker", return_value="owned-id") as docker,
              patch.object(manage, "wait"), contextlib.redirect_stdout(io.StringIO())):
            manage.main(["--root", str(root), "reload", "--node", "1"])
        query, stop, remove, start, connect = [c.args for c in docker.call_args_list]
        self.assertIn("label=experiment=lab-a", query)
        self.assertEqual(stop, ("stop", "-t", "10", "owned-id"))
        self.assertEqual(remove, ("rm", "owned-id"))
        self.assertIn("--name=nodes-a-attacker-01", start)
        self.assertIn("--network=lab-a", start)
        self.assertIn("--ip=10.186.20.141", start)
        self.assertEqual(connect[-2:], (manage.EGRESS, "nodes-a-attacker-01"))

    def test_interrupted_deployment_requires_root_label(self):
        root = self.make_cluster("a", "10.186.20")
        (root / "fresh/deployment.json").rename(root / "fresh/pending.json")
        with self.assertRaises(ValueError):
            manage.configure(root, stage1=True)
        info = dict(Id="net-a", Name="lab-a", Labels={"experiment": "lab-a"},
                    IPAM={"Config": [{"Subnet": "10.186.20.0/24"}]})
        with patch.object(manage, "docker", return_value=json.dumps([info])) as docker:
            with self.assertRaises(ValueError):
                deploy.teardown(root)
            docker.assert_called_once_with("network", "inspect", "lab-a")
        info["Labels"]["stage1.root"] = str(root.resolve())
        with patch.object(manage, "docker", side_effect=[json.dumps([info]), "", "net-a"]) as docker:
            deploy.teardown(root)
            docker.assert_called_with("network", "rm", "net-a")
            self.assertTrue(root.exists())
            with self.assertRaises(ValueError):
                deploy.teardown(root)

    def test_teardown_ownership_and_archive(self):
        a = self.make_cluster("a", "10.186.20")
        b = self.make_cluster("b", "10.186.21")
        archive = self.root / "archive"
        network = dict(Id="net-a", Name="lab-a", Labels={"experiment": "lab-a", "stage1.root": str(a.resolve())},
                       IPAM={"Config": [{"Subnet": "10.186.20.0/24"}]})
        containers = {"lab-a": "a1 a2", "lab-b": "b1", manage.LEGACY.name: "old", manage.EGRESS: "egress"}

        def docker(*args):
            if args[:2] == ("network", "inspect"):
                return json.dumps([network])
            if args[0] == "ps":
                return containers[args[-1].split("=")[-1]]
            return ""

        with patch.object(manage, "docker", side_effect=docker) as calls:
            with self.assertRaises(ValueError):
                deploy.teardown(a, network="lab-b")
            with self.assertRaises(ValueError):
                deploy.teardown(a, archive_to=manage.LEGACY / "archive")
            calls.assert_not_called()
            network["Labels"]["experiment"] = "lab-b"
            with self.assertRaises(ValueError):
                deploy.teardown(a)
            self.assertEqual(calls.call_count, 1)
            network["Labels"]["experiment"] = "lab-a"
            deploy.main(["--teardown", "--root", str(a), "--archive-to", str(archive)])
            self.assertEqual([c.args for c in calls.call_args_list[1:]], [
                ("network", "inspect", "lab-a"),
                ("ps", "-aq", "--no-trunc", "--filter", "label=experiment=lab-a"),
                ("stop", "-t", "10", "a1", "a2"), ("rm", "a1", "a2"), ("network", "rm", "net-a")])
        self.assertFalse(a.exists())
        with self.assertRaises(ValueError):
            manage.configure(archive, stage1=True)
        for root in (archive, b):
            self.assertTrue((root / "fresh/deployment.json").is_file())

    def test_all_scenarios(self):
        for scenario in runner.SCENARIOS:
            args = settings(scenario)
            for v in args.bg:
                env = runner.overrides(args, v, 320)
                self.assertEqual((env["AI_MODEL"], env["LLM_MODEL"]), ("", ""))
                strategy = runner.background_strategy(args, v, 320)
                if scenario in ("C", "H0") or (scenario == "B1" and v == 1):
                    self.assertIsNone(strategy)
                    continue
                self.assertEqual([int(d["slot"]) for d in strategy["slots"]], list(range(416, 480)))
                self.assertEqual(strategy["validator"][0]["validator_index"], v)
                action = (
                    {"AttestBeforeBroadCast": "delayWithMilliSecond:6500"}
                    if scenario == "V2"
                    else {"BlockBeforeBroadCast": "delayWithMilliSecond:1500"}
                )
                self.assertEqual(strategy["slots"][0]["actions"], action)
            agent = runner.overrides(args, 3, 320)
            self.assertNotIn("AI_MODEL", agent)
            self.assertEqual(agent["AI_REWARD_VIEW"], "self_only" if scenario[0] == "H" else "all")
            self.assertEqual((agent["AI_START_OBSERVE_SLOT"], agent["AI_END_TARGET_SLOT"]), (352, 575))

    def test_schedule(self):
        args = settings()
        args.schedule = self.root / "schedule.json"
        row = {"run_id": "R1-H0", "scenario": "H0", "pair_id": "R1", "bg": "2,3"}
        runner.write(args.schedule, [row])
        self.assertEqual(next(iter(runner.plans(args))).bg, [2, 3])
        for rows in ([row, row], [dict(row, bg="3,3")], [dict(row, run_id="../legacy")]):
            runner.write(args.schedule, rows)
            with self.assertRaises(ValueError):
                list(runner.plans(args))

    def test_settlement(self):
        att = [
            {"validator_index": str(v), "head": "2", "source": "3", "target": "-1", "inactivity": "-5"}
            for v in range(16)
        ]
        block = {
            "proposer_index": 2,
            "reward": {"total": "20"},
            "sync": [{"validator_index": str(i), "reward": "-5" if i == 2 else "0"} for i in range(16)],
        }
        rows = runner.summarize_rewards(att, [block])
        self.assertEqual(rows[2]["settled_gwei"], 14)
        self.assertEqual(rows[1]["settled_gwei"], -1)
        with self.assertRaises(ValueError):
            runner.summarize_rewards(att[:-1], [block])

    def test_capture(self):
        with (
            patch.object(manage, "FRESH", self.root / "fresh"),
            patch.object(runner.time, "time", return_value=198),
        ):
            run = self.root / "R1-C"
            for sub in ("observations", "behavior"):
                (run / sub).mkdir(parents=True)
            for v in runner.VALIDATORS:
                path = runner.data_path(run, v)
                path.mkdir(parents=True)
                runner.write(
                    path / "observation.json",
                    {
                        "validator_index": v,
                        "current_slot": 32,
                        "recent_slots": [
                            {"slot": 32, "self_behavior": [{"kind": "hook_returned", "slot": 32}]}
                        ],
                    },
                )
            summary = {"errors": []}
            runner.capture(run, 32, 32, 0, summary)
            self.assertFalse(any(summary["missing_slots"].values()))
            self.assertEqual(len(list(analysis.snapshots(run))), 16)
            self.assertEqual(len(list((run / "behavior").glob("*.jsonl"))), 16)

    def test_calibration(self):
        result = analysis.calibrate(fixture(self.root))
        self.assertEqual(result["late_block_ms"]["count"], 2)
        self.assertEqual(result["late_block_ms"]["P95"], 50)
        self.assertEqual(result["late_vote_slots"]["count"], 2)
        self.assertEqual(result["late_vote_slots"]["max"], 1)

    def test_timing_cli(self):
        base = ["stage1_run.py", "--root", str(self.root), "--scenario", "C", "--pair-id", "R1", "--run-id", "R1-C"]
        for flags, expected in [
            ([], ("false", 0, 2500, 0, "false")),
            (["--el-mev-blind", "--el-mev-rate", "1000"], ("false", 1000, 2500, 0, "true")),
            (["--allow-ms-delay", "--el-mev-rate", "1000", "--el-mev-cap-ms", "100",
              "--el-mev-threshold-ms", "100"], ("true", 1000, 100, 100, "false")),
        ]:
            with (
                patch.object(sys, "argv", base + flags),
                patch.object(manage, "configure"),
                patch.object(runner, "execute") as execute,
            ):
                runner.main()
                plan = execute.call_args.args[0]
            for v in range(16):
                env = runner.overrides(plan, v, 160)
                keys = ("AI_ALLOW_MS_DELAY", "AI_EL_MEV_RATE_GWEI_PER_MS", "AI_EL_MEV_CAP_MS", "AI_EL_MEV_THRESHOLD_MS", "AI_EL_MEV_BLIND")
                if v in plan.bg:
                    self.assertTrue(set(keys).isdisjoint(env))
                else:
                    self.assertEqual(tuple(env[k] for k in keys), expected)
        for flags in (["--el-mev-blind"], ["--el-mev-blind", "--el-mev-rate", "0"],
                      ["--el-mev-rate", "-1"], ["--el-mev-rate", str(2**63)],
                      ["--el-mev-threshold-ms", "-1"],
                      ["--el-mev-rate", "1", "--el-mev-threshold-ms", "2501"],
                      ["--el-mev-cap-ms", "99"], ["--el-mev-cap-ms", "60001"]):
            with patch.object(sys, "argv", base + flags), contextlib.redirect_stderr(io.StringIO()):
                with self.assertRaises(SystemExit):
                    runner.main()

    def test_joint_experiment_cli(self):
        base = ["stage1_run.py", "--root", str(self.root), "--scenario", "C", "--pair-id", "R1",
                "--run-id", "R1-C", "--allow-attest-wait"]
        for pm in ("auto", "default"):
            for am in ("auto", "default"):
                argv = base + ["--proposer-mode", pm, "--attester-mode", am]
                with (patch.object(sys, "argv", argv), patch.object(manage, "configure"),
                      patch.object(runner, "execute") as execute):
                    runner.main()
                args = execute.call_args.args[0]
                for v in range(16):
                    env = runner.overrides(args, v, 160)
                    self.assertEqual(env["AI_ALLOW_ATTEST_GET_DATA"], "true")
                    self.assertEqual((env["AI_PROPOSER_MODE"], env["AI_ATTESTER_MODE"]), (pm, am))
                    self.assertEqual(env["AI_DATA_DIR"], "/data/ai/R1-C")
                    if v in args.bg or pm == am == "default":
                        self.assertEqual((env["AI_MODEL"], env["LLM_MODEL"]), ("", ""))
                    else:
                        self.assertNotIn("AI_MODEL", env)
                    if v not in args.bg:
                        self.assertTrue(env["AI_PROMPT_CACHE_KEY"].endswith(f"-aw1-pm{pm}-am{am}"))
                args.prompt_cache_key = "manual"
                self.assertEqual(runner.overrides(args, 2, 160)["AI_PROMPT_CACHE_KEY"], "manual")

    def test_filtered_round_archive(self):
        run = self.root / "partial"
        run.mkdir()
        manifest = dict(agent_ids=[2, 3], proposer_mode="auto", attester_mode="default", status="completed")
        with patch.object(manage, "FRESH", self.root / "fresh"):
            path = runner.data_path(run, 2)
            path.mkdir(parents=True)
            log = {"request": {"messages": [{"content": "test"}]}}
            (path / "agent-rounds.jsonl").write_text(json.dumps(log) + "\n")
            runner.finish_archive(run, manifest, dict(duty_count=512, missing_snapshots={}))
        self.assertEqual(manifest["missing_round_logs"], [])
        self.assertEqual(manifest["status"], "completed")
        self.assertEqual(list(manifest["system_prompt_sha256"]), [2])

    def test_prompt_cache_key(self):
        for scenario, view in (("B2", "all"), ("H2", "self_only")):
            args = settings(scenario)
            args.el_mev_rate, args.allow_ms_delay = 1000, True
            keys = {runner.overrides(args, v, 160)["AI_PROMPT_CACHE_KEY"] for v in range(2, 16)}
            self.assertEqual(keys, {f"ai-selfish-v52-{view}-mev1000-ms1"})
            self.assertNotIn("AI_PROMPT_CACHE_KEY", runner.overrides(args, 0, 160))
            args.el_mev_threshold_ms = 20
            self.assertEqual(runner.overrides(args, 2, 160)["AI_PROMPT_CACHE_KEY"],
                             f"ai-selfish-v52-{view}-mev1000-ms1-thr20")
        for override in ("experiment", ""):
            argv = ["stage1_run.py", "--root", str(self.root), "--scenario", "C", "--pair-id", "R1",
                    "--run-id", "R1-C", "--prompt-cache-key", override]
            with (patch.object(sys, "argv", argv), patch.object(manage, "configure"),
                  patch.object(runner, "execute") as execute):
                runner.main()
                plan = execute.call_args.args[0]
            self.assertEqual(runner.overrides(plan, 3, 160)["AI_PROMPT_CACHE_KEY"], override)

    def test_v3_v4_usage_and_measurements(self):
        old = fixture(self.root, "C")
        new = fixture(self.root)
        vote = [256, 0, [0, 1], "0x12345678", "14:0xabcdef00", "16:0x12345678"]
        blocks = [
            {"slot": slot, "blocks": [{"root": str(slot), "proposer": 0, "receipt_ms": ms,
                                       "votes": [vote, [256, 0, None, None, None, None, "unknown"]]}]}
            for slot, ms in ((258, 1800.1), (259, None))
        ]
        for slots in (blocks, [entry(258, ms=1800.1, vote=256), entry(259, ms=None, vote=256)]):
            arrivals, votes = analysis.measurements(slots)
            self.assertEqual(arrivals, {(258, 0, "258"): 1800.1})
            self.assertEqual(sorted(votes.values()), [2, 2])
        path = new / "rounds/2.jsonl"
        records = list(analysis.lines(path))
        for r in records:
            r["input"].update(schema_version="4.0", recent_slots=blocks)
        records[1]["input"]["target_duty"]["roles"].append("attester")
        records[1]["usage"] = dict(prompt_tokens=3000, cached_tokens=2000, completion_tokens=80)
        records[3]["usage"] = dict(prompt_tokens=1000, cached_tokens=0, completion_tokens=20)
        path.write_text("".join(json.dumps(r) + "\n" for r in records))
        out = self.root / "out"
        argv = ["stage1_analyze.py", "analyze", str(old), str(new), "--late-block-ms", "1000",
                "--late-vote-slots", "1", "--out-dir", str(out)]
        # Exercise both report formats even without the Excel templates.
        with (patch.object(sys, "argv", argv), patch("stage1_workbooks.full"), patch("stage1_workbooks.brief")):
            analysis.main()
        report = json.loads((out / "summary.json").read_text())
        expected = dict(prompt_tokens=4000, cached_tokens=2000, completion_tokens=100, cache_hit_rate=0.5)
        self.assertNotIn("usage", report["runs"][0])
        self.assertEqual(report["usage"], expected)
        self.assertEqual(report["runs"][1]["usage"], expected)
        self.assertEqual(len(report["runs"][1]["decisions"][1]["late_event_ids"]), 3)
        summary = (out / "summary.md").read_text()
        for value in ("prompt_tokens 4000", "cached_tokens 2000", "completion_tokens 100", "cache_hit_rate 50.00%"):
            self.assertIn(value, summary)
        self.assertIsNone(analysis.usage_totals([{"prompt_tokens": 0}])["usage"]["cache_hit_rate"])

    def test_receipt_columns_by_version(self):
        for version in ("5.0", "5.1", "5.2"):
            for mev in (False, True):
                for header in ("absent", "standard", "reordered"):
                    with self.subTest(version=version, mev=mev, header=header):
                        block = dict(id="17#a", votes=[[16, 0, [4], "16", None, None]])
                        row = dict(slot=17, id="17#a")
                        if version == "5.2":
                            row["proposer"] = 7
                        else:
                            block["proposer"] = 7
                        row.update(ms=234.5, src="g")
                        if mev:
                            row["el_mev"] = "12345"
                        columns = list(row)
                        if header == "reordered":
                            columns.reverse()
                        table = {"rows": [[row[k] for k in columns]]}
                        if header != "absent":
                            table["columns"] = columns
                        snapshot = dict(schema_version=version, local_receipts=table,
                                        cur_epoch_blocks=[dict(slot=17, blocks=[block])])
                        arrivals, votes = analysis.measurements(snapshot)
                        self.assertEqual(arrivals, {(17, 7, "17#a"): 234.5})
                        self.assertEqual(list(votes.values()), [1])

    def test_v5_archive_measurements(self):
        run = fixture(self.root)
        vote = [254, 0, [0, 1], "254", "14:0x12345678", "15:240"]
        snapshot = dict(
            schema_version="5.0",
            older_blocks=[{"slot": 239, "blocks": [{"id": "239", "proposer": 0}]}],
            prev_epoch_blocks=[{"slot": 255, "blocks": [{"id": "255", "proposer": 1, "votes": [vote]}]}],
            cur_epoch_blocks=[
                {"slot": 256, "blocks": [
                    {"id": "256", "proposer": 0, "votes": [vote]},
                    {"id": "256#a", "proposer": 1, "votes": [[254, 0, [1], "254#a", None, None]]},
                ]},
                {"slot": 257, "blocks": [{"id": "257", "proposer": 0, "votes": None}]},
                {"slot": 259, "blocks": [{"id": "259", "proposer": 0, "votes": [[256, 0, [0], "256", None, None]]}]},
            ],
            local_receipts={
                "columns": ["slot", "id", "ms", "src", "el_mev"],
                "rows": [[239, "239", 20, "g", "20"], [255, "255", 30, "b", "30"],
                         [256, "256#a", 1800.1, "g", "0"], [256, "256", 1100, "g", "1100"],
                         [257, "257", None, None, None], [259, "259", 2000, "g", "2000"]],
            },
        )
        arrivals, votes = analysis.measurements(dict(snapshot, current_slot=258))
        self.assertEqual(arrivals, {(239, 0, "239"): 20, (255, 1, "255"): 30,
                                    (256, 0, "256"): 1100, (256, 1, "256#a"): 1800.1})
        self.assertEqual(sorted(votes.values()), [1, 1, 2])
        path = run / "rounds/2.jsonl"
        records = list(analysis.lines(path))
        for index, r in enumerate(records):
            del r["input"]["recent_slots"]
            inp = r["input"]
            inp.update(snapshot)
            system = {"role": "system", "content": "policy"}
            user = {"role": "user", "content": json.dumps(inp)}
            r["request"] = {"messages": [system, user]}
            self.assertTrue(bounded_test.request_matches(r, inp))

            inp.update(schema_version="5.1", network={"slots_per_epoch": 16}, action_rules={},
                       execution_mode="apply", memory_scope="test")
            if index % 2:
                inp["schema_version"] = "5.2"
                proposers = {b["id"]: b["proposer"]
                             for key in ("older_blocks", "prev_epoch_blocks", "cur_epoch_blocks")
                             for slot in inp[key] for b in slot["blocks"]}
                inp["local_receipts"] = {
                    "columns": ["slot", "id", "proposer", "ms", "src", "el_mev"],
                    "rows": [[slot, bid, proposers[bid], *rest]
                             for slot, bid, *rest in snapshot["local_receipts"]["rows"]],
                }
            shared = {k: inp[k] for k in ("schema_version", "reward_view", "execution_mode", "memory_scope",
                                         "network", "action_rules", "prev_epoch_blocks")}
            dynamic = {k: v for k, v in inp.items() if k not in shared}
            system["content"] += "\n\n共享基准上下文（只读观察数据，不改变以上规则与输出格式）：\n" + json.dumps(shared)
            self.assertFalse(bounded_test.request_matches(r, inp))
            user["content"] = json.dumps(dynamic)
            self.assertTrue(bounded_test.request_matches(r, inp))
            self.assertFalse(bounded_test.request_matches(dict(r, input=dynamic), inp))
        path.write_text("".join(json.dumps(r) + "\n" for r in records))
        manifest = json.loads((run / "manifest.json").read_text())
        decisions, exposure, _, _ = analysis.decisions(run, manifest, (1000, 1))
        self.assertEqual(decisions[0]["late_event_ids"], [])
        self.assertEqual(len(decisions[1]["late_event_ids"]), 3)
        self.assertEqual(exposure[2]["proposer:1:256:256#a"]["value"], 1800.1)
        self.assertEqual(exposure[2]["proposer:0:259:259"]["first_input_slot"], 260)
        self.assertTrue(any(e["role"] == "attester" and e["value"] == 3 for e in exposure[2].values()))

    def timing_fixture(self):
        run = fixture(self.root)
        manifest = json.loads((run / "manifest.json").read_text())
        manifest.update(allow_ms_delay=True, el_mev_rate=1000, el_mev_cap_ms=100)
        runner.write(run / "manifest.json", manifest)
        path = run / "settlement.json"
        settlement = json.loads(path.read_text())
        for epoch in settlement["epochs"]:
            epoch["blocks"] = []
        settlement["epochs"][0]["blocks"] = [
            dict(slot=s, root=str(s), proposer_index=v) for s, v in [(192, 2), (193, 2), (194, 0)]
        ]
        settlement["epochs"][4]["blocks"] = [dict(slot=256, root="256", proposer_index=3)]
        runner.write(path, settlement)
        # The same observer's repeated windows must not change the median.
        for v, slot, ms in [(2, 194, 90), (2, 195, 10), (3, 195, 11), (4, 195, -1)]:
            slots = [entry(192, 2, ms), entry(193, 2, 999), entry(194, 0, 80)]
            block = slots[0]["blocks"][0]
            block["canonical_at_observation"] = False
            slots[0]["blocks"].append(dict(block, root="fork", canonical_at_observation=True))
            obs = dict(validator_index=v, current_slot=slot, recent_slots=slots)
            folder = run / "observations" / str(v)
            folder.mkdir(exist_ok=True)
            (folder / f"{slot}.json.gz").write_bytes(gzip.compress(json.dumps(obs).encode()))
        return run

    def test_finalized_income_threshold(self):
        run = self.timing_fixture()
        manifest = json.loads((run / "manifest.json").read_text())
        # Validator 2 has receipts at 10.5 and 999 ms, validator 0 at 80 ms.
        for threshold, expected2, expected0 in [
            (0, 111000, 80000),
            (5, 101000, 75000),
            (80, 20000, 0),
            (100, 0, 0),
        ]:
            with self.subTest(threshold=threshold):
                manifest["el_mev_threshold_ms"] = threshold
                runner.write(run / "manifest.json", manifest)
                report = analysis.analyze(run, (1000, 1))
                rows = {r["validator_index"]: r for r in report["settlement"] if r["epoch"] == 12}
                self.assertEqual(rows[2]["el_mev_gwei"], expected2)
                self.assertEqual(rows[2]["settled_gwei"], expected2 + 10)
                self.assertEqual(rows[0]["el_mev_gwei"], expected0)

    def test_finalized_income(self):
        run = self.timing_fixture()
        raw = (run / "settlement.json").read_bytes()
        report = analysis.analyze(run, (1000, 1))
        self.assertEqual(raw, (run / "settlement.json").read_bytes())
        rows = {(r["epoch"], r["validator_index"]): r for r in report["settlement"]}
        self.assertEqual(rows[12, 2]["cl_settled_gwei"], 10)
        self.assertEqual(rows[12, 2]["el_mev_gwei"], 111000)
        self.assertEqual(rows[12, 2]["settled_gwei"], 111010)
        self.assertEqual(rows[12, 0]["el_mev_gwei"], 80000)
        self.assertEqual(rows[13, 2]["settled_gwei"], 10)
        self.assertEqual(rows[16, 3]["missing_receipt_slots"], [256])
        self.assertIsNone(rows[16, 3]["el_mev_gwei"])
        self.assertIsNone(rows[16, 3]["settled_gwei"])
        self.assertEqual(rows[16, 3]["cl_settled_gwei"], 10)
        baseline, change = report["execution"][:2]
        self.assertEqual((baseline["cl_settled_gwei"], baseline["el_mev_gwei"]), (560, 111000))
        self.assertEqual(baseline["net"], 111560)
        self.assertEqual(baseline["average"], 111560 / 56)
        self.assertEqual(report["brief"][0]["average"], 111560 / 14)
        self.assertEqual(change["settled"], 55)
        self.assertIsNone(change["average"])
        for enabled, late, changed in [(True, 1, 1), (False, 0, 2)]:
            log = run / "rounds/2.jsonl"
            rounds = [record(str(n), 258 + n, 261 + n, [], f"delayWithMilliSecond:{n}") for n in (0, 1)]
            log.write_text("".join(json.dumps(r) + "\n" for r in rounds))
            manifest = dict(report["manifest"], allow_ms_delay=enabled, el_mev_rate=0)
            runner.write(run / "manifest.json", manifest)
            with patch.object(analysis, "snapshots", side_effect=AssertionError):
                pure = analysis.analyze(run, (1000, 1))
            self.assertNotIn("settlement", pure)
            self.assertEqual(pure["execution"][0]["average"], 10)
            self.assertEqual(pure["results"][1]["late"], late)
            self.assertEqual(pure["results"][1]["nondefault"], changed)

    def test_timing_workbooks(self):
        templates = Path.home() / "Downloads"
        if not (templates / "第一阶段实验方案.xlsx").exists():
            self.skipTest("requires the two original Excel specifications")
        run = self.timing_fixture()
        out = self.root / "out"
        argv = ["stage1_analyze.py", "analyze", str(run), "--late-block-ms", "1000",
                "--late-vote-slots", "1", "--out-dir", str(out)]
        with patch.object(sys, "argv", argv):
            analysis.main()
        self.assertIn("|基线|560|111000|111560|", (out / "summary.md").read_text())
        data = json.loads((out / "summary.json").read_text())
        self.assertEqual(data["runs"][0]["settlement"][2]["settled_gwei"], 111010)
        for name, number in [("stage1.xlsx", 7), ("R1-B2-brief.xlsx", 2)]:
            with zipfile.ZipFile(out / name) as z:
                sheet = ET.fromstring(z.read(f"xl/worksheets/sheet{number}.xml"))
                cells = {c.get("r"): c.findtext("{*}v") for c in sheet.iterfind(".//{*}c")}
                self.assertEqual([cells[k + "1"] for k in "FGH"], ["cl_settled_gwei", "el_mev_gwei", "settled_gwei"])
                self.assertEqual([cells[k + "4"] for k in "FGH"], ["10", "111000", "111010"])
            try:
                import openpyxl
            except ImportError:
                continue
            book = openpyxl.load_workbook(out / name, data_only=True)
            self.assertEqual(book["收益明细"]["H4"].value, 111010)
            book.close()

    def test_execution_and_phasing(self):
        r = analysis.analyze(fixture(self.root), (1000, 1))
        baseline, change = r["results"][:2]
        self.assertEqual((baseline["active_default"], baseline["seen"]), (1, 0))
        self.assertEqual((change["new"], change["seen"], change["nondefault"]), (1, 1, 1))
        self.assertEqual(change["failures"], {"timeout": 1, "invalid": 1})
        self.assertEqual(r["coverage"]["covered"], [2])
        self.assertEqual(r["decisions"][1]["seen_sources"], [0, 1])
        self.assertEqual(r["execution"][0]["valid"], 0)
        e = r["execution"][1]
        self.assertEqual((e["valid"], e["matched"], e["missed_duty"]), (2, 2, 1))
        self.assertIsNone(e["proposer"]["changed"])
        self.assertEqual(r["brief"][1]["proposer"], [2])
        self.assertEqual(r["brief"][1]["average"], 40)
        self.assertEqual([x["settled"] for x in r["execution"]], [56, 56, 28, 55])
        self.assertIsNone(r["execution"][3]["average"])
        self.assertEqual(r["execution"][2]["average"], 10)

    def test_comparisons_and_workbooks(self):
        templates = Path.home() / "Downloads"
        runs = [fixture(self.root, s) for s in ("C", "B2")]
        out = self.root / "out"
        argv = [
            "stage1_analyze.py",
            "analyze",
            *map(str, runs),
            "--late-block-ms",
            "1000",
            "--late-vote-slots",
            "1",
            "--out-dir",
            str(out),
        ]
        if not (templates / "第一阶段实验方案.xlsx").exists():
            self.skipTest("requires the two original Excel specifications")
        with patch.object(sys, "argv", argv):
            analysis.main()
        data = json.loads((out / "summary.json").read_text())
        self.assertEqual(data["comparisons"][1]["nondefault_rate"], [100, None, None])
        for name, number, cell, expected in [
            ("stage1.xlsx", 5, "E10", 100),
            ("stage1.xlsx", 6, "P14", 10),
            ("R1-B2-brief.xlsx", 1, "F22", 40),
        ]:
            with zipfile.ZipFile(out / name) as z:
                sheet = ET.fromstring(z.read(f"xl/worksheets/sheet{number}.xml"))
                self.assertEqual(float(sheet.find(f".//{{*}}c[@r='{cell}']/{{*}}v").text), expected)
            try:
                import openpyxl
            except ImportError:
                continue
            book = openpyxl.load_workbook(out / name, data_only=True)
            self.assertEqual(book.worksheets[number - 1][cell].value, expected)
            book.close()

    @patch.object(sys, "path", [SCRIPT_DIR, *sys.path])
    @patch.dict(sys.modules)
    def test_full_deployment_docker_arguments(self):
        # From the repository root, unittest has already loaded deploy/ as a namespace package.
        sys.modules.pop("deploy", None)
        try:
            import deploy as clients
            import direct_base as base
        except ModuleNotFoundError as exc:
            if exc.name != "cryptography":
                raise
            self.skipTest("deployment host requires cryptography")
        old = self.root / "legacy"
        stage = self.root / "new"
        ref = self.root / "config"
        for folder in (ref, old / "bin", old / "env"):
            folder.mkdir(parents=True)
        (ref / "config.yml").write_text(
            "SECONDS_PER_SLOT: 3\nSLOTS_PER_EPOCH: 32\nGENESIS_FORK_VERSION: 0x20000000"
        )
        runner.write(ref / "genesis.json", {"config": {}, "timestamp": "0xff"})
        for name in ("prysmctl", "beacon-chain"):
            (old / "bin" / name).write_text("legacy")
        for node in range(1, 17):
            (old / f"env/node-{node:02d}.env").write_text("AI_API_KEY=sample-secret\nAI_MODEL=fixture\n")
        binary = self.root / "attacker"
        binary.write_text("new")
        calls = []

        def docker(*args):
            calls.append(" ".join(map(str, args)))
            if args[0] == "run":
                for arg in args[1:]:
                    if arg in base.IMAGES.values():
                        break
                    if arg not in ("-d", "--rm"):
                        self.assertRegex(arg, r"^--[a-z-]+=")
            if args[:2] == ("network", "inspect"):
                return "[]"
            if args[0] == "exec":
                return "mysqld is alive"
            return ""

        # Run the actual genesis and startup flow, replacing only the Docker and geth transports.
        with (
            patch.multiple(deploy, ROOT=stage, LEGACY=old, REFERENCE=ref),
            patch.multiple(
                base,
                docker=docker,
                rpc=lambda *a: {"enode": "enode://key@ip"},
                ROOT=base.ROOT,
                REF=base.REF,
                PREFIX=base.PREFIX,
                NETWORK=base.NETWORK,
                SUBNET=base.SUBNET,
                start_clients=clients.start_clients,
            ),
            contextlib.redirect_stdout(io.StringIO()) as output,
        ):
            deploy.deploy(binary)
            with self.assertRaises(FileExistsError):
                deploy.deploy(binary)
        self.assertNotIn("sample-secret", output.getvalue() + " ".join(calls))
        self.assertTrue(all(str(old) not in c and "10.186.18." not in c for c in calls))
        self.assertEqual(len([c for c in calls if c.startswith("run -d")]), 65)
        self.assertEqual(len([c for c in calls if "connect --gw-priority 1 " + manage.EGRESS in c]), 16)
        config = (stage / "fresh/config/node-16.toml").read_text()
        for address in ("10.186.19.36:8545", "10.186.19.76:3500", "10.186.19.3:3306"):
            self.assertIn(address, config)
        self.assertEqual((stage / "bin/attacker").read_text(), "new")
        self.assertEqual(
            (old / "env/node-01.env").read_text(), "AI_API_KEY=sample-secret\nAI_MODEL=fixture\n"
        )

        self.addCleanup(manage.configure)
        calls.clear()
        beacon_binary = self.root / "beacon-patched"
        beacon_binary.write_text("patched")

        def launch(name):
            subnet = "10.186.20" if name == "a" else "10.186.21"
            flags = ["--beacon-binary", str(beacon_binary)] if name == "a" else []
            deploy.main(["--binary", str(binary), "--cluster", name, "--subnet", subnet + ".0/24", *flags])

        with (
            patch.multiple(deploy, LEGACY=old, REFERENCE=ref),
            patch.multiple(base, docker=docker, rpc=lambda *a: {"enode": "enode://key@ip"}),
            contextlib.redirect_stdout(io.StringIO()),
            runner.ThreadPoolExecutor(max_workers=2) as pool,
        ):
            list(pool.map(launch, ["a", "b"]))
        for name, subnet in [("a", "10.186.20"), ("b", "10.186.21")]:
            network = "attacker-ai16-stage1-" + name
            prefix = "bfai16-stage1-" + name
            root = old.with_name(network).resolve()
            self.assertEqual((root / "bin/beacon-chain").read_text(), "patched" if name == "a" else "legacy")
            self.assertTrue((root / "logs").is_dir())
            self.assertTrue((root / "fresh/logs").is_dir())
            self.assertIn(subnet + ".0/24", (root / "env/node-01.env").read_text())
            with patch.dict(os.environ, NETWORK=manage.EGRESS, PREFIX="other", SUBNET_PREFIX="10.186.18"):
                manage.configure(root, stage1=True)
            self.assertEqual((manage.ROOT, manage.NETWORK, manage.PREFIX), (root, network, prefix))
            self.assertEqual(manage.service_url(1), f"http://{subnet}.141:19100")
            self.assertEqual(manage.node_url(16), f"http://{subnet}.76:3500")
            jobs = [c for c in calls if c.startswith("run -d") and f"--network={network} " in c]
            self.assertEqual(len(jobs), 65)
            for job in jobs:
                self.assertIn("--name=" + prefix + "-", job)
                self.assertIn("--ip=" + subnet + ".", job)
                self.assertIn("--label=experiment=" + network, job)
                self.assertIn(str(root) + "/", job)

    def reward_api(self, path, body=None):
        if path.startswith("beacon/headers/"):
            slot = int(path.split("/")[-1])
            return {
                "data": {
                    "header": {
                        "message": {
                            "slot": str(slot),
                            "proposer_index": "2",
                            "parent_root": str(slot - 2),
                        }
                    }
                }
            }
        if "attestations/" in path:
            self.assertEqual(body, [])
            data = {
                "total_rewards": [
                    {
                        "validator_index": str(i),
                        "head": "1",
                        "source": "0",
                        "target": "2",
                        "inactivity": "-1",
                    }
                    for i in range(16)
                ]
            }
        elif "blocks/" in path:
            data = {"proposer_index": "2", "total": "3"}
        elif "sync_committee/" in path:
            self.assertEqual(body, [])
            data = [{"validator_index": str(i), "reward": "-1"} for i in range(16)]
        else:
            self.assertIn("validator_balances", path)
            data = [{"index": str(i), "balance": "100"} for i in range(16)]
        return {"finalized": True, "data": data}

    def test_settlement_api_and_canonical_gap(self):
        with patch.object(runner, "beacon", self.reward_api):
            history = runner.finalized_history(160, {"epoch": "11", "root": "176"})
            result = runner.settle_epoch(10, history)
        self.assertIs(result["attestation_api_finalized"], True)
        self.assertEqual(len(result["blocks"]), 8)
        self.assertEqual(result["validators"][2]["settled_gwei"], 18)
        self.assertEqual(result["validators"][3]["settled_gwei"], -6)

    def test_prysm_attestation_finality(self):
        history = {96: ("first", 2), 111: ("last", 2)}
        checkpoint = {"epoch": "8"}
        provisional = {"attestations/6"}
        optimistic = set()

        def request(url, body=None):
            path = url.split("/eth/v1/")[1]
            response = self.reward_api(path, body)
            endpoint = path.removeprefix("beacon/rewards/")
            response["finalized"] = endpoint not in provisional
            response["execution_optimistic"] = endpoint in optimistic
            return response

        with patch.object(runner, "request", request):
            result = runner.settle_epoch(6, history, checkpoint)
            self.assertIs(result["attestation_api_finalized"], False)
            self.assertEqual(result["validators"][2]["settled_gwei"], 6)
            for cp, blocks in [(None, history), ({"epoch": "7"}, history), (checkpoint, {})]:
                with self.subTest(checkpoint=cp, blocks=blocks), self.assertRaisesRegex(
                    ValueError, "attestation rewards still provisional"
                ):
                    runner.settle_epoch(6, blocks, cp)
            for endpoint in ("blocks/last", "sync_committee/last"):
                provisional.add(endpoint)
                with self.subTest(endpoint=endpoint), self.assertRaisesRegex(ValueError, "block rewards"):
                    runner.settle_epoch(6, history, checkpoint)
                provisional.remove(endpoint)
            for endpoint in ("attestations/6", "blocks/last", "sync_committee/last"):
                optimistic.add(endpoint)
                with self.subTest(endpoint=endpoint), self.assertRaisesRegex(ValueError, "optimistic"):
                    runner.settle_epoch(6, history, checkpoint)
                optimistic.remove(endpoint)

    def test_rescan_settle(self):
        run = self.root / "stage1-runs/R1-C"
        (run / "rounds").mkdir(parents=True)
        runner.write(
            run / "manifest.json",
            dict(
                run_id=run.name,
                agent_ids=list(range(2, 16)),
                start_slot=64,
                status="failed",
                failure="RuntimeError",
            ),
        )
        summary = dict(local_blocks={}, duty_count=512, missing_snapshots={})
        runner.write(run / "chain_summary.json", summary)
        log = json.dumps({"request": {"messages": [{"content": "test"}]}}) + "\n"
        archived = run / "rounds/2.jsonl"
        archived.write_text(log + log)
        checkpoint = {"epoch": "21", "root": "336"}

        def beacon(path, body=None):
            if path.endswith("finality_checkpoints"):
                return {"data": {"finalized": checkpoint}}
            response = self.reward_api(path, body)
            if "attestations/" in path:
                response["finalized"] = False
            return response

        def status(url):
            if url == manage.service_url(1) + "/v1/ai/status":
                return {"state": "waiting_for_configuration"}
            return {"state": "completed", "model": "test"}

        argv = ["stage1_run.py", "--root", str(self.root), "--rescan-settle", run.name]
        with (
            patch.object(sys, "argv", argv),
            patch.object(manage, "configure") as configure,
            patch.object(manage, "FRESH", self.root / "fresh"),
            patch.object(manage, "reload_service") as reload,
            patch.object(manage, "wait", side_effect=lambda fn, *_: fn()),
            patch.object(runner, "beacon", beacon),
            patch.object(runner, "request", status),
        ):
            for v in range(2, 16):
                source = runner.data_path(run, v)
                source.mkdir(parents=True)
                (source / "agent-rounds.jsonl").write_text(log)
            runner.main()
            configure.assert_called_once_with(self.root, stage1=True)
            self.assertEqual(sorted(c.args[0] for c in reload.call_args_list), list(range(2, 17)))
        manifest = json.loads((run / "manifest.json").read_text())
        self.assertEqual(manifest["status"], "completed")
        self.assertNotIn("failure", manifest)
        self.assertEqual(manifest["missing_round_logs"], [])
        self.assertEqual(len(manifest["system_prompt_sha256"]), 14)
        self.assertEqual(archived.read_text(), log + log)
        self.assertEqual((run / "rounds/3.jsonl").read_text(), log)
        summary = json.loads((run / "chain_summary.json").read_text())
        self.assertIs(summary["settled_complete"], True)
        settlement = json.loads((run / "settlement.json").read_text())
        self.assertEqual(len(settlement["epochs"]), 14)
        self.assertTrue(all(e["attestation_api_finalized"] is False for e in settlement["epochs"]))

    def test_rescan_pending_settlement(self):
        run = self.root / "stage1-runs/R1-C"
        run.mkdir(parents=True)
        runner.write(run / "manifest.json", dict(run_id=run.name, agent_ids=[2], start_slot=64))
        runner.write(
            run / "chain_summary.json",
            dict(local_blocks={}, duty_count=512, missing_snapshots={}, settled_complete=True),
        )
        with (
            patch.object(runner, "settle", return_value=False),
            patch.object(runner, "request", return_value={"state": "waiting_for_configuration"}) as status,
            patch.object(manage, "reload_service") as reload,
            patch.object(manage, "FRESH", self.root / "fresh"),
        ):
            runner.rescan_settle(self.root, run.name)
            self.assertEqual(status.call_count, 16)
            reload.assert_not_called()
        manifest = json.loads((run / "manifest.json").read_text())
        self.assertEqual(manifest["status"], "pending_settlement")
        self.assertEqual(manifest["missing_round_logs"], [2])
        self.assertIs(json.loads((run / "chain_summary.json").read_text())["settled_complete"], False)

    def test_rescan_requires_finished_capture(self):
        run = self.root / "stage1-runs/R1-C"
        run.mkdir(parents=True)
        runner.write(run / "manifest.json", {"run_id": run.name, "status": "running"})
        runner.write(run / "chain_summary.json", {"errors": []})
        with patch.object(runner, "settle") as settle, patch.object(runner, "reset_services") as reset:
            for name in (run.name, "../R1-C"):
                with self.assertRaises(ValueError):
                    runner.rescan_settle(self.root, name)
            settle.assert_not_called()
            reset.assert_not_called()

    def test_visibility_did_and_sparse_input(self):
        from copy import deepcopy

        base = analysis.analyze(fixture(self.root, "C"), (1000, 1))
        groups = []
        for scenario, delta in [("B2", 0.6), ("C", 0.2), ("H2", 0.4), ("H0", 0.1)]:
            g = deepcopy(base)
            g["manifest"]["scenario"] = scenario
            g["results"][1]["late_rate"] = delta
            g["execution"][1]["average"] = 10 + delta
            groups.append(g)
        pairs = analysis.comparisons(groups)
        self.assertAlmostEqual(pairs[5]["late_rate"][0], 10)
        self.assertAlmostEqual(pairs[-1]["average"][0], 0.1)
        self.assertIsNone(pairs[-1]["average"][2])
        self.assertEqual(
            analysis.signals(
                {
                    "current_slot": 260,
                    "recent_slots": [entry(257, ms=50, vote=256), entry(259, ms=50, vote=256)],
                },
                160,
                [0, 1],
                (1000, 1),
            ),
            {},
        )

    def test_execute_with_mock_clients(self):
        args = settings("H2")
        args.allow_ms_delay, args.el_mev_rate, args.el_mev_cap_ms = True, 1000, 1700
        args.el_mev_threshold_ms = 20
        args.el_mev_blind = True
        args.root = self.root
        args.post_settle_epochs = 4
        (self.root / "bin").mkdir()
        (self.root / "bin/attacker").write_bytes(b"test")
        (self.root / "bin/beacon-chain").write_bytes(b"beacon")
        posted = []

        def beacon(path, node=1):
            data = {
                "config/spec": {"SECONDS_PER_SLOT": "6", "SLOTS_PER_EPOCH": "16"},
                "beacon/genesis": {"genesis_time": "0"},
                "node/version": {"version": "fake"},
                "node/syncing": {"is_syncing": False, "sync_distance": "0"},
                "beacon/headers/head": {"header": {"message": {"slot": "200"}}},
                "beacon/states/head/validators": [{"status": "active_ongoing"}] * 16,
            }
            return {"data": data[path]}

        def request(url, body=None):
            v = next(i for i in range(16) if url.startswith(manage.service_url(i + 1) + "/"))
            if body:
                posted.append(body)
                return "ok"
            if url.endswith("observation"):
                return {"validator_index": v, "recent_slots": [{"slot": 200}]}
            if v in args.bg or args.proposer_mode == args.attester_mode == "default":
                return {"state": "waiting_for_configuration"}
            return {"state": "waiting_for_window", "model": "fixture"}

        def capture(run, start, end, genesis, summary, sps=6, spe=16):
            self.assertEqual(start % 16, 0)
            self.assertGreaterEqual(start, 232)
            self.assertEqual(end, start + 319)
            summary.update(duty_count=512, missing_snapshots={})
            for v in range(16):
                path = runner.data_path(run, v)
                path.mkdir(parents=True)
                (path / "attestation-events.jsonl").write_text(json.dumps({"slot": start + v}) + "\n")
                if v in args.bg or args.proposer_mode == args.attester_mode == "default":
                    continue
                log = {"request": {"messages": [{"content": "test"}]}}
                (path / "agent-rounds.jsonl").write_text(json.dumps(log) + "\n")

        with (
            patch.object(runner.time, "time", return_value=1200),
            patch.multiple(runner, beacon=beacon, request=request, capture=capture, settle=lambda *a: True),
            patch.object(manage, "FRESH", self.root / "fresh"),
            patch.object(manage, "reload_service") as reload,
        ):
            runner.execute(args)
            self.assertEqual(reload.call_count, 16)
            self.assertEqual(len(posted), 2)
            run = self.root / "stage1-runs" / args.run_id
            manifest = json.loads((run / "manifest.json").read_text())
            self.assertEqual((manifest["network"], manifest["prefix"], manifest["subnet_prefix"]),
                             (manage.NETWORK, manage.PREFIX, manage.SUBNET_PREFIX))
            self.assertEqual(manifest["beacon_binary_sha256"], hashlib.sha256(b"beacon").hexdigest())
            self.assertFalse(manifest["allow_attest_wait"])
            self.assertEqual((manifest["proposer_mode"], manifest["attester_mode"]), ("auto", "auto"))
            self.assertTrue(manifest["allow_ms_delay"])
            self.assertTrue(manifest["el_mev_blind"])
            self.assertTrue(manifest["prompt_cache_key"].endswith("-thr20-blind"))
            self.assertNotIn("mev", manifest["prompt_cache_key"].lower())
            self.assertEqual(manifest["el_mev_threshold_ms"], 20)
            self.assertEqual((manifest["el_mev_rate"], manifest["el_mev_cap_ms"]), (1000, 1700))
            self.assertEqual(manifest["status"], "completed")
            self.assertEqual(len(manifest["system_prompt_sha256"]), 14)
            self.assertEqual(len(list((run / "rounds").glob("*.jsonl"))), 14)
            with self.assertRaises(ValueError):
                runner.execute(args)

            args.run_id = "control"
            args.proposer_mode = args.attester_mode = "default"
            posted.clear()
            runner.execute(args)
            run = self.root / "stage1-runs/control"
            manifest = json.loads((run / "manifest.json").read_text())
            self.assertEqual(manifest["agent_ids"], list(range(2, 16)))
            self.assertEqual(manifest["missing_round_logs"], [])
            self.assertEqual(manifest["system_prompt_sha256"], {})
            self.assertEqual(manifest["status"], "completed")
            self.assertEqual(len(posted), 2)
            for v in range(16):
                ev = json.loads((run / "attestation_events" / f"{v}.jsonl").read_text())
                self.assertEqual(ev["slot"], manifest["start_slot"] + v)


class Timing12s32SpeTests(unittest.TestCase):
    def test_12s_32spe_overrides_and_background_and_archive(self):
        args = argparse.Namespace(
            run_id="S12-12S-TEST",
            scenario="B2",
            bg=[0, 1],
            block_delay_ms=5600,
            vote_delay_ms=13000,
            allow_ms_delay=True,
            allow_attest_wait=True,
            proposer_mode="auto",
            attester_mode="auto",
            el_mev_blind=False,
            el_mev_rate=500,
            el_mev_cap_ms=5000,
            el_mev_threshold_ms=0,
            lead_slots=3,
            timeout=15,
            post_settle_epochs=4,
            prompt_cache_key=None,
        )
        env = runner.overrides(args, 2, 64, sps=12, spe=32)
        self.assertEqual(env["AI_START_OBSERVE_SLOT"], 128)
        self.assertEqual(env["AI_END_TARGET_SLOT"], 575)
        self.assertGreaterEqual(env["AI_MAX_RUNTIME_SECONDS"], 9000)
        self.assertIn("sps12-spe32-cap5000", env["AI_PROMPT_CACHE_KEY"])
        bg = runner.background_strategy(args, 0, 64, spe=32)
        self.assertEqual(bg["validator"][0]["attacker_start_slot"], 256)
        self.assertEqual(bg["validator"][0]["attacker_end_slot"], 383)
        self.assertEqual(len(bg["slots"]), 128)


class Timing12s16SpeTests(unittest.TestCase):
    def test_12s_16spe_overrides_and_cache_retention(self):
        args = argparse.Namespace(
            run_id="S12-12S16-TEST",
            scenario="B2",
            bg=[0, 1],
            block_delay_ms=5600,
            vote_delay_ms=13000,
            allow_ms_delay=True,
            allow_attest_wait=True,
            proposer_mode="auto",
            attester_mode="auto",
            el_mev_blind=False,
            el_mev_rate=500,
            el_mev_cap_ms=5000,
            el_mev_threshold_ms=0,
            lead_slots=3,
            timeout=15,
            post_settle_epochs=4,
            prompt_cache_key=None,
        )
        env = runner.overrides(args, 2, 32, sps=12, spe=16)
        self.assertEqual(env["AI_START_OBSERVE_SLOT"], 64)
        self.assertEqual(env["AI_END_TARGET_SLOT"], 287)
        self.assertGreaterEqual(env["AI_MAX_RUNTIME_SECONDS"], 4800)
        self.assertIn("sps12-spe16-cap5000", env["AI_PROMPT_CACHE_KEY"])
        self.assertEqual(env["AI_PROMPT_CACHE_RETENTION"], "24h")
        bg = runner.background_strategy(args, 0, 32, spe=16)
        self.assertEqual(bg["validator"][0]["attacker_start_slot"], 128)
        self.assertEqual(bg["validator"][0]["attacker_end_slot"], 191)
        self.assertEqual(len(bg["slots"]), 64)

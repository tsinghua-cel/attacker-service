#!/usr/bin/env python3
"""Create a new, initially observation-only Stage 1 network on the Docker host."""

import argparse
import json
import os
import re
import shutil
from pathlib import Path

import manage
from manage import EGRESS, LEGACY

ROOT = LEGACY.with_name("attacker-ai16-stage1")
NETWORK = "attacker-ai16-stage1"
PREFIX = "bfai16-stage1"
SUBNET = "10.186.19.0/24"
REFERENCE = Path("/root/tscel/bf_workspace/v5/config")


def copy_settings(source, destination, node, subnet=SUBNET, broadcast_jitter_min_ms=0, broadcast_jitter_max_ms=0):
    settings = dict(
        line.split("=", 1)
        for line in source.read_text().splitlines()
        if "=" in line and not line.lstrip().startswith("#")
    )
    skip = ["localhost", "127.0.0.1", subnet, "10.186.0.0/16"]
    for name in ("NO_PROXY", "no_proxy"):
        skip.extend(filter(None, settings.get(name, "").split(",")))
    proxy = "http://172.23.0.1:10809"
    settings.update(
        AI_NODE_ID=f"node-{node:02d}",
        AI_STRATEGY="ai-selfish",
        AI_STOP_AT_UNIX="",
        AI_DATA_DIR="/data/ai",
        AI_ROUND_LOG_FILE="",
        BROADCAST_JITTER_MIN_MS=str(broadcast_jitter_min_ms),
        BROADCAST_JITTER_MAX_MS=str(broadcast_jitter_max_ms),
    )
    for name, value in [
        ("NO_PROXY", ",".join(dict.fromkeys(skip))),
        ("HTTPS_PROXY", proxy),
        ("HTTP_PROXY", proxy),
    ]:
        settings[name] = settings[name.lower()] = value
    with open(destination, "x", opener=lambda p, flags: os.open(p, flags, 0o600)) as out:
        for key, value in settings.items():
            out.write(f"{key}={value}\n")


def deploy(binary, *, beacon_binary=None, root=None, network=NETWORK, prefix=PREFIX, subnet=SUBNET, env_dir=None, seconds_per_slot=6, slots_per_epoch=16, broadcast_jitter_min_ms=0, broadcast_jitter_max_ms=0):
    root = manage.safe_root(root or ROOT)
    manage.validate_cluster(network, prefix, subnet)
    if not binary.is_file():
        raise SystemExit("Pass the newly built Linux attacker executable with --binary")
    if beacon_binary is not None and not beacon_binary.is_file():
        raise SystemExit("Pass a beacon-chain executable with --beacon-binary")
    import deploy as clients
    import direct_base as base

    base.docker("network", "inspect", EGRESS)
    root.mkdir(mode=0o700, parents=True)
    cluster = base.Deployment(root / "fresh", root / "fresh-reference", network, prefix, subnet, seconds_per_slot=seconds_per_slot, slots_per_epoch=slots_per_epoch)
    with manage.cluster_lock(root):
        prepare(cluster, binary, env_dir or LEGACY / "env", beacon_binary, broadcast_jitter_min_ms=broadcast_jitter_min_ms, broadcast_jitter_max_ms=broadcast_jitter_max_ms)
        # Preserve ownership for cleanup if startup fails before deployment.json is published.
        pending = cluster.root / "pending.json"
        pending.write_text(json.dumps(dict(project="stage1", root=str(root), experiment=network,
                                           prefix=prefix, subnet_prefix=subnet.rsplit(".", 1)[0])))
        base.main(cluster, lambda cfg, gen: clients.start_clients(
            cfg, gen, root=root, stage1=True, cluster=cluster))
        pending.unlink()


def prepare(cluster, binary, env_dir, beacon_binary=None, broadcast_jitter_min_ms=0, broadcast_jitter_max_ms=0):
    root = cluster.root.parent
    for folder in (root / "logs", root / "bin", root / "env", cluster.ref, cluster.root / "bin", cluster.root / "logs"):
        folder.mkdir(parents=True)
    binaries = {"beacon-chain": beacon_binary or LEGACY / "bin/beacon-chain",
                "prysmctl": LEGACY / "bin/prysmctl", "attacker": binary}
    for name, source in binaries.items():
        path = root / "bin" / name
        shutil.copyfile(source, path)
        path.chmod(0o755)
        (cluster.root / "bin" / name).symlink_to(Path("../../bin") / name)
    for node in range(1, 17):
        name = f"node-{node:02d}.env"
        copy_settings(env_dir / name, root / "env" / name, node, cluster.subnet, broadcast_jitter_min_ms=broadcast_jitter_min_ms, broadcast_jitter_max_ms=broadcast_jitter_max_ms)
    chain = (REFERENCE / "config.yml").read_text().replace("0x200000", "0x220000")
    (cluster.ref / "config.yml").write_text(chain)
    genesis = json.loads((REFERENCE / "genesis.json").read_text())
    genesis["config"]["chainId"] = 32383
    (cluster.ref / "genesis.json").write_text(json.dumps(genesis))


def teardown(root, *, network=None, prefix=None, subnet=None, archive_to=None):
    root = manage.safe_root(root)
    if archive_to is not None:
        archive_to = manage.safe_root(archive_to)
        if not archive_to.parent.is_dir() or archive_to.exists() or root in archive_to.parents:
            raise ValueError("Archive destination must be new and outside the deployment")
    with manage.cluster_lock(root):
        pending = not (root / "fresh/deployment.json").exists()
        actual, actual_prefix, address = manage.stage1_settings(root, pending=pending)
        expected = (actual, actual_prefix, address + ".0/24")
        for supplied, saved in zip((network, prefix, subnet), expected):
            if supplied is not None and supplied != saved:
                raise ValueError("Teardown arguments disagree with deployment manifest")
        info, = json.loads(manage.docker("network", "inspect", actual))
        labels = info.get("Labels") or {}
        blocks = info["IPAM"].get("Config") or []
        if (info["Name"] != actual or labels.get("experiment") != actual
                or labels.get("stage1.root", None if pending else str(root)) != str(root)
                or not any(block.get("Subnet") == expected[2] for block in blocks)):
            raise ValueError("Docker network does not belong to this deployment")
        ids = manage.docker("ps", "-aq", "--no-trunc", "--filter", f"label=experiment={actual}").split()
        if ids:
            manage.docker("stop", "-t", "10", *ids)
            manage.docker("rm", *ids)
        manage.docker("network", "rm", info["Id"])
        (root / "fresh/torn-down").touch(exist_ok=False)
        if archive_to is not None:
            shutil.move(str(root), str(archive_to))


def parse_args(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("build/bin/attacker"))
    parser.add_argument("--beacon-binary", type=Path, default=LEGACY / "bin/beacon-chain")
    parser.add_argument("--cluster")
    parser.add_argument("--root", type=Path)
    parser.add_argument("--network")
    parser.add_argument("--prefix")
    parser.add_argument("--subnet")
    parser.add_argument("--env-dir", type=Path, default=LEGACY / "env")
    parser.add_argument("--seconds-per-slot", type=int, default=6)
    parser.add_argument("--slots-per-epoch", type=int, default=16)
    parser.add_argument("--broadcast-jitter-min-ms", type=int, default=0)
    parser.add_argument("--broadcast-jitter-max-ms", type=int, default=0)
    parser.add_argument("--teardown", action="store_true")
    parser.add_argument("--archive-to", type=Path)
    args = parser.parse_args(argv)
    if args.cluster is not None and not re.fullmatch(r"[a-z0-9][a-z0-9-]{0,15}", args.cluster):
        parser.error("invalid cluster id")
    if args.archive_to and not args.teardown:
        parser.error("--archive-to requires --teardown")
    if (args.seconds_per_slot, args.slots_per_epoch) not in ((6, 16), (12, 16), (12, 32)):
        parser.error("supported timing pairs are (6, 16), (12, 16), and (12, 32)")
    if args.broadcast_jitter_min_ms < 0 or args.broadcast_jitter_max_ms < 0 or args.broadcast_jitter_max_ms > 10000:
        parser.error("broadcast jitter bounds must be in 0..10000 ms")
    if (args.broadcast_jitter_min_ms > 0 or args.broadcast_jitter_max_ms > 0) and args.broadcast_jitter_max_ms < args.broadcast_jitter_min_ms:
        parser.error("--broadcast-jitter-max-ms must be >= --broadcast-jitter-min-ms")
    suffix = "-" + args.cluster if args.cluster else ""
    args.root = args.root or (LEGACY.with_name(NETWORK + suffix) if suffix else ROOT)
    if not args.teardown or args.cluster:
        if args.network is None:
            args.network = NETWORK + suffix
        if args.prefix is None:
            args.prefix = PREFIX + suffix
    if not args.teardown and args.subnet is None:
        args.subnet = SUBNET
    try:
        manage.safe_root(args.root)
        manage.validate_cluster(args.network if args.network is not None else NETWORK,
                                args.prefix if args.prefix is not None else PREFIX,
                                args.subnet if args.subnet is not None else SUBNET)
    except ValueError as exc:
        parser.error(str(exc))
    return args


def main(argv=None):
    args = parse_args(argv)
    settings = dict(root=args.root, network=args.network, prefix=args.prefix, subnet=args.subnet)
    if args.teardown:
        teardown(**settings, archive_to=args.archive_to)
    else:
        deploy(args.binary, **settings, env_dir=args.env_dir, beacon_binary=args.beacon_binary, seconds_per_slot=args.seconds_per_slot, slots_per_epoch=args.slots_per_epoch, broadcast_jitter_min_ms=args.broadcast_jitter_min_ms, broadcast_jitter_max_ms=args.broadcast_jitter_max_ms)


if __name__ == "__main__":
    main()

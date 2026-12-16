#!/usr/bin/env python3
"""Create a new, initially observation-only Stage 1 network on the Docker host."""

import argparse
import json
import os
import shutil
from pathlib import Path

from manage import EGRESS, LEGACY

ROOT = LEGACY.with_name("attacker-ai16-stage1")
NETWORK = "attacker-ai16-stage1"
SUBNET = "10.186.19.0/24"
REFERENCE = Path("/root/tscel/bf_workspace/v5/config")


def copy_settings(source, destination, node):
    settings = dict(
        line.split("=", 1)
        for line in source.read_text().splitlines()
        if "=" in line and not line.lstrip().startswith("#")
    )
    skip = ["localhost", "127.0.0.1", SUBNET, "10.186.0.0/16"]
    for name in ("NO_PROXY", "no_proxy"):
        skip.extend(filter(None, settings.get(name, "").split(",")))
    proxy = "http://172.23.0.1:10809"
    settings.update(
        AI_NODE_ID=f"node-{node:02d}",
        AI_STRATEGY="ai-selfish",
        AI_STOP_AT_UNIX="",
        AI_DATA_DIR="/data/ai",
        AI_ROUND_LOG_FILE="",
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


def deploy(binary):
    import deploy as clients
    import direct_base as base

    if not binary.is_file():
        raise SystemExit("Pass the newly built Linux attacker executable with --binary")
    base.docker("network", "inspect", EGRESS)
    ROOT.mkdir(mode=0o700)  # Exclusive creation, even after a partial deployment.
    base.ROOT = ROOT / "fresh"
    base.REF = ROOT / "fresh-reference"
    base.PREFIX = "bfai16-stage1"
    base.NETWORK = NETWORK
    base.SUBNET = SUBNET
    for folder in (ROOT / "bin", ROOT / "env", base.REF, base.ROOT / "bin", base.ROOT / "logs"):
        folder.mkdir(parents=True)
    for name in ("beacon-chain", "prysmctl", "attacker"):
        path = ROOT / "bin" / name
        shutil.copyfile(binary if name == "attacker" else LEGACY / "bin" / name, path)
        path.chmod(0o755)
        (base.ROOT / "bin" / name).symlink_to(path)
    for node in range(1, 17):
        rel = f"env/node-{node:02d}.env"
        copy_settings(LEGACY / rel, ROOT / rel, node)
    chain = (REFERENCE / "config.yml").read_text().replace("0x200000", "0x220000")
    (base.REF / "config.yml").write_text(chain)
    genesis = json.loads((REFERENCE / "genesis.json").read_text())
    genesis["config"]["chainId"] = 32383
    (base.REF / "genesis.json").write_text(json.dumps(genesis))
    base.start_clients = lambda cfg, gen: clients.start_clients(cfg, gen, root=ROOT, stage1=True)
    base.main()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", type=Path, default=Path("build/bin/attacker"))
    deploy(parser.parse_args().binary)

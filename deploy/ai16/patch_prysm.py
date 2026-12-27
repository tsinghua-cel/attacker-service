#!/usr/bin/env python3
"""Apply receipt and attestation instrumentation to an isolated v5.2 Prysm checkout."""
from pathlib import Path
import sys


def inject(path, marker, replacement):
    source = path.read_text()
    if replacement in source:
        return
    if source.count(marker) != 1:
        raise ValueError(f"Unexpected Prysm source in {path}: {marker!r}")
    package = '"github.com/prysmaticlabs/prysm/v5/attacker"'
    if package not in source:
        source = source.replace("import (", "import (\n\t" + package, 1)
    path.write_text(source.replace(marker, replacement, 1))


def patch(root):
    for name in ("receipt", "attest_wait"):
        helper = Path(__file__).with_name(f"prysm-{name.replace('_', '-')}.go.txt")
        (root / "attacker" / f"{name}.go").write_text(helper.read_text())

    marker = "\tif s.cfg.beaconDB.HasBlock(ctx, blockRoot)"
    inject(root / "beacon-chain/sync/validate_beacon_blocks.go", marker,
           '\tattacker.ReportBlockReceipt(uint64(blk.Block().Slot()), blockRoot, receivedTime, "gossip")\n\n' + marker)
    marker = "\treceivedTime := time.Now()"
    inject(root / "beacon-chain/blockchain/receive_block.go", marker,
           marker + '\n\tattacker.ReportBlockReceipt(uint64(block.Block().Slot()), blockRoot, receivedTime, "block_processing")')

    marker = "\tres, err := vs.CoreService.GetAttestationData(ctx, req)"
    inject(root / "beacon-chain/rpc/prysm/v1alpha1/validator/attester.go", marker, """\
	wait, waitErr := attacker.BeforeGetAttestationData(ctx, uint64(req.Slot), vs.HeadFetcher, vs.StateNotifier, vs.TimeFetcher)
	if waitErr != nil {
		return nil, status.Error(codes.Aborted, waitErr.Error())
	}
	res, err := vs.CoreService.GetAttestationData(ctx, req)
	var selectionErr error
	if err != nil {
		selectionErr = err.Err
	}
	attacker.ReportAttestationEvent(wait, vs.HeadFetcher, res, selectionErr)""")


if __name__ == "__main__":
    patch(Path(sys.argv[1]))

#!/usr/bin/env python3
"""Apply receipt instrumentation to an isolated v5.2 Prysm source checkout."""
from pathlib import Path
import sys
root = Path(sys.argv[1])
helper = Path(__file__).with_name('prysm-receipt.go.txt')
(root/'attacker/receipt.go').write_text(helper.read_text())
for relative, marker, insertion in [
 ('beacon-chain/sync/validate_beacon_blocks.go', '\tif s.cfg.beaconDB.HasBlock(ctx, blockRoot)', '\tattacker.ReportBlockReceipt(uint64(blk.Block().Slot()), blockRoot, receivedTime, "gossip")\n\n'),
 ('beacon-chain/blockchain/receive_block.go', '\treceivedTime := time.Now()', None),
]:
 p = root/relative
 s = p.read_text()
 if 'attacker.ReportBlockReceipt' in s: continue
 if '"github.com/prysmaticlabs/prysm/v5/attacker"' not in s:
  s = s.replace('import (','import (\n "github.com/prysmaticlabs/prysm/v5/attacker"',1)
 if insertion:
  assert marker in s, relative
  s = s.replace(marker,insertion+marker,1)
 else:
  assert marker in s,relative
  s = s.replace(marker, marker+'\n\tattacker.ReportBlockReceipt(uint64(block.Block().Slot()), blockRoot, receivedTime, "block_processing")',1)
 p.write_text(s)

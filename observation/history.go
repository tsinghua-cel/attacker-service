package observation

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tsinghua-cel/attacker-service/types"
)

func (c *Collector) getBlock(ctx context.Context, root string) (Block, error) {
	if b, ok := c.blocks[root]; ok {
		return b, nil
	}
	var b Block
	err := c.request(ctx, "/eth/v2/beacon/blocks/"+root, nil, &b)
	if err == nil {
		c.blocks[root] = b
	}
	return b, err
}

// All money fields are decimal gwei strings; cumulative estimates are never
// presented as per-slot profit. Historical samples are retained, not backdated.
func (c *Collector) allEarnings(s State, epoch int64, credits map[int][2]int64, complete bool) []M {
	rows := make([]M, 0, len(s.Validators))
	for i, v := range s.Validators {
		row := M{"validator_index": i, "epoch": epoch, "unit": "gwei", "effective_balance_gwei": v.Effective, "balance_gwei": nil, "attestation_estimate": nil, "credited_current_epoch": nil, "estimated_current_epoch_consensus_net_gwei": nil}
		if i < len(s.Balances) {
			row["balance_gwei"] = s.Balances[i]
		}
		estimate, err := EstimateAttestation(s, i, epoch, c.spec)
		if err != nil {
			row["unavailable_reason"] = err.Error()
		} else {
			row["attestation_estimate"] = estimate
		}
		if complete {
			pair := credits[i]
			row["credited_current_epoch"] = M{"proposer_gwei": str(pair[0]), "sync_committee_net_gwei": str(pair[1])}
			if estimate != nil {
				row["estimated_current_epoch_consensus_net_gwei"] = str(pair[0] + pair[1] + number(estimate["net_gwei"].(string)))
			}
		} else {
			row["credit_unavailable_reason"] = "incomplete reward API ancestry"
		}
		row["attestation_duty_slot"] = nil
		row["attestation_duty_state"] = "unknown"
		if slot, ok := c.attesterSlots[i]; ok {
			row["attestation_duty_slot"] = slot
			phase := "pending_inclusion_or_missing"
			if slot > number(s.Slot) {
				phase = "not_due"
			} else if slot == number(s.Slot) {
				phase = "due_now"
			}
			if i < len(s.Participation) && number(s.Participation[i])&7 == 7 {
				phase = "included_all_flags"
			}
			row["attestation_duty_state"] = phase
		}
		rows = append(rows, row)
	}
	return rows
}

// Decode a pre-Electra SSZ bitlist: the most significant bit of its last byte
// is the length delimiter, not a vote. Reject mismatched committees.
func attestingIndices(encoded string, committee []string) ([]int64, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(encoded, "0x"))
	if err != nil || len(raw) == 0 || raw[len(raw)-1] == 0 {
		return nil, errors.New("invalid aggregation bitlist")
	}
	length := (len(raw)-1)*8 + bits.Len8(raw[len(raw)-1]) - 1
	if length != len(committee) {
		return nil, errors.New("aggregation bitlist/committee length mismatch")
	}
	indices := []int64{}
	for i, value := range committee {
		if raw[i/8]&(1<<uint(i%8)) != 0 {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n < 0 {
				return nil, errors.New("invalid committee validator index")
			}
			indices = append(indices, n)
		}
	}
	return indices, nil
}

type committee struct {
	Index      string   `json:"index"`
	Slot       string   `json:"slot"`
	Validators []string `json:"validators"`
}

func (c *Collector) decodeVotes(ctx context.Context, b Block) []M {
	result := make([]M, 0, len(b.Message.Body.Attestations))
	committees := map[int64][]committee{}
	failures := map[int64]error{}
	for _, raw := range b.Message.Body.Attestations {
		var a struct {
			Bits string `json:"aggregation_bits"`
			Data struct {
				Slot   string          `json:"slot"`
				Index  string          `json:"index"`
				Root   string          `json:"beacon_block_root"`
				Source json.RawMessage `json:"source"`
				Target json.RawMessage `json:"target"`
			} `json:"data"`
		}
		row := M{"attesting_validator_indices": nil}
		if err := json.Unmarshal(raw, &a); err != nil {
			row["unavailable_reason"] = "invalid attestation"
			result = append(result, row)
			continue
		}
		voteSlot, err := strconv.ParseInt(a.Data.Slot, 10, 64)
		row["vote_slot"], row["head_root"], row["committee_index"], row["source"], row["target"] = voteSlot, a.Data.Root, a.Data.Index, a.Data.Source, a.Data.Target
		if err != nil || voteSlot < 0 {
			row["unavailable_reason"] = "invalid vote slot"
			result = append(result, row)
			continue
		}
		epoch := voteSlot / int64(c.Chain.SlotsPerEpoch)
		if _, ok := committees[epoch]; !ok && failures[epoch] == nil {
			var list []committee
			// Root lookup binds committee membership to this block's branch.
			err := c.request(ctx, fmt.Sprintf("/eth/v1/beacon/states/%s/committees?epoch=%d", b.Message.State, epoch), nil, &list)
			if err != nil {
				// Prysm v5 does not resolve the latest post-state by root. Verify a slot
				// lookup against the expected header both before and after the request.
				var state State
				if e := c.anchoredState(ctx, b.Message.Header, &state); e == nil {
					err = c.request(ctx, fmt.Sprintf("/eth/v1/beacon/states/%s/committees?epoch=%d", b.Message.Slot, epoch), nil, &list)
					if err == nil {
						err = c.anchoredState(ctx, b.Message.Header, &state)
					}
				}
			}
			if err != nil {
				failures[epoch] = err
			} else {
				committees[epoch] = list
			}
		}
		reason := "committee unavailable"
		if failures[epoch] == nil {
			for _, cm := range committees[epoch] {
				if cm.Slot == a.Data.Slot && cm.Index == a.Data.Index {
					indices, e := attestingIndices(a.Bits, cm.Validators)
					if e == nil {
						row["attesting_validator_indices"] = indices
						reason = ""
					} else {
						reason = e.Error()
					}
					break
				}
			}
		}
		if reason != "" {
			row["unavailable_reason"] = reason
		}
		result = append(result, row)
	}
	return result
}

func (c *Collector) receipt(root string, slot int64, cutoff time.Time) interface{} {
	c.mu.RLock()
	r, ok := c.receipts[root]
	c.mu.RUnlock()
	if !ok || r.Slot != uint64(slot) || r.ReceivedAtUnixNano > cutoff.UnixNano() {
		return nil
	}
	return M{"source": r.Source, "received_at_unix_nano": str(r.ReceivedAtUnixNano), "since_slot_start_ms": float64(r.ReceivedAtUnixNano-time.Unix(c.Chain.GenesisTime+slot*int64(c.Chain.SecondsPerSlot), 0).UnixNano()) / 1e6}
}

func (c *Collector) RecordBehavior(event types.AIBehavior) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.behaviors = append(c.behaviors, event)
	if len(c.behaviors) > 4096 {
		c.behaviors = c.behaviors[len(c.behaviors)-4096:]
	}
}

func (c *Collector) enrichHistory(ctx context.Context, out M, headRoot string, cutoff time.Time) {
	current := (cutoff.Unix() - c.Chain.GenesisTime) / int64(c.Chain.SecondsPerSlot)
	if current < 0 {
		current = 0
	}
	first := current - 31
	if first < 0 {
		first = 0
	}
	out["observed_at"] = cutoff.Format(time.RFC3339Nano)
	out["current_slot"] = current
	out["network"] = M{"seconds_per_slot": c.Chain.SecondsPerSlot, "slots_per_epoch": c.Chain.SlotsPerEpoch, "genesis_time": c.Chain.GenesisTime, "reward_rules": M{"unit": "gwei", "amount_encoding": "decimal string", "estimate_scope": "consensus proposer and sync credits plus provisional current-epoch attestation net; not full economic net", "aggregation": "current-epoch cumulative; do not sum across slots; reset at epoch boundary", "attestation_method": "Altair participation flags, net if epoch ended now; inactivity leak/inactive/slashed estimates unavailable", "constants": c.spec, "excluded_or_unavailable": []string{"execution fees/MEV", "operating costs", "deposits/withdrawals", "slashing penalties outside block reward endpoint"}, "execution_fees_gwei": nil, "operating_cost_gwei": nil}}
	c.samples[current] = M{"sampled_at": cutoff.Format(time.RFC3339Nano), "head_root": headRoot, "head_slot": out["head_slot"], "validators": out["validator_earnings"]}
	entries := map[int64]M{}
	for slot := first; slot <= current; slot++ {
		entry := M{"slot": slot, "blocks": []M{}, "earnings": nil, "self_behavior": []types.AIBehavior{}, "observation_status": "no_local_block_observed; not evidence of a globally missed slot"}
		if sample, ok := c.samples[slot]; ok {
			entry["earnings"] = sample
		} else {
			entry["earnings_unavailable_reason"] = "not sampled at this historical slot"
		}
		entries[slot] = entry
	}
	roots := map[string]bool{}
	root := headRoot
	for n := 0; n < 32 && root != ""; n++ {
		b, err := c.getBlock(ctx, root)
		if err != nil {
			break
		}
		slot := number(b.Message.Slot)
		if slot < first {
			break
		}
		if slot <= current {
			roots[root] = true
		}
		if b.Message.Parent == root {
			break
		}
		root = b.Message.Parent
	}
	c.mu.RLock()
	for root, r := range c.receipts {
		if int64(r.Slot) >= first && int64(r.Slot) <= current && r.ReceivedAtUnixNano <= cutoff.UnixNano() {
			if _, ok := roots[root]; !ok {
				roots[root] = false
			}
		}
	}
	events := append([]types.AIBehavior(nil), c.behaviors...)
	c.mu.RUnlock()
	// Bound extra fork-body lookups as well as the history window.
	extra := 0
	orderedRoots := make([]string, 0, len(roots))
	for root := range roots {
		orderedRoots = append(orderedRoots, root)
	}
	sort.Strings(orderedRoots)
	for _, root := range orderedRoots {
		canonical := roots[root]
		if !canonical {
			extra++
			if extra > 64 {
				continue
			}
		}
		b, err := c.getBlock(ctx, root)
		if err != nil {
			c.mu.RLock()
			receipt, found := c.receipts[root]
			c.mu.RUnlock()
			if entry, exists := entries[int64(receipt.Slot)]; found && exists && receipt.ReceivedAtUnixNano <= cutoff.UnixNano() {
				entry["blocks"] = append(entry["blocks"].([]M), M{"root": root, "canonical_at_observation": canonical, "proposer_index": nil, "node_receipt": c.receipt(root, int64(receipt.Slot), cutoff), "votes": nil, "unavailable_reason": "block body unavailable from assigned node"})
				entry["observation_status"] = "local receipt recorded; block body unavailable"
			}
			continue
		}
		slot := number(b.Message.Slot)
		entry, ok := entries[slot]
		if !ok {
			continue
		}
		votes, cached := c.votes[root]
		if !cached {
			votes = c.decodeVotes(ctx, b)
			complete := true
			for _, vote := range votes {
				if vote["unavailable_reason"] != nil {
					complete = false
				}
			}
			if complete {
				c.votes[root] = votes
			}
		}
		block := M{"root": root, "parent_root": b.Message.Parent, "proposer_index": number(b.Message.Proposer), "canonical_at_observation": canonical, "node_receipt": c.receipt(root, slot, cutoff), "votes": votes, "sync_aggregate": syncParticipation(b)}
		entry["blocks"] = append(entry["blocks"].([]M), block)
		entry["observation_status"] = "block data available from assigned node; missing receipt time remains unknown"
	}
	for _, event := range events {
		if entry, ok := entries[event.Slot]; ok && !event.At.After(cutoff) {
			entry["self_behavior"] = append(entry["self_behavior"].([]types.AIBehavior), event)
		}
	}
	recent := make([]M, 0, len(entries))
	for slot := first; slot <= current; slot++ {
		recent = append(recent, entries[slot])
	}
	out["recent_slots"] = recent
	for slot := range c.samples {
		if slot < first {
			delete(c.samples, slot)
		}
	}
	for root, b := range c.blocks {
		if number(b.Message.Slot) < first {
			delete(c.blocks, root)
			delete(c.votes, root)
		}
	}
}

func syncParticipation(b Block) M {
	raw, err := hex.DecodeString(strings.TrimPrefix(b.Message.Body.SyncAggregate.Bits, "0x"))
	if err != nil || len(raw) == 0 {
		return M{"available": false}
	}
	count := 0
	for _, v := range raw {
		count += bits.OnesCount8(v)
	}
	return M{"available": true, "signed_positions": count, "total_positions": len(raw) * 8, "note": "committee positions, not unique validators"}
}

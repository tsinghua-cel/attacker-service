package aiselfish

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tsinghua-cel/attacker-service/types"
)

type observationInput struct {
	ObservedAt time.Time        `json:"observed_at"`
	Current    *int64           `json:"current_slot"`
	Network    json.RawMessage  `json:"network"`
	Recent     json.RawMessage  `json:"recent_slots"`
	Duties     types.AISchedule `json:"self_duties"`
	Finalized  json.RawMessage  `json:"finalized_attestation_rewards"`
	Warnings   []string         `json:"warnings"`
}

type coverage struct {
	WindowSlots       int      `json:"window_slots"`
	BlockSlots        int      `json:"block_slots"`
	ReceiptSlots      int      `json:"receipt_slots"`
	EarningsSlots     int      `json:"earnings_slots"`
	BehaviorEvents    int      `json:"behavior_events"`
	PartialSyncBlocks int      `json:"partial_sync_blocks"`
	Warnings          []string `json:"warnings"`
}

// Retain the original complete observation on disk; send only decision-relevant
// constants and compact per-validator earnings to the model.
func compactObservation(obs observationInput) (json.RawMessage, json.RawMessage, coverage, error) {
	var network map[string]interface{}
	var slots []map[string]interface{}
	quality := coverage{Warnings: append([]string{}, obs.Warnings...)}
	if err := json.Unmarshal(obs.Network, &network); err != nil {
		return nil, nil, quality, err
	}
	if err := json.Unmarshal(obs.Recent, &slots); err != nil {
		return nil, nil, quality, err
	}
	mev := newMEVCredits(network)
	if rules, ok := network["reward_rules"].(map[string]interface{}); ok {
		if constants, ok := rules["constants"].(map[string]interface{}); ok {
			filtered := map[string]interface{}{}
			for _, key := range []string{"BASE_REWARD_FACTOR", "EFFECTIVE_BALANCE_INCREMENT", "TIMELY_SOURCE_WEIGHT", "TIMELY_TARGET_WEIGHT", "TIMELY_HEAD_WEIGHT", "WEIGHT_DENOMINATOR", "PROPOSER_WEIGHT", "SYNC_REWARD_WEIGHT", "MIN_ATTESTATION_INCLUSION_DELAY", "INTERVALS_PER_SLOT", "SYNC_COMMITTEE_SIZE", "MIN_EPOCHS_TO_INACTIVITY_PENALTY"} {
				if value, ok := constants[key]; ok {
					filtered[key] = value
				}
			}
			rules["constants"] = filtered
		}
		semantics := "credited proposer/sync are realized epoch-to-date; provisional_attestation_gwei assumes participation freezes now, NOT expected final profit or an incurred penalty; not_due is not a failure; epoch_estimate_gwei resets each epoch; balance is not profit; never sum snapshots"
		if mev != nil {
			includeMEVRules(rules)
			semantics += ". epoch_estimate_gwei includes cl_epoch_estimate_gwei plus credited_el_mev_gwei from canonical blocks with known receipts in this window through this slot of the same epoch"
		}
		rules["earnings_semantics"] = semantics
	}
	quality.WindowSlots = len(slots)
	for _, slot := range slots {
		blocks, _ := slot["blocks"].([]interface{})
		if len(blocks) > 0 {
			quality.BlockSlots++
		}
		hasReceipt := false
		for _, item := range blocks {
			block, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			if mev != nil {
				mev.creditBlock(slot, block)
			}
			if block["node_receipt"] != nil {
				hasReceipt = true
			}
			if sync, ok := block["sync_aggregate"].(map[string]interface{}); ok && sync["available"] == true {
				signed, _ := sync["signed_positions"].(float64)
				total, _ := sync["total_positions"].(float64)
				if signed < total {
					quality.PartialSyncBlocks++
				}
				delete(sync, "note")
			}
		}
		if hasReceipt {
			quality.ReceiptSlots++
		}
		if events, ok := slot["self_behavior"].([]interface{}); ok {
			quality.BehaviorEvents += len(events)
		}
		delete(slot, "observation_status")
		if sample, ok := slot["earnings"].(map[string]interface{}); ok {
			validators, ok := sample["validators"].([]interface{})
			if !ok || len(validators) == 0 {
				continue
			}
			quality.EarningsSlots++
			compact := []map[string]interface{}{}
			for _, item := range validators {
				v, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				row := map[string]interface{}{}
				for _, key := range []string{"validator_index", "epoch", "balance_gwei", "attestation_duty_slot", "attestation_duty_state", "unavailable_reason", "credit_unavailable_reason"} {
					if value, ok := v[key]; ok {
						row[key] = value
					}
				}
				row["epoch_estimate_gwei"] = v["estimated_current_epoch_consensus_net_gwei"]
				if mev != nil {
					mev.addToEstimate(slot, row)
				}
				row["credited_proposer_gwei"], row["credited_sync_gwei"], row["provisional_attestation_gwei"] = nil, nil, nil
				if credits, ok := v["credited_current_epoch"].(map[string]interface{}); ok {
					row["credited_proposer_gwei"], row["credited_sync_gwei"] = credits["proposer_gwei"], credits["sync_committee_net_gwei"]
				}
				if est, ok := v["attestation_estimate"].(map[string]interface{}); ok {
					row["provisional_attestation_gwei"] = est["net_gwei"]
					flags := map[string]interface{}{}
					if components, ok := est["components"].(map[string]interface{}); ok {
						for k, c := range components {
							if component, ok := c.(map[string]interface{}); ok {
								flags[k] = component["included"]
							}
						}
					}
					row["participation_flags"] = flags
				}
				compact = append(compact, row)
			}
			sample["validators"] = compact
		}
	}
	if quality.ReceiptSlots < quality.WindowSlots {
		quality.Warnings = append(quality.Warnings, "receipt history incomplete; unknown is not late or missing")
	}
	if quality.EarningsSlots < quality.WindowSlots {
		quality.Warnings = append(quality.Warnings, "earnings history incomplete; absent samples were not backfilled")
	}
	if quality.PartialSyncBlocks > 0 {
		quality.Warnings = append(quality.Warnings, "partial sync participation observed; baseline rewards may include unrelated sync penalties")
	}
	n, err := json.Marshal(network)
	if err != nil {
		return nil, nil, quality, err
	}
	r, err := json.Marshal(slots)
	return n, r, quality, err
}

func hasRole(roles []string, role string) bool {
	for _, r := range roles {
		if r == role {
			return true
		}
	}
	return false
}

func dutyDeadline(chain types.ChainBaseInfo, slot int64) time.Time {
	return time.Unix(chain.GenesisTime+slot*int64(chain.SecondsPerSlot), 0).Add(-250 * time.Millisecond)
}

// A serial call can finish inside another duty's lead window.
func selectDuty(schedule types.AISchedule, now, lead int64, attempted map[int64]bool, chain types.ChainBaseInfo, at time.Time) (types.AIDuty, bool) {
	var first types.AIDuty
	found := false
	for _, d := range schedule.Opportunities {
		if d.Slot <= now || d.Slot > now+lead || attempted[d.Slot] || (found && d.Slot >= first.Slot) {
			continue
		}
		if !hasRole(d.Roles, "attester") && !hasRole(d.Roles, "proposer") {
			continue
		}
		if dutyDeadline(chain, d.Slot).Sub(at) < 2*time.Second {
			continue
		}
		first, found = d, true
	}
	return first, found
}

// Rebuild both reward envelopes from known fields. RawMessage decoding keeps
// the collector's full snapshot immutable, including for offline settlement.
func restrictRewards(obs *observationInput, self int) error {
	var slots []map[string]json.RawMessage
	if err := json.Unmarshal(obs.Recent, &slots); err != nil {
		return err
	}
	for _, slot := range slots {
		if raw := slot["earnings"]; raw != nil {
			filtered, err := selfRewards(raw, self, false)
			if err != nil {
				return err
			}
			slot["earnings"] = filtered
		}
	}
	recent, err := json.Marshal(slots)
	if err != nil {
		return err
	}
	obs.Recent = recent
	obs.Finalized, err = selfRewards(obs.Finalized, self, true)
	return err
}

func selfRewards(raw json.RawMessage, self int, finalized bool) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return raw, nil
	}
	var sample map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sample); err != nil {
		return nil, err
	}
	result := map[string]interface{}{}
	keys := []string{"sampled_at", "head_slot", "head_root"}
	if finalized {
		keys = []string{"epoch", "finalized_checkpoint_epoch", "api_finalized", "available", "scope", "unit", "unavailable_reason"}
	}
	for _, k := range keys {
		if v, ok := sample[k]; ok {
			result[k] = v
		}
	}
	var rows []map[string]json.RawMessage
	if data := sample["validators"]; data != nil {
		if err := json.Unmarshal(data, &rows); err != nil {
			return nil, err
		}
	}
	selected := []map[string]json.RawMessage{}
	id := strconv.Itoa(self)
	for _, row := range rows {
		// Snapshot indices are numbers, Beacon API indices are decimal strings.
		idx := string(row["validator_index"])
		if idx != id && idx != strconv.Quote(id) {
			continue
		}
		if finalized {
			clean := map[string]json.RawMessage{}
			for _, k := range []string{"validator_index", "head", "source", "target", "inactivity", "net_gwei"} {
				if v, ok := row[k]; ok {
					clean[k] = v
				}
			}
			row = clean
		}
		selected = append(selected, row)
	}
	result["validators"] = selected
	if finalized && len(selected) == 0 {
		result["available"] = false
	}
	return json.Marshal(result)
}

func dutyCatalog(maxDelay int64, roots map[int64]string, duty types.AIDuty) map[string]interface{} {
	catalog := actionCatalog(maxDelay, roots)
	hooks := map[string][]string{}
	for hook, actions := range catalog["hooks"].(map[string][]string) {
		if strings.HasPrefix(hook, "Attest") && hasRole(duty.Roles, "attester") || strings.HasPrefix(hook, "Block") && hasRole(duty.Roles, "proposer") {
			hooks[hook] = actions
		}
	}
	catalog["hooks"] = hooks
	return catalog
}
func checkDutyStillKnown(raw json.RawMessage, duty types.AIDuty, now time.Time, seconds int) error {
	var obs observationInput
	if json.Unmarshal(raw, &obs) != nil || obs.ObservedAt.IsZero() || now.Sub(obs.ObservedAt) > time.Duration(2*seconds)*time.Second {
		return fmt.Errorf("fresh duties unavailable before strategy validation")
	}
	for _, d := range obs.Duties.Opportunities {
		if d.Slot != duty.Slot {
			continue
		}
		for _, role := range duty.Roles {
			if !hasRole(d.Roles, role) {
				return fmt.Errorf("target duty changed during generation")
			}
		}
		return nil
	}
	return fmt.Errorf("target duty no longer available")
}

type pastDecision struct {
	UID      string                 `json:"uid"`
	Target   int64                  `json:"target_slot"`
	Roles    []string               `json:"roles"`
	Actions  map[string]string      `json:"actions"`
	State    string                 `json:"decision_status"`
	Error    string                 `json:"error,omitempty"`
	DryRun   bool                   `json:"dry_run"`
	Feedback map[string]interface{} `json:"feedback"`
}

func decisionFeedback(history []pastDecision, recent json.RawMessage, self int, current int64) []pastDecision {
	result := append([]pastDecision{}, history...)
	var slots []struct {
		Slot   int64              `json:"slot"`
		Events []types.AIBehavior `json:"self_behavior"`
		Blocks []struct {
			Canonical bool `json:"canonical_at_observation"`
			Proposer  int  `json:"proposer_index"`
			Votes     []struct {
				Slot       int64 `json:"vote_slot"`
				Validators []int `json:"attesting_validator_indices"`
			} `json:"votes"`
		} `json:"blocks"`
	}
	json.Unmarshal(recent, &slots)
	for i := range result {
		d := &result[i]
		phase := "observing"
		if current < d.Target {
			phase = "target_not_reached"
		}
		if len(slots) > 0 && d.Target < slots[0].Slot {
			phase = "outside_history_window"
		}
		if d.DryRun {
			phase = "not_executed_dry_run"
		} else if d.State != "applied" {
			phase = "not_applied"
		}
		events, votes, blocks := 0, 0, 0
		for _, slot := range slots {
			for _, e := range slot.Events {
				if e.UID == d.UID && e.Kind == "hook_returned" {
					events++
				}
			}
			for _, b := range slot.Blocks {
				if !b.Canonical {
					continue
				}
				if slot.Slot == d.Target && b.Proposer == self {
					blocks++
				}
				for _, v := range b.Votes {
					if v.Slot == d.Target {
						for _, validator := range v.Validators {
							if validator == self {
								votes++
								break
							}
						}
					}
				}
			}
		}
		d.Feedback = map[string]interface{}{"state": phase, "observed_hook_returns": events, "canonical_vote_inclusions": votes, "canonical_proposals": blocks, "causal_profit_attribution": "unavailable; observations do not establish strategy-caused profit; zero counts do not prove failure"}
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Target < result[j].Target })
	return result
}

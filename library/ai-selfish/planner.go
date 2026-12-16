package aiselfish

import (
	"encoding/json"
	"fmt"
	"slices"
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
func compactObservation(obs observationInput, view string, self int, history []pastDecision) (decisionInput, error) {
	input := decisionInput{SchemaVersion: "4.0", RewardView: view, Self: self, KnownRoots: map[int64]string{}, Finalized: obs.Finalized}
	var network map[string]any
	var slots []observedSlot
	if err := json.Unmarshal(obs.Network, &network); err != nil {
		return input, err
	}
	if err := json.Unmarshal(obs.Recent, &slots); err != nil {
		return input, err
	}
	if network == nil || len(slots) == 0 {
		return input, fmt.Errorf("empty network or slot window")
	}
	if obs.Current != nil {
		input.Current = *obs.Current
	}
	if view == "self_only" {
		final, err := selfFinalized(obs.Finalized, self)
		if err != nil {
			return input, err
		}
		input.Finalized = final
	}
	network["vote_format"] = []string{"vote_slot", "committee_index", "validators", "head", "source", "target", "reason?"}
	count, _ := network["slots_per_epoch"].(float64)
	slotsPerEpoch := int64(count)
	if slotsPerEpoch < 1 {
		slotsPerEpoch = 16 // Stage 1 default
	}
	mev := newMEVCredits(slotsPerEpoch)
	if mev != nil && network["reward_rules"] == nil {
		network["reward_rules"] = map[string]any{}
	}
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
		if mev != nil {
			includeMEVRules(rules)
		}
	}
	// Count real samples before selecting the last sample or filtering rows.
	quality := coverage{WindowSlots: len(slots), Warnings: append([]string{}, obs.Warnings...)}
	labels := shortRoots(slots)
	recent := make([]modelSlot, 0, len(slots))
	for _, s := range slots {
		if s.Earnings != nil && len(s.Earnings.Validators) > 0 {
			quality.EarningsSlots++
		}
		if len(s.Blocks) > 0 {
			quality.BlockSlots++
		}
		quality.BehaviorEvents += len(s.Events)
		entry := modelSlot{Slot: s.Slot, Events: s.Events, Blocks: make([]map[string]any, 0, len(s.Blocks))}
		hasReceipt := false
		for _, b := range s.Blocks {
			if b.Canonical != nil && *b.Canonical && s.Slot <= input.Current && b.Root != "" {
				input.KnownRoots[s.Slot] = b.Root
			}
			if b.Receipt != nil {
				if _, ok := b.Receipt.MS.(float64); ok {
					hasReceipt = true
				}
			}
			if b.Sync.Available && b.Sync.Signed < b.Sync.Total {
				quality.PartialSyncBlocks++
			}
			entry.Blocks = append(entry.Blocks, labels.block(s.Slot, b, mev))
		}
		if hasReceipt {
			quality.ReceiptSlots++
		}
		recent = append(recent, entry)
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
	input.DataQuality = quality
	input.EpochEarnings = epochTables(slots, slotsPerEpoch, mev, view, self)
	input.History = decisionFeedback(history, slots, self, input.Current)
	var err error
	input.Network, err = json.Marshal(network)
	if err != nil {
		return input, err
	}
	input.Recent, err = json.Marshal(recent)
	return input, err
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

// Whitelist the finalized envelope and row to exclude peer summaries, too.
func selfFinalized(raw json.RawMessage, self int) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return raw, nil
	}
	var sample map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sample); err != nil {
		return nil, err
	}
	result := map[string]interface{}{}
	keys := []string{"epoch", "finalized_checkpoint_epoch", "api_finalized", "available", "scope", "unit", "unavailable_reason"}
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
		clean := map[string]json.RawMessage{}
		for _, k := range []string{"validator_index", "head", "source", "target", "inactivity", "net_gwei"} {
			if v, ok := row[k]; ok {
				clean[k] = v
			}
		}
		selected = append(selected, clean)
	}
	result["validators"] = selected
	if len(selected) == 0 {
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
	DryRun   bool                   `json:"dry_run,omitempty"`
	Feedback map[string]interface{} `json:"feedback"`
}

func decisionFeedback(history []pastDecision, slots []observedSlot, self int, current int64) []pastDecision {
	result := append([]pastDecision{}, history...)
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
				if b.Canonical == nil || !*b.Canonical {
					continue
				}
				if id, err := b.Proposer.Int64(); err == nil && slot.Slot == d.Target && id == int64(self) {
					blocks++
				}
				for _, v := range b.Votes {
					if v.Slot != nil && *v.Slot == d.Target && slices.Contains(v.Validators, self) {
						votes++
					}
				}
			}
		}
		d.Feedback = map[string]any{"state": phase, "hooks": events, "votes": votes, "blocks": blocks}
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Target < result[j].Target })
	return result
}

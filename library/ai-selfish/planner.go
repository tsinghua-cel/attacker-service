package aiselfish

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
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
	input := decisionInput{
		sharedContext: sharedContext{SchemaVersion: "5.2", RewardView: view},
		dynamicInput:  dynamicInput{Self: self},
		KnownRoots:    map[int64]string{},
	}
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
	slices.SortStableFunc(slots, func(a, b observedSlot) int { return cmp.Compare(a.Slot, b.Slot) })
	input.Current = slots[len(slots)-1].Slot
	if obs.Current != nil {
		input.Current = *obs.Current
	}
	final, err := compactFinalized(obs.Finalized, view, self)
	if err != nil {
		return input, err
	}
	if view == "self_only" {
		input.SelfFinalized = final
	} else {
		input.Finalized = final
	}
	count, _ := network["slots_per_epoch"].(float64)
	slotsPerEpoch := int64(count)
	if slotsPerEpoch < 1 {
		slotsPerEpoch = 16 // Stage 1 default
	}
	mev := newMEVCredits(slotsPerEpoch)
	input.Network, err = compactNetwork(network, mev)
	if err != nil {
		return input, err
	}
	// Count real samples before selecting the last sample or filtering rows.
	quality := coverage{WindowSlots: len(slots), Warnings: append([]string{}, obs.Warnings...)}
	epoch := input.Current / slotsPerEpoch
	// Keep older_blocks internally linked, but never resolve E-1 or E
	// references against the shrinking E-2 portion of the window.
	first := sort.Search(len(slots), func(i int) bool { return slots[i].Slot >= (epoch-1)*slotsPerEpoch })
	olderLabels := blockIDs(slots[:first])
	recentLabels := blockIDs(slots[first:])
	input.PrevEpochBlocks = []modelSlot{}
	input.CurEpochBlocks = []modelSlot{}
	input.LocalReceipts = receiptTable{Columns: receiptColumns(mev), Rows: [][]any{}}
	var previous rewardSnapshot
	for i, s := range slots {
		labels := recentLabels
		if i < first {
			labels = olderLabels
		}
		if s.Earnings != nil && len(s.Earnings.Validators) > 0 {
			quality.EarningsSlots++
		}
		if len(s.Blocks) > 0 {
			quality.BlockSlots++
		}
		quality.BehaviorEvents += len(s.Events)
		for _, e := range s.Events {
			input.SelfBehavior = append(input.SelfBehavior, []any{s.Slot, e.Kind, uidPrefix(e.UID), e.Hook, e.Action, e.Command, e.DurationMS})
		}
		entry := modelSlot{Slot: s.Slot, Blocks: make([]modelBlock, 0, len(s.Blocks))}
		current := input.rewardSnapshot(s, slotsPerEpoch)
		if i == 0 || slots[i-1].Slot != s.Slot-1 {
			previous = nil
		}
		hasReceipt := false
		for _, b := range s.Blocks {
			if b.canonical() && s.Slot <= input.Current && b.Root != "" {
				input.KnownRoots[s.Slot] = b.Root
			}
			if input.addReceipt(s.Slot, b, mev) {
				hasReceipt = true
			}
			if b.Unavailable != "" {
				quality.Warnings = append(quality.Warnings, b.ID+": "+b.Unavailable)
			}
			if b.Sync.Available && b.Sync.Signed < b.Sync.Total {
				quality.PartialSyncBlocks++
			}
			entry.Blocks = append(entry.Blocks, labels.block(b))
		}
		input.addSlotRewards(&entry, current, previous, s.Slot%slotsPerEpoch == 0, mev)
		if mev != nil {
			clear(mev.slotCredits)
		}
		previous = current
		if hasReceipt {
			quality.ReceiptSlots++
		}
		switch s.Slot / slotsPerEpoch {
		case epoch - 1:
			input.PrevEpochBlocks = append(input.PrevEpochBlocks, entry)
		case epoch:
			input.CurEpochBlocks = append(input.CurEpochBlocks, entry)
		default:
			input.OlderBlocks = append(input.OlderBlocks, entry)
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
	input.DataQuality = quality
	input.EpochEarnings = []epochTable{}
	for _, table := range epochTables(slots, slotsPerEpoch, mev, view, self) {
		if view == "all" && mev == nil && table.Epoch == epoch-1 {
			input.PrevEpochEarnings = &table
		} else {
			input.EpochEarnings = append(input.EpochEarnings, table)
		}
	}
	input.History = decisionFeedback(history, slots, self, input.Current)
	return input, nil
}

func compactNetwork(network map[string]any, mev *mevCredits) (json.RawMessage, error) {
	network["legend"] = map[string]any{
		"block_id":       "slot or slot#fork; external=10-char hex",
		"votes":          "slot,committee,validators,head,source,target,reason?",
		"local_receipts": receiptColumns(mev),
		"slot_rewards":   "prop:[[v,delta]],att:[[v,flags,att_prov]],sync:uniform delta or [[v,delta]] (gwei)",
		"epoch_earnings": earningsColumns(mev),
	}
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
			mev.includeMEVRules(rules)
		}
		// The protocol describes accumulation, scope and null amounts once.
		for _, key := range []string{"aggregation", "amount_encoding", "estimate_scope", "operating_cost_gwei", "execution_fees_gwei"} {
			delete(rules, key)
		}
	}
	return json.Marshal(network)
}

func uidPrefix(uid string) string { return uid[:min(len(uid), 8)] }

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

// Filter a copy so the observation retains the validator's full schedule.
func activeDuties(schedule types.AISchedule) types.AISchedule {
	proposerDefault := os.Getenv("AI_PROPOSER_MODE") == "default"
	attesterDefault := os.Getenv("AI_ATTESTER_MODE") == "default"
	if !proposerDefault && !attesterDefault {
		return schedule
	}
	active := make([]types.AIDuty, 0, len(schedule.Opportunities))
	for _, d := range schedule.Opportunities {
		d.Roles = slices.DeleteFunc(slices.Clone(d.Roles), func(role string) bool {
			return role == "proposer" && proposerDefault || role == "attester" && attesterDefault
		})
		if len(d.Roles) > 0 {
			active = append(active, d)
		}
	}
	schedule.Opportunities = active
	return schedule
}

// A serial call can finish inside another duty's lead window.
func selectDuty(schedule types.AISchedule, now, lead int64, attempted map[int64]bool, chain types.ChainBaseInfo, at time.Time) (types.AIDuty, bool) {
	var first types.AIDuty
	found := false
	for _, d := range activeDuties(schedule).Opportunities {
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
	UID          string
	Target       int64
	Roles        []string
	Actions      map[string]string
	State, Error string
	DryRun       bool
}

func decisionFeedback(history []pastDecision, slots []observedSlot, self int, current int64) [][]any {
	ordered := slices.Clone(history)
	slices.SortStableFunc(ordered, func(a, b pastDecision) int { return cmp.Compare(a.Target, b.Target) })
	var result [][]any
	for _, d := range ordered {
		phase := "obs"
		if current < d.Target {
			phase = "target_not_reached"
		}
		if len(slots) > 0 && d.Target < slots[0].Slot {
			phase = "out"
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
				if !b.canonical() {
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
		roles := ""
		if hasRole(d.Roles, "attester") {
			roles += "A"
		}
		if hasRole(d.Roles, "proposer") {
			roles += "P"
		}
		row := []any{uidPrefix(d.UID), d.Target, roles, d.Actions, d.State, phase, events, votes, blocks}
		if d.Error != "" {
			row = append(row, d.Error)
		}
		result = append(result, row)
	}
	return result
}

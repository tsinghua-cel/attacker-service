package aiselfish

import (
	"cmp"
	"encoding/json"
	"maps"
	"math/big"
	"slices"
	"strconv"
)

type earningsSample struct {
	HeadSlot   *int64              `json:"head_slot"`
	Validators []validatorEarnings `json:"validators"`
}

type participationComponent struct {
	Included *bool `json:"included"`
}

type validatorEarnings struct {
	Index    json.Number `json:"validator_index"`
	Epoch    *int64      `json:"epoch"`
	Balance  *string     `json:"balance_gwei"`
	Duty     *int64      `json:"attestation_duty_slot"`
	State    string      `json:"attestation_duty_state"`
	Estimate *string     `json:"estimated_current_epoch_consensus_net_gwei"`
	Credits  struct {
		Proposer *string `json:"proposer_gwei"`
		Sync     *string `json:"sync_committee_net_gwei"`
	} `json:"credited_current_epoch"`
	Attestation struct {
		Net        *string                           `json:"net_gwei"`
		Components map[string]participationComponent `json:"components"`
	} `json:"attestation_estimate"`
	Unavailable       string `json:"unavailable_reason"`
	CreditUnavailable string `json:"credit_unavailable_reason"`
}

type epochTable struct {
	Epoch int64                        `json:"epoch"`
	AsOf  int64                        `json:"as_of_slot"`
	Rows  [][]any                      `json:"rows"`
	Notes map[string]map[string]string `json:"notes,omitempty"`
}

func (v validatorEarnings) flags() any {
	flags := []byte("STH")
	for i, name := range []string{"source", "target", "head"} {
		included := v.Attestation.Components[name].Included
		if included == nil {
			return nil
		}
		if !*included {
			flags[i] = '-'
		}
	}
	return string(flags)
}

func dutyState(state string) string {
	switch state {
	case "included_all_flags":
		return "inc"
	case "pending_inclusion_or_missing":
		return "pend"
	case "due_now":
		return "due"
	case "not_due":
		return "nd"
	default:
		return "unk"
	}
}

// Keep large amounts exact for JSON consumers that decode numbers as float64.
func amount(value *string) any {
	if value == nil {
		return nil
	}
	if n, err := strconv.ParseInt(*value, 10, 64); err == nil && n > -(1<<53) && n < 1<<53 {
		return n
	}
	return *value
}

type slotRewards struct {
	Prop [][]any `json:"prop,omitempty"`
	Att  [][]any `json:"att,omitempty"`
	Sync any     `json:"sync,omitempty"`
}

// A missing credit is unknown, even when the other endpoint is zero.
func creditDelta(now, before *string) any {
	if now == nil || before == nil {
		return nil
	}
	a, ok := new(big.Int).SetString(*now, 10)
	if !ok {
		return nil
	}
	b, ok := new(big.Int).SetString(*before, 10)
	if !ok {
		return nil
	}
	delta := a.Sub(a, b).String()
	return amount(&delta)
}

type rewardState struct {
	prop, sync, net *string
	flags           any
	state           string
}

type rewardSnapshot map[int64]rewardState

// A lagging head from the prior epoch cannot be used as a baseline.
// Validator order can change between Beacon API responses.
func (in *decisionInput) rewardSnapshot(s observedSlot, slotsPerEpoch int64) rewardSnapshot {
	epoch := s.Slot / slotsPerEpoch
	sample := s.Earnings
	if sample == nil || (sample.HeadSlot != nil && *sample.HeadSlot/slotsPerEpoch != epoch) {
		return nil
	}
	rows := make(rewardSnapshot)
	for _, v := range sample.Validators {
		id, err := v.Index.Int64()
		if err != nil || id < 0 || (v.Epoch != nil && *v.Epoch != epoch) {
			continue
		}
		if in.RewardView == "self_only" && id != int64(in.Self) {
			continue
		}
		rows[id] = rewardState{v.Credits.Proposer, v.Credits.Sync, v.Attestation.Net, v.flags(), v.State}
	}
	return rows
}

func (v rewardState) participationChanged(prev rewardState) bool {
	flagsChanged := v.flags != nil && prev.flags != nil && v.flags != prev.flags
	stateChanged := v.state != "" && prev.state != "" && v.state != prev.state
	return flagsChanged || stateChanged
}

// Zero counts for uniformity but never needs its own row.
type syncDeltas struct {
	rows  [][]any
	first any
	mixed bool
}

func (d *syncDeltas) add(id int64, delta any) {
	if delta == nil {
		return
	}
	if d.first == nil {
		d.first = delta
	} else if delta != d.first {
		d.mixed = true
	}
	if delta != int64(0) {
		d.rows = append(d.rows, []any{id, delta})
	}
}

func (d syncDeltas) compact() any {
	if d.mixed {
		return d.rows
	}
	if len(d.rows) == 0 {
		return nil
	}
	return d.first
}

func (in *decisionInput) addSlotRewards(entry *modelSlot, current, previous rewardSnapshot, reset bool, mev *mevCredits) {
	var rewards slotRewards
	var syncs syncDeltas
	for _, id := range slices.Sorted(maps.Keys(current)) {
		v := current[id]
		prev, ok := previous[id]
		if reset {
			// The epoch starts independently of the shrinking older window.
			zero := "0"
			prev = rewardState{prop: &zero, sync: &zero, flags: "---", state: "not_due"}
		} else if !ok {
			continue
		}
		if mev != nil && mev.blind {
			v.prop = addCredit(v.prop, mev.slotCredits[id])
		}
		prop := creditDelta(v.prop, prev.prop)
		if prop == int64(0) {
			prop = nil
		}
		syncs.add(id, creditDelta(v.sync, prev.sync))
		attChanged := v.participationChanged(prev)
		if in.RewardView == "self_only" {
			// The snapshot contains at most one validator in this view.
			sync := syncs.compact()
			if prop != nil || attChanged || sync != nil {
				var flags, net any
				if attChanged {
					flags, net = v.flags, amount(v.net)
				}
				in.SelfSlotRewards = append(in.SelfSlotRewards, []any{entry.Slot, prop, flags, net, sync})
			}
			return
		}
		if prop != nil {
			rewards.Prop = append(rewards.Prop, []any{id, prop})
		}
		if attChanged {
			rewards.Att = append(rewards.Att, []any{id, v.flags, amount(v.net)})
		}
	}
	rewards.Sync = syncs.compact()
	if len(rewards.Prop) > 0 || len(rewards.Att) > 0 || rewards.Sync != nil {
		entry.Rewards = &rewards
	}
}

// All epochs in a request use the same columns, advertised once in network.
func earningsColumns(mev *mevCredits) []string {
	columns := []string{"v", "bal", "duty_slot", "duty_state", "flags", "prop", "sync", "att_prov"}
	if mev != nil && !mev.blind {
		columns = append(columns, "el_mev")
	}
	columns = append(columns, "est")
	return columns
}

// Validator order in a Beacon API response is not part of the chain state.
func sortValidatorRows(rows [][]any) {
	slices.SortStableFunc(rows, func(a, b []any) int { return cmp.Compare(a[0].(int64), b[0].(int64)) })
}

// The collector samples in chronological order. At a boundary the sampled
// head (and hence its earnings epoch) can lag the observation slot.
func epochTables(slots []observedSlot, slotsPerEpoch int64, mev *mevCredits, view string, self int) []epochTable {
	latest := map[int64]observedSlot{}
	for _, s := range slots {
		sample := s.Earnings
		if sample == nil || len(sample.Validators) == 0 {
			continue
		}
		epoch := s.Slot / slotsPerEpoch
		if sample.HeadSlot != nil {
			epoch = *sample.HeadSlot / slotsPerEpoch
		}
		if e := sample.Validators[0].Epoch; e != nil {
			epoch = *e
		}
		latest[epoch] = s
	}
	tables := make([]epochTable, 0, len(latest))
	for _, epoch := range slices.Sorted(maps.Keys(latest)) {
		s := latest[epoch]
		table := epochTable{Epoch: epoch, AsOf: s.Slot, Rows: [][]any{}}
		if s.Earnings.HeadSlot != nil {
			table.AsOf = *s.Earnings.HeadSlot
		}
		for _, v := range s.Earnings.Validators {
			id, err := v.Index.Int64()
			if err != nil || id < 0 || (view == "self_only" && id != int64(self)) {
				continue
			}
			prop, est := v.Credits.Proposer, v.Estimate
			var credit *big.Int
			if mev != nil {
				credit = mev.totals[proposerEpoch{epoch, id}]
				est = addCredit(est, credit)
				if mev.blind {
					prop = addCredit(prop, credit)
				}
			}
			row := []any{id, amount(v.Balance), v.Duty, dutyState(v.State), v.flags(), amount(prop), amount(v.Credits.Sync), amount(v.Attestation.Net)}
			if mev != nil && !mev.blind {
				if credit == nil {
					credit = new(big.Int)
				}
				value := credit.String()
				row = append(row, amount(&value))
			}
			table.Rows = append(table.Rows, append(row, amount(est)))
			if v.Unavailable != "" || v.CreditUnavailable != "" {
				if table.Notes == nil {
					table.Notes = map[string]map[string]string{}
				}
				notes := map[string]string{}
				if v.Unavailable != "" {
					notes["unavailable_reason"] = v.Unavailable
				}
				if v.CreditUnavailable != "" {
					notes["credit_unavailable_reason"] = v.CreditUnavailable
				}
				table.Notes[strconv.FormatInt(id, 10)] = notes
			}
		}
		sortValidatorRows(table.Rows)
		tables = append(tables, table)
	}
	return tables
}

// Only expose expected envelope and row fields. In particular, peer totals
// and rankings must never survive self_only filtering.
func compactFinalized(raw json.RawMessage, view string, self int) (json.RawMessage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return raw, nil
	}
	var sample map[string]json.RawMessage
	if err := json.Unmarshal(raw, &sample); err != nil {
		return nil, err
	}
	result := map[string]any{}
	for _, key := range []string{"epoch", "finalized_checkpoint_epoch", "api_finalized", "available", "scope", "unit", "unavailable_reason"} {
		if v, ok := sample[key]; ok {
			result[key] = v
		}
	}
	var validators []map[string]json.RawMessage
	if data := sample["validators"]; data != nil {
		if err := json.Unmarshal(data, &validators); err != nil {
			return nil, err
		}
	}
	columns := []string{"validator_index", "source", "target", "head", "inactivity", "net_gwei"}
	rows := [][]any{}
	for _, v := range validators {
		var index json.Number
		if err := json.Unmarshal(v["validator_index"], &index); err != nil {
			continue
		}
		id, err := index.Int64()
		if err != nil || id < 0 || (view == "self_only" && id != int64(self)) {
			continue
		}
		row := []any{id}
		for _, key := range columns[1:] {
			var n json.Number
			if raw := v[key]; raw != nil {
				if err := json.Unmarshal(raw, &n); err != nil {
					return nil, err
				}
			}
			var value any
			if n != "" {
				str := n.String()
				value = amount(&str)
			}
			row = append(row, value)
		}
		rows = append(rows, row)
	}
	if len(rows) > 0 {
		sortValidatorRows(rows)
		result["columns"], result["rows"] = columns, rows
	} else {
		result["available"] = false
	}
	return json.Marshal(result)
}

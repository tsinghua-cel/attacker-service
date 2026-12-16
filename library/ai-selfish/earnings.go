package aiselfish

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

type earningsSample struct {
	HeadSlot   *int64              `json:"head_slot"`
	Validators []validatorEarnings `json:"validators"`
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
		Net        *string `json:"net_gwei"`
		Components map[string]struct {
			Included *bool `json:"included"`
		} `json:"components"`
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

// All epochs in a request use the same columns, advertised once in network.
func earningsColumns(mev *mevCredits) []string {
	columns := []string{"v", "bal", "duty_slot", "duty_state", "flags", "prop", "sync", "att_prov"}
	if mev != nil {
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
			row := []any{id, amount(v.Balance), v.Duty, dutyState(v.State), v.flags(), amount(v.Credits.Proposer), amount(v.Credits.Sync), amount(v.Attestation.Net)}
			est := v.Estimate
			if mev != nil {
				var credit string
				credit, est = mev.addToEstimate(epoch, id, est)
				row = append(row, amount(&credit))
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

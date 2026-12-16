package aiselfish

import (
	"math"
	"math/big"
	"slices"
	"strconv"
)

type proposerEpoch struct {
	epoch, validator int64
}

// One accumulator per model request. The collector supplies slots oldest first
// and marks the canonical branch against the latest observation's head.
type mevCredits struct {
	rate, capMS, slotsPerEpoch int64
	totals                     map[proposerEpoch]*big.Int
}

func newMEVCredits(network map[string]interface{}) *mevCredits {
	rate := slotSetting("AI_EL_MEV_RATE_GWEI_PER_MS")
	if rate == 0 {
		return nil
	}
	capMS := slotSetting("AI_EL_MEV_CAP_MS")
	if capMS < 100 || capMS > 60000 {
		capMS = 2500
	}
	slots, _ := network["slots_per_epoch"].(float64)
	if slots < 1 {
		slots = 16 // Stage 1
	}
	if _, ok := network["reward_rules"].(map[string]interface{}); !ok && network != nil {
		network["reward_rules"] = map[string]interface{}{}
	}
	return &mevCredits{rate, capMS, int64(slots), make(map[proposerEpoch]*big.Int)}
}

func includeMEVRules(rules map[string]interface{}) {
	for _, key := range []string{"excludes", "excluded_or_unavailable"} {
		if items, ok := rules[key].([]interface{}); ok {
			rules[key] = slices.DeleteFunc(items, func(item interface{}) bool {
				return item == "execution-layer fees/MEV" || item == "execution fees/MEV"
			})
		}
	}
	delete(rules, "execution_fees_gwei")
	rules["estimate_scope"] = "consensus proposer and sync credits plus provisional current-epoch attestation net and simulated execution-layer fees/MEV"
	rules["el_mev_semantics"] = "Execution-layer fee/MEV income is included in block el_mev_gwei, credited_el_mev_gwei, and epoch_estimate_gwei for canonical blocks only (non-canonical/orphaned blocks earn 0). Actual per-block EL/MEV depends on observed block timing and network conditions; no fixed formula is assumed."
}

// Snapshot indices are numbers, Beacon API indices can be decimal strings.
func validatorIndex(value interface{}) (int64, bool) {
	switch v := value.(type) {
	case float64:
		return int64(v), v >= 0 && math.Trunc(v) == v
	case string:
		n, err := strconv.ParseInt(v, 10, 64)
		return n, err == nil && n >= 0
	}
	return 0, false
}

func (m *mevCredits) slotEpoch(slot map[string]interface{}) int64 {
	n, _ := slot["slot"].(float64)
	return int64(n) / m.slotsPerEpoch
}

func (m *mevCredits) creditBlock(slot, block map[string]interface{}) {
	block["el_mev_gwei"] = nil
	if block["canonical_at_observation"] == false {
		block["el_mev_gwei"] = "0"
		return
	}
	receipt, _ := block["node_receipt"].(map[string]interface{})
	ms, ok := receipt["since_slot_start_ms"].(float64)
	if block["canonical_at_observation"] != true || !ok || ms < 0 {
		return
	}
	effective := int64(min(math.Round(ms), float64(m.capMS)))
	// Products and epoch totals can exceed int64 even with a valid int64 rate.
	income := new(big.Int).Mul(big.NewInt(effective), big.NewInt(m.rate))
	block["el_mev_gwei"] = income.String()
	if proposer, ok := validatorIndex(block["proposer_index"]); ok {
		key := proposerEpoch{m.slotEpoch(slot), proposer}
		if m.totals[key] == nil {
			m.totals[key] = new(big.Int)
		}
		m.totals[key].Add(m.totals[key], income)
	}
}

func (m *mevCredits) addToEstimate(slot, row map[string]interface{}) {
	epoch := m.slotEpoch(slot)
	if e, ok := row["epoch"].(float64); ok {
		epoch = int64(e) // The sampled head can lag at an epoch boundary.
	}
	index, ok := validatorIndex(row["validator_index"])
	credit := new(big.Int)
	if total := m.totals[proposerEpoch{epoch, index}]; ok && total != nil {
		credit = total
	}
	row["credited_el_mev_gwei"] = credit.String()
	row["cl_epoch_estimate_gwei"] = row["epoch_estimate_gwei"]
	if text, ok := row["epoch_estimate_gwei"].(string); ok {
		if cl, valid := new(big.Int).SetString(text, 10); valid {
			row["epoch_estimate_gwei"] = cl.Add(cl, credit).String()
		}
	}
}

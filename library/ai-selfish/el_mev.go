package aiselfish

import (
	"math"
	"math/big"
	"slices"
)

type proposerEpoch struct {
	epoch, validator int64
}

// One accumulator per model request. The collector supplies slots oldest first
// and marks the canonical branch against the latest observation's head.
type mevCredits struct {
	rate, capMS, thresholdMS, slotsPerEpoch int64
	blind                                   bool
	slotCredits                             map[int64]*big.Int
	totals                                  map[proposerEpoch]*big.Int
}

func newMEVCredits(slots int64) *mevCredits {
	rate := slotSetting("AI_EL_MEV_RATE_GWEI_PER_MS")
	if rate == 0 {
		return nil
	}
	capMS := slotSetting("AI_EL_MEV_CAP_MS")
	if capMS < 100 || capMS > 60000 {
		capMS = 2500
	}
	return &mevCredits{
		blind: blindMEV(), slotCredits: make(map[int64]*big.Int),
		rate:          rate,
		capMS:         capMS,
		thresholdMS:   slotSetting("AI_EL_MEV_THRESHOLD_MS"),
		slotsPerEpoch: slots,
		totals:        make(map[proposerEpoch]*big.Int),
	}
}

func (m *mevCredits) includeMEVRules(rules map[string]interface{}) {
	for _, key := range []string{"excludes", "excluded_or_unavailable"} {
		if items, ok := rules[key].([]interface{}); ok {
			rules[key] = slices.DeleteFunc(items, func(item interface{}) bool {
				return item == "execution-layer fees/MEV" || item == "execution fees/MEV"
			})
		}
	}
	if m.blind {
		delete(rules, "el_mev_semantics")
		return
	}
	rules["el_mev_semantics"] = "el_mev sums known canonical local_receipts.el_mev in this window by epoch and proposer; orphans earn 0. Income depends on timing and network conditions; no fixed formula is assumed."
}

// Use the original receipt, before rounding to one decimal for display.
func (m *mevCredits) creditBlock(slot int64, b observedBlock) any {
	if b.Canonical == nil {
		return nil
	}
	if !*b.Canonical {
		return "0"
	}
	if b.Receipt == nil {
		return nil
	}
	ms, ok := b.Receipt.MS.(float64)
	if !ok || ms < 0 {
		return nil
	}
	capped := int64(min(math.Round(ms), float64(m.capMS)))
	effective := max(0, capped-m.thresholdMS)
	// Products and epoch totals can exceed int64 even with a valid int64 rate.
	income := new(big.Int).Mul(big.NewInt(effective), big.NewInt(m.rate))
	if proposer, err := b.Proposer.Int64(); err == nil && proposer >= 0 {
		key := proposerEpoch{slot / m.slotsPerEpoch, proposer}
		if m.totals[key] == nil {
			m.totals[key] = new(big.Int)
		}
		m.totals[key].Add(m.totals[key], income)
		if m.blind && income.Sign() != 0 {
			if m.slotCredits[proposer] == nil {
				m.slotCredits[proposer] = new(big.Int)
			}
			m.slotCredits[proposer].Add(m.slotCredits[proposer], income)
		}
	}
	return income.String()
}

// Keep unknown amounts unknown and leave the raw consensus baseline intact.
func addCredit(base *string, credit *big.Int) *string {
	if base == nil || credit == nil {
		return base
	}
	n, ok := new(big.Int).SetString(*base, 10)
	if !ok {
		return nil
	}
	total := n.Add(n, credit).String()
	return &total
}

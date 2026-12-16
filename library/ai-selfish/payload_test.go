package aiselfish

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tsinghua-cel/attacker-service/types"
)

func fixtureRoot(slot int64) string {
	return fmt.Sprintf("0x%x", sha256.Sum256([]byte(fmt.Sprint(slot))))
}

func fixtureJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func payloadFixture(t *testing.T, current int64) (observationInput, []pastDecision) {
	type object = map[string]any
	var slots, final []object
	for v := 0; v < 16; v++ {
		final = append(final, object{"validator_index": fmt.Sprint(v), "source": "23142", "target": "42977", "head": "23142", "inactivity": "0", "net_gwei": "89261"})
	}
	for s := current - 31; s <= current; s++ {
		var rows []object
		for v := int64(0); v < 16; v++ {
			duty := s/16*16 + v
			state := "included_all_flags"
			if duty > s {
				state = "not_due"
			} else if duty == s {
				state = "due_now"
			}
			flag := object{"included": duty < s}
			rows = append(rows, object{
				"validator_index": v, "epoch": s / 16, "balance_gwei": fmt.Sprint(32000000000 + s*1000 + v),
				"attestation_duty_slot": duty, "attestation_duty_state": state,
				"credited_current_epoch":                     object{"proposer_gwei": "14242", "sync_committee_net_gwei": "3200"},
				"attestation_estimate":                       object{"net_gwei": "89261", "components": object{"source": flag, "target": flag, "head": flag}},
				"estimated_current_epoch_consensus_net_gwei": "106703",
			})
		}
		checkpoint := func(e int64) object { return object{"epoch": fmt.Sprint(e), "root": fixtureRoot(e * 16)} }
		vote := object{"vote_slot": s - 1, "committee_index": "0", "attesting_validator_indices": []int64{(s - 1) % 16}, "head_root": fixtureRoot(s - 1), "source": checkpoint((s-1)/16 - 1), "target": checkpoint((s - 1) / 16)}
		block := object{"root": fixtureRoot(s), "parent_root": fixtureRoot(s - 1), "proposer_index": s % 16, "canonical_at_observation": true,
			"node_receipt":   object{"since_slot_start_ms": 126.728591, "source": "gossip", "received_at_unix_nano": "1795000105126728591"},
			"sync_aggregate": object{"available": true, "signed_positions": 512, "total_positions": 512}, "votes": []object{vote}}
		slots = append(slots, object{"slot": s, "blocks": []object{block}, "self_behavior": []any{}, "earnings": object{"sampled_at": "2026-12-16T11:00:00Z", "head_slot": s, "head_root": fixtureRoot(s), "validators": rows}})
	}
	network := json.RawMessage(`{"seconds_per_slot":6,"slots_per_epoch":16,"genesis_time":1795000000,"reward_rules":{"unit":"gwei","amount_encoding":"decimal string","estimate_scope":"consensus proposer and sync credits plus provisional current-epoch attestation net; not full economic net","aggregation":"current-epoch cumulative; do not sum across slots; reset at epoch boundary","attestation_method":"Altair participation flags, net if epoch ended now; inactivity leak/inactive/slashed estimates unavailable","excluded_or_unavailable":["execution fees/MEV","operating costs","deposits/withdrawals","slashing penalties outside block reward endpoint"],"execution_fees_gwei":null,"operating_cost_gwei":null,"constants":{"BASE_REWARD_FACTOR":"64","EFFECTIVE_BALANCE_INCREMENT":"1000000000","TIMELY_SOURCE_WEIGHT":"14","TIMELY_TARGET_WEIGHT":"26","TIMELY_HEAD_WEIGHT":"14","WEIGHT_DENOMINATOR":"64","PROPOSER_WEIGHT":"8","SYNC_REWARD_WEIGHT":"2","MIN_ATTESTATION_INCLUSION_DELAY":"1","INTERVALS_PER_SLOT":"3","SYNC_COMMITTEE_SIZE":"512","MIN_EPOCHS_TO_INACTIVITY_PENALTY":"4"}}}`)
	obs := observationInput{Current: &current, Network: network, Recent: fixtureJSON(t, slots), Finalized: fixtureJSON(t, object{"epoch": 7, "finalized_checkpoint_epoch": 9, "available": true, "api_finalized": true, "unit": "gwei", "scope": "finalized attestation rewards only; excludes proposer, sync and execution rewards", "validators": final}),
		Duties: types.AISchedule{AnchorRoot: fixtureRoot(current), Opportunities: []types.AIDuty{{Slot: current + 3, Roles: []string{"attester"}}, {Slot: current + 8, Roles: []string{"proposer"}}}}}
	var history []pastDecision
	for i := int64(0); i < 10; i++ {
		history = append(history, pastDecision{UID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i), Target: 96 + i*8, Roles: []string{"attester"}, State: "applied", Actions: map[string]string{}})
	}
	return obs, history
}

func fixturePayload(t *testing.T, current int64) []byte {
	obs, history := payloadFixture(t, current)
	if len(obs.Recent) <= 180000 {
		t.Fatalf("undersized raw window: %d bytes", len(obs.Recent))
	}
	in, err := compactObservation(obs, "all", 3, history)
	if err != nil {
		t.Fatal(err)
	}
	if in.DataQuality.EarningsSlots != 32 || len(in.KnownRoots) != 32 || in.KnownRoots[current] != fixtureRoot(current) {
		t.Fatal("lost raw coverage or roots")
	}
	in.ExecutionMode = "apply"
	in.MemoryScope = "current service process; last 64 decisions; chain observations are not causal profit attribution"
	in.SelfDuties = obs.Duties
	in.TargetDuty = obs.Duties.Opportunities[0]
	in.Target = current + 3
	in.RequestID = fmt.Sprintf("00000000-0000-4000-8000-%012d", current)
	in.Timing = map[string]any{"wall_clock_slot": current, "request_at": "2026-12-16T11:00:01Z", "observed_at": "2026-12-16T11:00:00Z", "target_start_at": "2026-12-16T11:00:18Z", "request_deadline": "2026-12-16T11:00:17.75Z", "observation_age_ms": 1000, "provider_timeout_seconds": 15}
	in.Available = dutyCatalog(12, in.KnownRoots, in.TargetDuty)
	return fixtureJSON(t, in)
}

func TestPayloadSize(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "false")
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	// Measured by running this same fixture through the v3 serializer at 43793e6.
	a, b := fixturePayload(t, 175), fixturePayload(t, 176)
	for _, tc := range []struct {
		before int
		after  []byte
	}{{209854, a}, {209884, b}} {
		t.Logf("user: %d -> %d bytes (%.2f%% reduction)", tc.before, len(tc.after), 100*(1-float64(len(tc.after))/float64(tc.before)))
		if len(tc.after) >= 18000 || len(tc.after)*10 >= tc.before {
			t.Fatal("payload budget exceeded")
		}
	}
	common := 0
	for common < min(len(a), len(b)) && a[common] == b[common] {
		common++
	}
	t.Logf("common prefix: %d user bytes + %d system bytes", common, len(systemPrompt()))
	if common < 1600 || !bytes.Contains(a[:common], []byte(`"observed_slots":[`)) {
		t.Fatal("early prefix divergence")
	}
	// Both rounds have the same duty type but the observed slot list advances.
	fields := []string{"schema_version", "reward_view", "execution_mode", "memory_scope", "network", "available_actions", "self_validator_index", "strategy_level", "finalized_attestation_rewards", "epoch_earnings", "recent_slots", "decision_history", "data_quality", "self_duties", "target_duty", "current_slot", "target_slot", "request_id", "timing"}
	dec := json.NewDecoder(bytes.NewReader(a))
	dec.Token()
	for _, field := range fields {
		key, err := dec.Token()
		if err != nil || key != field {
			t.Fatalf("want %s, got %v (%v)", field, key, err)
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatal(err)
		}
	}
	if dec.More() {
		t.Fatal("unexpected input field")
	}
	for _, field := range []string{`"earnings":`, `"received_at_unix_nano":`, `"dry_run":false`, `"error":""`, `"causal_profit_attribution"`, `"self_behavior":[]`, fixtureRoot(144)} {
		if bytes.Contains(a, []byte(field)) {
			t.Fatal(field)
		}
	}
}

func TestEpochSamplesAndPrivacy(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	obs, h := payloadFixture(t, 176)
	all, err := compactObservation(obs, "all", 3, h)
	if err != nil || len(all.EpochEarnings) != 3 {
		t.Fatal(err, all.EpochEarnings)
	}
	for i, want := range []int64{159, 175, 176} {
		table := all.EpochEarnings[i]
		if table.Epoch != want/16 || table.AsOf != want || len(table.Rows) != 16 || table.Notes != nil {
			t.Fatal(table)
		}
		if row := table.Rows[0]; *(row[1].(*string)) != fmt.Sprint(32000000000+want*1000) || len(row) != len(table.Columns) {
			t.Fatal(row)
		}
	}
	if all.EpochEarnings[0].Rows[0][4] != "STH" || all.EpochEarnings[2].Rows[0][4] != "---" || all.EpochEarnings[2].Rows[0][3] != "due" {
		t.Fatal("wrong participation state")
	}
	var slots []map[string]json.RawMessage
	if err := json.Unmarshal(obs.Recent, &slots); err != nil {
		t.Fatal(err)
	}
	delete(slots[30], "earnings")
	obs.Recent = fixtureJSON(t, slots)
	self, err := compactObservation(obs, "self_only", 3, h)
	if err != nil || self.DataQuality.EarningsSlots != 31 || self.EpochEarnings[1].AsOf != 174 {
		t.Fatal(err, self.DataQuality)
	}
	for _, table := range self.EpochEarnings {
		if len(table.Rows) != 1 || table.Rows[0][0] != int64(3) {
			t.Fatal(table)
		}
	}
	if strings.Count(string(self.Finalized), "validator_index") != 1 || !strings.Contains(string(self.Finalized), `"validator_index":"3"`) {
		t.Fatal(string(self.Finalized))
	}
}

func TestLaggingHeadAndMissingCredits(t *testing.T) {
	obs := observationInput{Network: json.RawMessage(`{"slots_per_epoch":16}`), Recent: json.RawMessage(`[
 {"slot":15,"earnings":{"validators":[{"validator_index":3,"epoch":0}]}},
 {"slot":16,"earnings":{"head_slot":15,"validators":[
 {"validator_index":"3","epoch":0,"attestation_duty_state":"pending_inclusion_or_missing","attestation_estimate":{"components":{"source":{"included":true},"target":{"included":true},"head":{"included":false}}},"credit_unavailable_reason":"incomplete"},
 {"validator_index":4,"epoch":0,"unavailable_reason":"peer"}]}},
 {"slot":17,"earnings":{"validators":[{"validator_index":4,"epoch":1,"unavailable_reason":"peer"}]}}
 ]`)}
	in, err := compactObservation(obs, "self_only", 3, nil)
	if err != nil || len(in.EpochEarnings) != 2 || in.DataQuality.EarningsSlots != 3 || strings.Contains(string(fixtureJSON(t, in)), "peer") {
		t.Fatal(err, in.EpochEarnings)
	}
	table := in.EpochEarnings[0]
	if table.AsOf != 15 || table.Notes["3"]["credit_unavailable_reason"] != "incomplete" || table.Rows[0][3] != "pend" || table.Rows[0][4] != "ST-" || len(in.EpochEarnings[1].Rows) != 0 {
		t.Fatal(in.EpochEarnings)
	}
}

type rootBackend struct {
	types.ServiceBackend
	root string
}

func (b rootBackend) GetSlotRoot(int64) (string, error) { return b.root, nil }

func TestCompactForksAndGroupedVotes(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	current := int64(31)
	first := "0xdeadbeef1" + strings.Repeat("a", 55)
	second := "0xdeadbeef2" + strings.Repeat("b", 55)
	raw := fmt.Sprintf(`[
 {"slot":30,"blocks":[{"root":%q,"parent_root":%q,"canonical_at_observation":true,"proposer_index":3,
 "node_receipt":{"source":"gossip","since_slot_start_ms":126.72},
 "votes":[
 {"vote_slot":29,"committee_index":"0","head_root":%q,"source":{"root":%q,"epoch":"0"},"target":{"root":%q,"epoch":"1"},"attesting_validator_indices":[9,3]},
 {"vote_slot":29,"committee_index":0,"head_root":%q,"source":{"root":%q,"epoch":0},"target":{"root":%q,"epoch":1},"attesting_validator_indices":[1,9]},
 {"vote_slot":29,"committee_index":1,"head_root":%q,"attesting_validator_indices":[1]},
 {"vote_slot":29,"committee_index":1,"head_root":%q,"attesting_validator_indices":null,"unavailable_reason":"unknown"}
 ]},{"root":%q,"canonical_at_observation":false,"votes":null}],
 "self_behavior":[{"kind":"hook_returned","slot":30,"strategy_uid":"a"}]},
 {"slot":31,"blocks":[{"root":%q,"parent_root":%q,"canonical_at_observation":true,"votes":[]}]}
 ]`, first, fixtureRoot(29), first, second, first, first, second, first, second, second, second, fixtureRoot(31), first)
	obs := observationInput{Network: json.RawMessage(`{}`), Current: &current, Recent: json.RawMessage(raw)}
	in, err := compactObservation(obs, "all", 3, []pastDecision{{UID: "a", Target: 30, State: "applied"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"root":"0xdeadbeef1"`, `"parent":"0xdeadbeef1"`, `"root":"0xdeadbeef2"`,
		`"receipt_ms":126.7,"receipt_src":"gossip"`, `"canon":false`,
		`[29,0,[1,3,9],"0xdeadbeef1","0:0xdeadbeef2","1:0xdeadbeef1"]`,
		`[29,1,[1],"0xdeadbeef2",null,null]`, `[29,1,null,"0xdeadbeef2",null,null,"unknown"]`,
		`"votes":null`, `"votes":[]`, `"self_behavior":[{`,
	} {
		if !strings.Contains(string(in.Recent), want) {
			t.Fatalf("missing %s in %s", want, in.Recent)
		}
	}
	if in.History[0].Feedback["hooks"] != 1 || in.History[0].Feedback["blocks"] != 1 {
		t.Fatal(in.History)
	}
	selectors := actionCatalog(12, in.KnownRoots)["root_selectors"]
	if !strings.Contains(string(fixtureJSON(t, selectors)), `"observed_slots":[30,31]`) {
		t.Fatal(selectors)
	}
	strategy := types.Strategy{Slots: []types.SlotStrategy{{Actions: map[string]string{"AttestBeforeSign": "modifyAttestHead:30"}}}}
	if checkSelectedRoots(strategy, in, rootBackend{root: first}) != nil || checkSelectedRoots(strategy, in, rootBackend{root: first[:65] + "d"}) == nil {
		t.Fatal("must compare full root")
	}
}

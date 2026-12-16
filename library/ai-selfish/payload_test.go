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
		history = append(history, pastDecision{UID: fmt.Sprintf("%08d-0000-4000-8000-000000000000", i), Target: 96 + i*8, Roles: []string{"attester"}, State: "applied", Actions: map[string]string{}})
	}
	return obs, history
}

func fixturePayload(t *testing.T, current int64, self int, role string, finalized bool) (string, []byte) {
	obs, history := payloadFixture(t, current)
	if len(obs.Recent) <= 180000 {
		t.Fatalf("undersized raw window: %d bytes", len(obs.Recent))
	}
	obs.Recent = bytes.ReplaceAll(obs.Recent, []byte("126.728591"), []byte(fmt.Sprintf("%d.728591", 124+self)))
	obs.Duties.Opportunities[0].Roles = []string{role}
	if !finalized {
		obs.Finalized = json.RawMessage(`{"epoch":112,"available":false,"scope":"attestation rewards only","unavailable_reason":"reward API unavailable, empty, or not finalized"}`)
	}
	in, err := compactObservation(obs, "all", self, history)
	if err != nil {
		t.Fatal(err)
	}
	if in.DataQuality.EarningsSlots != 32 || len(in.KnownRoots) != 32 || in.KnownRoots[current] != fixtureRoot(current) {
		t.Fatal("lost raw coverage or roots")
	}
	in.ExecutionMode = "apply"
	in.MemoryScope = "current service process; last 64 decisions"
	in.SelfDuties = obs.Duties
	in.TargetDuty = obs.Duties.Opportunities[0]
	in.Target = current + 3
	in.RequestID = fmt.Sprintf("00000000-0000-4000-8000-%012d", current)
	in.Timing = map[string]any{"wall_clock_slot": current, "request_at": "2026-12-16T11:00:01Z", "observed_at": "2026-12-16T11:00:00Z", "target_start_at": "2026-12-16T11:00:18Z", "request_deadline": "2026-12-16T11:00:17.75Z", "observation_age_ms": 1000, "provider_timeout_seconds": 15}
	in.MaxDelay = 12
	system, user, err := in.messages()
	if err != nil {
		t.Fatal(err)
	}
	return system, user
}

func checkPrefix(t *testing.T, a, b []byte, systemA, systemB string) {
	t.Helper()
	common := 0
	for common < min(len(a), len(b)) && a[common] == b[common] {
		common++
	}
	t.Logf("user %d / %d bytes, common %d (%.2f%% / %.2f%%), system %d bytes", len(a), len(b), common, 100*float64(common)/float64(len(a)), 100*float64(common)/float64(len(b)), len(systemA))
	// Only the closing ']' of the shorter current epoch can differ.
	end := bytes.Index(a, []byte(`],"older_blocks":`))
	if systemA == "" || systemA != systemB || end < 0 || common != end || common*2 <= max(len(a), len(b)) {
		t.Fatal("early prefix divergence", end)
	}
	if max(len(a), len(b)) >= 13000 {
		t.Fatal("payload budget exceeded")
	}
}

func TestPayloadSize(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "false")
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	// Epoch 11, three slots of lead. Validator 2 targets 181 and validator 7 targets 184.
	sa, a := fixturePayload(t, 178, 2, "attester", true)
	sb, b := fixturePayload(t, 181, 7, "proposer", true)
	sc, c := fixturePayload(t, 179, 2, "attester", true)
	t.Run("cross-node", func(t *testing.T) { checkPrefix(t, a, b, sa, sb) })
	t.Run("same-node", func(t *testing.T) { checkPrefix(t, a, c, sa, sc) })
	t.Run("unavailable-finalized", func(t *testing.T) {
		sa, a := fixturePayload(t, 1861, 2, "attester", false)
		sb, b := fixturePayload(t, 1864, 7, "proposer", false)
		checkPrefix(t, a, b, sa, sb)
	})
	if !bytes.Contains(a, []byte(`"AttestBeforeSign":true`)) || bytes.Contains(a, []byte(`"BlockBeforeSign":true`)) ||
		!bytes.Contains(b, []byte(`"BlockBeforeSign":true`)) || bytes.Contains(b, []byte(`"AttestBeforeSign":true`)) {
		t.Fatal("role mask incorrect")
	}
	fields := []string{"schema_version", "reward_view", "execution_mode", "memory_scope", "network", "action_rules", "finalized_attestation_rewards", "prev_epoch_earnings", "prev_epoch_blocks", "cur_epoch_blocks", "older_blocks", "epoch_earnings", "local_receipts", "self_validator_index", "strategy_level", "decision_history", "available_actions", "data_quality", "self_duties", "target_duty", "current_slot", "target_slot", "request_id", "timing"}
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
	for _, field := range []string{`"earnings":`, `"received_at_unix_nano":`, `"dry_run":false`, `"error":""`, `"causal_profit_attribution"`, `"self_behavior":[]`, fixtureRoot(160), `"recent_slots":`, `"receipt_ms":`, `"receipt_src":`} {
		if bytes.Contains(a, []byte(field)) {
			t.Fatal(field)
		}
	}
}

func TestSharedChainAcrossAgents(t *testing.T) {
	obs, _ := payloadFixture(t, 181)
	raw := bytes.Clone(obs.Recent)
	for _, tc := range []struct{ view, rate string }{
		{"all", "0"}, {"self_only", "0"}, {"all", "1000"}, {"self_only", "1000"},
	} {
		t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", tc.rate)
		var prefix []byte
		for v := 2; v < 16; v++ {
			local := obs
			local.Recent = bytes.ReplaceAll(raw, []byte("126.728591"), []byte(fmt.Sprint(110+v)))
			in, err := compactObservation(local, tc.view, v, nil)
			if err != nil {
				t.Fatal(err)
			}
			in.MaxDelay = 12
			in.TargetDuty = obs.Duties.Opportunities[v%2]
			_, data, err := in.messages()
			if err != nil {
				t.Fatal(err)
			}
			shared, _, found := bytes.Cut(data, []byte(`,"older_blocks":`))
			if !found || (prefix != nil && !bytes.Equal(shared, prefix)) {
				t.Fatal(tc, v)
			}
			prefix = shared
		}
	}
}

func TestEpochSamplesAndPrivacy(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	obs, h := payloadFixture(t, 176)
	all, err := compactObservation(obs, "all", 3, h)
	if err != nil || len(all.EpochEarnings) != 2 || all.PrevEpochEarnings == nil {
		t.Fatal(err, all.EpochEarnings)
	}
	for i, want := range []int64{159, 175, 176} {
		table := []epochTable{all.EpochEarnings[0], *all.PrevEpochEarnings, all.EpochEarnings[1]}[i]
		if table.Epoch != want/16 || table.AsOf != want || len(table.Rows) != 16 || table.Notes != nil {
			t.Fatal(table)
		}
		if row := table.Rows[0]; row[1] != 32000000000+want*1000 || len(row) != len(earningsColumns(nil)) {
			t.Fatal(row)
		}
	}
	if all.EpochEarnings[0].Rows[0][4] != "STH" || all.EpochEarnings[1].Rows[0][4] != "---" || all.EpochEarnings[1].Rows[0][3] != "due" {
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
	if self.PrevEpochEarnings != nil || self.Finalized != nil || !bytes.Contains(self.SelfFinalized, []byte(`"rows":[[3,23142,42977,23142,0,89261]]`)) {
		t.Fatal(string(self.SelfFinalized))
	}
}

func TestEpochWindowAndLocalReceipts(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	for current := int64(176); current < 192; current++ {
		obs, _ := payloadFixture(t, current)
		in, err := compactObservation(obs, "all", 2, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(in.PrevEpochBlocks) != 16 || len(in.CurEpochBlocks) != int(current-175) || len(in.OlderBlocks) != int(191-current) || len(in.LocalReceipts.Rows) != 32 {
			t.Fatal("window partition", current)
		}
		next := current - 31
		for _, group := range [][]modelSlot{in.OlderBlocks, in.PrevEpochBlocks, in.CurEpochBlocks} {
			for _, slot := range group {
				b := slot.Blocks[0]
				r := in.LocalReceipts.Rows[next-current+31]
				parent := fmt.Sprint(next - 1)
				if next == current-31 {
					parent = fixtureRoot(next - 1)[:10]
				}
				if slot.Slot != next || b.ID != fmt.Sprint(next) || b.Parent != parent || r[0] != next || r[1] != b.ID || r[2] != 126.7 || r[3] != "g" {
					t.Fatal(next, slot, r)
				}
				next++
			}
		}
		if bytes.Contains(fixtureJSON(t, in), []byte(`"decision_history"`)) {
			t.Fatal("empty history")
		}
	}
}

func TestPayloadTimingOptions(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1000")
	t.Setenv("AI_EL_MEV_CAP_MS", "2500")
	t.Setenv("AI_ALLOW_MS_DELAY", "true")
	obs, _ := payloadFixture(t, 181)
	for _, view := range []string{"all", "self_only"} {
		in, err := compactObservation(obs, view, 7, nil)
		if err != nil || in.PrevEpochEarnings != nil || len(in.EpochEarnings) != 3 || in.LocalReceipts.Columns[4] != "el_mev" || in.LocalReceipts.Rows[0][4] != "127000" {
			t.Fatal(view, err, in.LocalReceipts)
		}
		if bytes.Contains(fixtureJSON(t, in.PrevEpochBlocks), []byte("el_mev")) || (view == "self_only" && (len(in.EpochEarnings[1].Rows) != 1 || in.Finalized != nil)) {
			t.Fatal(view)
		}
	}
	_, wire := fixturePayload(t, 181, 7, "proposer", true)
	if !bytes.Contains(wire, []byte(`"delayWithMilliSecond":{"max":12000`)) || bytes.Contains(wire, []byte(`"prev_epoch_earnings"`)) {
		t.Fatal("timing rules")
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
 {"slot":31,"blocks":[{"root":%q,"parent_root":%q,"canonical_at_observation":true,"node_receipt":{"source":"block_processing","since_slot_start_ms":1.56},"votes":[]}]}
 ]`, first, fixtureRoot(29), first, second, first, first, second, first, second, second, second, fixtureRoot(31), first)
	obs := observationInput{Network: json.RawMessage(`{}`), Current: &current, Recent: json.RawMessage(raw)}
	in, err := compactObservation(obs, "all", 3, []pastDecision{{UID: "a", Target: 30, State: "applied"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"id":"30"`, `"parent":"30"`, `"id":"30#a"`,
		`[30,"30",126.7,"g"]`, `[31,"31",1.6,"b"]`, `"canon":false`,
		`[29,0,[1,3,9],"30","0:30#a","1:30"]`,
		`[29,1,[1],"30#a",null,null]`, `[29,1,null,"30#a",null,null,"unknown"]`,
		`"votes":null`, `"votes":[]`, `"self_behavior":[[30,"hook_returned","a","","",null,0]]`,
	} {
		if !strings.Contains(string(fixtureJSON(t, in)), want) {
			t.Fatalf("missing %s in %s", want, fixtureJSON(t, in))
		}
	}
	if in.History[0][6] != 1 || in.History[0][8] != 1 {
		t.Fatal(in.History)
	}
	selectors := dutyCatalog(in.KnownRoots, types.AIDuty{})["root_selectors"]
	if !strings.Contains(string(fixtureJSON(t, selectors)), `"observed_slots":[30,31]`) {
		t.Fatal(selectors)
	}
	strategy := types.Strategy{Slots: []types.SlotStrategy{{Actions: map[string]string{"AttestBeforeSign": "modifyAttestHead:30"}}}}
	if checkSelectedRoots(strategy, in, rootBackend{root: first}) != nil || checkSelectedRoots(strategy, in, rootBackend{root: first[:65] + "d"}) == nil {
		t.Fatal("must compare full root")
	}
}

func TestForkOrderAndExternalCollisions(t *testing.T) {
	a, b := fixtureRoot(2), fixtureRoot(3)
	if a > b {
		a, b = b, a
	}
	x := "0xdeadbeef1" + strings.Repeat("a", 55)
	y := "0xdeadbeef2" + strings.Repeat("a", 55)
	slots := []observedSlot{{Slot: 42, Blocks: []observedBlock{
		{Root: strings.ToUpper(b), Parent: x}, {Root: a, Parent: y},
	}}}
	labels := blockIDs(slots)
	if labels.id(a) != "42#a" || labels.id(b) != "42#b" || labels.id(x) != x[:11] || labels.id(y) != y[:11] || forkSuffix(26) != "aa" {
		t.Fatal(labels)
	}
}

package aiselfish

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/ai/compatible"
	"github.com/tsinghua-cel/attacker-service/ai/roundlog"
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
			prop := int64(0)
			if duty <= s {
				prop = 351134 + v
			}
			sync := -2784 * (s%16 + 1)
			rows = append(rows, object{
				"validator_index": v, "epoch": s / 16, "balance_gwei": fmt.Sprint(32000000000 + s*1000 + v),
				"attestation_duty_slot": duty, "attestation_duty_state": state,
				"credited_current_epoch":                     object{"proposer_gwei": fmt.Sprint(prop), "sync_committee_net_gwei": fmt.Sprint(sync)},
				"attestation_estimate":                       object{"net_gwei": "89261", "components": object{"source": flag, "target": flag, "head": flag}},
				"estimated_current_epoch_consensus_net_gwei": fmt.Sprint(prop + sync + 89261),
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

func fixturePayload(t *testing.T, current int64, self int, role, view string, finalized bool) (string, json.RawMessage, json.RawMessage) {
	obs, history := payloadFixture(t, current)
	if len(obs.Recent) <= 180000 {
		t.Fatalf("undersized raw window: %d bytes", len(obs.Recent))
	}
	obs.Recent = bytes.ReplaceAll(obs.Recent, []byte("126.728591"), []byte(fmt.Sprintf("%d.728591", 124+self)))
	obs.Duties.Opportunities[0].Roles = []string{role}
	if !finalized {
		obs.Finalized = json.RawMessage(`{"epoch":112,"available":false,"scope":"attestation rewards only","unavailable_reason":"reward API unavailable, empty, or not finalized"}`)
	}
	in, err := compactObservation(obs, view, self, history)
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
	system, user, merged, err := in.messages()
	if err != nil {
		t.Fatal(err)
	}
	return system, user, merged
}

func TestPayloadSize(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "false")
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	for _, view := range []string{"all", "self_only"} {
		t.Run(view, func(t *testing.T) {
			var baseline string
			wantRewards := 16
			if view == "self_only" {
				wantRewards = 0
			}
			for current := int64(176); current < 192; current++ {
				for self := 2; self < 16; self++ {
					role := "attester"
					if self%2 == 1 {
						role = "proposer"
					}
					system, user, merged := fixturePayload(t, current, self, role, view, true)
					if baseline == "" {
						baseline = system
						if strings.Count(system, `"rewards":`) != wantRewards || strings.Contains(system, `"self_slot_rewards":`) {
							t.Fatal("wrong shared slot rewards")
						}
					}
					if system != baseline {
						t.Fatalf("system changed at slot %d for v%d", current, self)
					}
					t.Logf("%s slot %d v%d %s: system %d bytes, user %d bytes", view, current, self, role, len(system), len(user))
					if len(user) >= 9200 {
						t.Fatal("full reward fixture exceeded its dynamic budget")
					}
					attester := bytes.Contains(user, []byte(`"AttestBeforeSign":true`))
					proposer := bytes.Contains(user, []byte(`"BlockBeforeSign":true`))
					if attester != (role == "attester") || proposer != (role == "proposer") {
						t.Fatal("role mask incorrect")
					}
					for _, field := range []string{`"earnings":`, `"received_at_unix_nano":`, `"dry_run":false`, `"error":""`, `"causal_profit_attribution"`, `"self_behavior":[]`, fixtureRoot(160), `"recent_slots":`, `"receipt_ms":`, `"receipt_src":`} {
						if bytes.Contains(merged, []byte(field)) {
							t.Fatal(field)
						}
					}
				}
				// Finalization can change independently of the epoch and the validator.
				system, user, _ := fixturePayload(t, current, 2, "attester", view, false)
				if system != baseline || len(user) >= 8600 {
					t.Fatalf("unavailable finalized rewards at %d: system changed or user too large (%d)", current, len(user))
				}
			}
		})
	}
}

func TestSplitRoundLog(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "false")
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	path := filepath.Join(t.TempDir(), "rounds.jsonl")
	t.Setenv("AI_ROUND_LOG_FILE", path)
	system, user, merged := fixturePayload(t, 181, 7, "proposer", "all", true)
	if err := roundlog.AppendWithUsage(compatible.Config{}, system, user, merged, "", types.Strategy{}, types.AIStatus{}, "ai-selfish", 7, time.Now(), 0, nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record roundlog.Record
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatal(err)
	}
	var wire modelRequest
	if err := json.Unmarshal(record.Request, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire.Messages) != 2 || wire.Messages[0].Content != system || wire.Messages[1].Content != string(user) {
		t.Fatal("incorrect messages in journal")
	}
	shared, ok := strings.CutPrefix(system, systemPrompt()+sharedContextMarker)
	if !ok {
		t.Fatal("wrong system prompt")
	}
	checkFields := func(data []byte, fields string) {
		t.Helper()
		var values map[string]json.RawMessage
		if err := json.Unmarshal(data, &values); err != nil {
			t.Fatal(err)
		}
		for _, key := range strings.Fields(fields) {
			if _, ok := values[key]; !ok {
				t.Fatalf("missing %s", key)
			}
			delete(values, key)
		}
		if len(values) != 0 {
			t.Fatalf("unexpected fields: %v", values)
		}
	}
	checkFields([]byte(shared), "schema_version reward_view execution_mode memory_scope network action_rules prev_epoch_earnings prev_epoch_blocks")
	checkFields(user, "cur_epoch_blocks older_blocks finalized_attestation_rewards epoch_earnings local_receipts self_validator_index strategy_level decision_history available_actions data_quality self_duties target_duty current_slot target_slot request_id timing")
	if string(record.Input) != shared[:len(shared)-1]+","+string(user[1:]) {
		t.Fatal("journal input must merge both JSON objects exactly")
	}
}

func TestSharedChainAcrossAgents(t *testing.T) {
	obs, _ := payloadFixture(t, 181)
	raw := bytes.Clone(obs.Recent)
	for _, tc := range []struct{ view, rate string }{
		{"all", "0"}, {"self_only", "0"}, {"all", "1000"}, {"self_only", "1000"},
	} {
		t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", tc.rate)
		var baseline string
		for v := 2; v < 16; v++ {
			local := obs
			local.Recent = bytes.ReplaceAll(raw, []byte("126.728591"), []byte(fmt.Sprint(110+v)))
			in, err := compactObservation(local, tc.view, v, nil)
			if err != nil {
				t.Fatal(err)
			}
			in.MaxDelay = 12
			in.TargetDuty = obs.Duties.Opportunities[v%2]
			system, user, _, err := in.messages()
			if err != nil {
				t.Fatal(err)
			}
			if baseline != "" && system != baseline {
				t.Fatal(tc, v)
			}
			baseline = system
			_, shared, ok := strings.Cut(system, sharedContextMarker)
			wantPrevious := tc.view == "all" && tc.rate == "0"
			if !ok || strings.Contains(shared, `"prev_epoch_earnings"`) != wantPrevious || bytes.Contains(user, []byte(`"prev_epoch_earnings"`)) {
				t.Fatal("wrong previous earnings placement", tc, v)
			}
			if tc.view == "self_only" {
				if strings.Contains(shared, `"rows":`) || strings.Contains(shared, `"rewards":`) ||
					bytes.Contains(user, []byte(`"rewards":`)) || bytes.Contains(user, []byte(`"finalized_attestation_rewards"`)) {
					t.Fatal("unexpected reward table", tc, v)
				}
				var dynamic dynamicInput
				if err := json.Unmarshal(user, &dynamic); err != nil {
					t.Fatal(err)
				}
				var want [][]any
				for slot := int64(151); slot <= 181; slot++ {
					var prop, flags, net any
					if slot%16 == int64(v) {
						prop, flags, net = 351134+v, "---", 89261
					} else if slot%16 == int64(v+1) {
						flags, net = "STH", 89261
					}
					want = append(want, []any{slot, prop, flags, net, -2784})
				}
				if got := fixtureJSON(t, dynamic.SelfSlotRewards); !bytes.Equal(got, fixtureJSON(t, want)) {
					t.Fatalf("wrong self_slot_rewards for v%d: %s", v, got)
				}
				var final struct{ Rows [][]any }
				if err := json.Unmarshal(dynamic.SelfFinalized, &final); err != nil {
					t.Fatal(err)
				}
				for _, table := range append(dynamic.EpochEarnings, epochTable{Rows: final.Rows}) {
					if len(table.Rows) != 1 || table.Rows[0][0] != float64(v) {
						t.Fatalf("v%d received wrong reward rows: %v", v, table.Rows)
					}
				}
			}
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
		if got := string(fixtureJSON(t, in.LocalReceipts.Columns)); got != `["slot","id","proposer","ms","src"]` {
			t.Fatal(got)
		}
		next := current - 31
		for _, group := range [][]modelSlot{in.OlderBlocks, in.PrevEpochBlocks, in.CurEpochBlocks} {
			for _, slot := range group {
				missingBaseline := next == current-31 && next%16 != 0
				if (slot.Rewards == nil) != missingBaseline {
					t.Fatal("wrong reward boundary", next, slot.Rewards)
				}
				b := slot.Blocks[0]
				r := in.LocalReceipts.Rows[next-current+31]
				parent := fmt.Sprint(next - 1)
				if next == current-31 || next == 160 {
					parent = fixtureRoot(next - 1)[:10]
				}
				if slot.Slot != next || b.ID != fmt.Sprint(next) || b.Parent != parent || r[0] != next || r[1] != b.ID || r[2] != next%16 || r[3] != 126.7 || r[4] != "g" {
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

func TestEpochRootReferences(t *testing.T) {
	old, prev, fork := fixtureRoot(159), fixtureRoot(161), fixtureRoot(-161)
	// The previous epoch starts with a skipped slot, so its checkpoint
	// may still point back to a block present in older_blocks.
	raw := fmt.Sprintf(`[
		{"slot":159,"blocks":[{"root":%q,"canonical_at_observation":true}]},
		{"slot":161,"blocks":[{"root":%q,"parent_root":%q,"canonical_at_observation":true,
			"votes":[{"head_root":%q,"source":{"epoch":9,"root":%q},"target":{"epoch":10,"root":%q}}]},
			{"root":%q,"canonical_at_observation":false}]},
		{"slot":176,"blocks":[{"parent_root":%q,
			"votes":[{"head_root":%q,"source":{"epoch":9,"root":%q},"target":{"epoch":10,"root":%q}}]}]}
	]`, old, prev, old, old, old, old, fork, prev, fork, old, prev)
	in, err := compactObservation(observationInput{Network: json.RawMessage(`{"slots_per_epoch":16}`), Recent: json.RawMessage(raw)}, "all", 2, nil)
	if err != nil {
		t.Fatal(err)
	}
	short := old[:10]
	b := in.PrevEpochBlocks[0].Blocks[0]
	v := b.Votes[0]
	if b.Parent != short || v[3] != short || v[4] != "9:"+short || v[5] != "10:"+short {
		t.Fatal("unstable previous-epoch reference", b)
	}
	b = in.CurEpochBlocks[0].Blocks[0]
	v = b.Votes[0]
	if b.Parent != "161" || v[3] != "161#a" || v[4] != "9:"+short || v[5] != "10:161" {
		t.Fatal("incorrect current-epoch reference", b)
	}
}

func TestPayloadTimingOptions(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1000")
	t.Setenv("AI_EL_MEV_CAP_MS", "2500")
	t.Setenv("AI_ALLOW_MS_DELAY", "true")
	obs, _ := payloadFixture(t, 181)
	for _, view := range []string{"all", "self_only"} {
		in, err := compactObservation(obs, view, 7, nil)
		if err != nil || in.PrevEpochEarnings != nil || len(in.EpochEarnings) != 3 || string(fixtureJSON(t, in.LocalReceipts.Columns)) != `["slot","id","proposer","ms","src","el_mev"]` {
			t.Fatal(view, err, in.LocalReceipts)
		}
		for _, row := range in.LocalReceipts.Rows {
			var want any = "127000"
			if view == "self_only" && row[2] != int64(7) {
				want = nil
			}
			if row[5] != want {
				t.Fatal(view, row)
			}
		}
		if bytes.Contains(fixtureJSON(t, in.PrevEpochBlocks), []byte("el_mev")) || (view == "self_only" && (len(in.EpochEarnings[1].Rows) != 1 || in.Finalized != nil)) {
			t.Fatal(view)
		}
	}
	system, _, _ := fixturePayload(t, 181, 7, "proposer", "all", true)
	if !strings.Contains(system, `"delayWithMilliSecond":{"max":12000`) || strings.Contains(system, `"prev_epoch_earnings"`) {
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
		`[30,"30",3,126.7,"g"]`, `[31,"31",null,1.6,"b"]`, `"canon":false`,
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
	if labels.id(a) != "42#a" || labels.id(b) != "42#b" || labels.id(x) != x[:10] || labels.id(y) != y[:10] || forkSuffix(26) != "aa" {
		t.Fatal(labels)
	}
}

func TestBlindMEVWireAndRewards(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1000")
	t.Setenv("AI_EL_MEV_CAP_MS", "2500")
	t.Setenv("AI_EL_MEV_THRESHOLD_MS", "400")
	t.Setenv("AI_ALLOW_MS_DELAY", "true")
	obs, history := payloadFixture(t, 191)
	var slots []observedSlot
	if err := json.Unmarshal(obs.Recent, &slots); err != nil {
		t.Fatal(err)
	}
	for i := range slots {
		b := &slots[i].Blocks[0]
		switch i % 16 {
		case 0, 2:
			b.Receipt.MS = float64(1620)
		case 1:
			b.Receipt.MS = float64(120)
		}
		if i%16 == 2 {
			*b.Canonical = false
		}
	}
	obs.Recent = fixtureJSON(t, slots)
	original := fixtureJSON(t, obs)
	for _, tc := range []struct {
		flag, view string
		self       int
	}{{"true", "all", 0}, {"1", "self_only", 0}, {"true", "self_only", 1}} {
		t.Setenv("AI_EL_MEV_BLIND", tc.flag)
		in, err := compactObservation(obs, tc.view, tc.self, history)
		if err != nil {
			t.Fatal(err)
		}
		system, user, _, err := in.messages()
		if err != nil {
			t.Fatal(err)
		}
		cfg := compatible.Config{PromptCacheKey: "ai-selfish-v52-all-rate1000-ms1-thr400-blind"}
		body, err := cfg.RequestBody(system, user)
		if err != nil {
			t.Fatal(err)
		}
		for _, msg := range []string{system, string(user), string(body)} {
			lower := strings.ToLower(msg)
			if strings.Contains(lower, "mev") || strings.Contains(lower, "income depends on timing") {
				t.Fatal("blind request disclosed reward mechanism")
			}
		}
		if in.PrevEpochEarnings != nil || len(in.EpochEarnings) != 2 || len(in.LocalReceipts.Columns) != 5 ||
			!strings.Contains(system, `"epoch_earnings":["v","bal","duty_slot","duty_state","flags","prop","sync","att_prov","est"]`) {
			t.Fatal("unexpected blind schema")
		}
		for _, r := range in.LocalReceipts.Rows {
			if len(r) != 5 {
				t.Fatal(r)
			}
		}
		wantProp := func(id int64) int64 {
			prop := 351134 + id
			if id == 0 {
				prop += 1220000
			}
			return prop
		}
		for _, table := range in.EpochEarnings {
			if tc.view == "self_only" && len(table.Rows) != 1 {
				t.Fatal("peer earnings")
			}
			for _, r := range table.Rows {
				id := r[0].(int64)
				if len(r) != 9 || r[5] != wantProp(id) || r[8] != wantProp(id)-2784*16+89261 || (tc.view == "self_only" && id != int64(tc.self)) {
					t.Fatal(table.Epoch, r)
				}
			}
		}
		for _, blocks := range [][]modelSlot{in.PrevEpochBlocks, in.CurEpochBlocks} {
			if len(blocks) != 16 {
				t.Fatal(len(blocks))
			}
			for _, s := range blocks {
				if tc.view == "self_only" {
					if s.Rewards != nil {
						t.Fatal("shared peer rewards")
					}
					continue
				}
				id := s.Slot % 16
				if s.Rewards == nil || len(s.Rewards.Prop) != 1 || s.Rewards.Prop[0][0] != id || s.Rewards.Prop[0][1] != wantProp(id) {
					t.Fatal(s.Slot, s.Rewards)
				}
			}
		}
		if tc.view == "self_only" {
			count := 0
			for _, r := range in.SelfSlotRewards {
				if r[1] != nil {
					count++
					if r[0].(int64)%16 != int64(tc.self) || r[1] != wantProp(int64(tc.self)) {
						t.Fatal(r)
					}
				}
			}
			if count != 2 {
				t.Fatal(count)
			}
		}
	}
	if !bytes.Equal(original, fixtureJSON(t, obs)) {
		t.Fatal("modified observation")
	}
	t.Setenv("AI_EL_MEV_BLIND", "false")
	in, err := compactObservation(obs, "all", 0, history)
	if err != nil || in.LocalReceipts.Rows[0][5] != "1220000" || in.CurEpochBlocks[0].Rewards.Prop[0][1] != int64(351134) || !strings.Contains(string(in.Network), "el_mev_semantics") {
		t.Fatal("explicit mode changed", err)
	}
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
	baseline := systemPrompt()
	t.Setenv("AI_EL_MEV_BLIND", "true")
	if systemPrompt() != baseline {
		t.Fatal("blind changed disabled mode")
	}
}

package aiselfish

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/types"
)

func TestDutySchedulingAndActionScope(t *testing.T) {
	chain := types.ChainBaseInfo{SecondsPerSlot: 6}
	schedule := types.AISchedule{Opportunities: []types.AIDuty{{Slot: 20, Roles: []string{"attester"}}, {Slot: 24, Roles: []string{"proposer"}}}}
	if _, ok := selectDuty(schedule, 16, 3, nil, chain, time.Unix(96, 0)); ok {
		t.Fatal("scheduled too early")
	}
	duty, ok := selectDuty(schedule, 17, 3, nil, chain, time.Unix(102, 0))
	if !ok || duty.Slot != 20 {
		t.Fatal("missed own duty")
	}
	if _, ok := selectDuty(schedule, 17, 3, map[int64]bool{20: true}, chain, time.Unix(102, 0)); ok {
		t.Fatal("duplicate target")
	}
	in := testInput()
	in.TargetDuty = types.AIDuty{Slot: 40, Roles: []string{"attester"}}
	if _, err := parseStrategy(testResponse(map[string]string{"BlockBeforeSign": "null"}), in); err == nil {
		t.Fatal("accepted unrelated duty hook")
	}
	if _, err := parseStrategy(testResponse(map[string]string{"AttestBeforeSign": "delayWithSecond:1"}), in); err != nil {
		t.Fatal(err)
	}
	cat := dutyCatalog(12, nil, duty)["hooks"].(map[string][]string)
	if _, ok := cat["BlockBeforeSign"]; ok {
		t.Fatal("advertised proposer action to attester-only target")
	}
	raw, _ := json.Marshal(observationInput{ObservedAt: time.Now(), Duties: schedule})
	if err := checkDutyStillKnown(raw, duty, time.Now(), 6); err != nil {
		t.Fatal(err)
	}
	schedule.Opportunities = nil
	raw, _ = json.Marshal(observationInput{ObservedAt: time.Now(), Duties: schedule})
	if err := checkDutyStillKnown(raw, duty, time.Now(), 6); err == nil {
		t.Fatal("accepted disappeared duty")
	}
}

func TestCompactInputKeepsMissingValuesAndSeparatesEarnings(t *testing.T) {
	obs := observationInput{Network: json.RawMessage(`{"reward_rules":{"constants":{"BASE_REWARD_FACTOR":"64","GOSSIP_MAX_SIZE":"100"}}}`), Recent: json.RawMessage(`[{"slot":1,"blocks":[{"node_receipt":null,"sync_aggregate":{"available":true,"signed_positions":1,"total_positions":4}}],"earnings":null,"self_behavior":[]},{"slot":2,"blocks":[{"node_receipt":{"since_slot_start_ms":10}}],"self_behavior":[],"earnings":{"validators":[{"validator_index":3,"epoch":0,"balance_gwei":"32000000000","credited_current_epoch":{"proposer_gwei":"100","sync_committee_net_gwei":"-5"},"attestation_estimate":{"net_gwei":"-20","components":{"source":{"included":false}}},"estimated_current_epoch_consensus_net_gwei":"75","attestation_duty_state":"not_due"}]}}]`)}
	in, err := compactObservation(obs, "all", 3, nil)
	n, r, q := in.Network, in.Recent, in.DataQuality
	if err != nil {
		t.Fatal(err)
	}
	if q.EarningsSlots != 1 || q.ReceiptSlots != 1 || q.PartialSyncBlocks != 1 || len(q.Warnings) != 3 {
		t.Fatalf("wrong coverage %+v", q)
	}
	var network map[string]interface{}
	json.Unmarshal(n, &network)
	constants := network["reward_rules"].(map[string]interface{})["constants"].(map[string]interface{})
	if len(constants) != 1 {
		t.Fatal("unrelated constants retained")
	}
	if strings.Contains(string(r), `"earnings"`) || !strings.Contains(string(r), `"receipt_ms":null`) || !strings.Contains(string(r), `"sync":"1/4"`) {
		t.Fatal(string(r))
	}
	if len(in.EpochEarnings) != 1 || string(fixtureJSON(t, in.EpochEarnings[0].Rows)) != `[[3,"32000000000",null,"nd",null,"100","-5","-20","75"]]` {
		t.Fatal(string(fixtureJSON(t, in.EpochEarnings)))
	}
}

func TestFeedbackDoesNotAttributeDryRunOrInferFailure(t *testing.T) {
	history := []pastDecision{{UID: "a", Target: 20, State: "validated", DryRun: true}, {UID: "b", Target: 24, State: "applied"}}
	raw := json.RawMessage(`[{"slot":21,"self_behavior":[],"blocks":[{"canonical_at_observation":true,"proposer_index":2,"votes":[{"vote_slot":20,"attesting_validator_indices":[3]}]}]}]`)
	var slots []observedSlot
	if err := json.Unmarshal(raw, &slots); err != nil {
		t.Fatal(err)
	}
	feedback := decisionFeedback(history, slots, 3, 21)
	if feedback[0].Feedback["state"] != "not_executed_dry_run" || feedback[0].Feedback["votes"] != 1 {
		t.Fatal("dry-run conflated with execution")
	}
	if feedback[1].Feedback["state"] != "target_not_reached" {
		t.Fatal("future target treated as failed")
	}
	if history[0].Feedback != nil {
		t.Fatal("mutated original decision history")
	}
}

func TestRuntimeLimitIncludesWarmup(t *testing.T) {
	t.Setenv("AI_MAX_RUNTIME_SECONDS", "1")
	t.Setenv("AI_WARMUP_SLOTS", "32")
	t.Setenv("AI_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("AI_MODEL", "test-only")
	common.InitSlotTool(6, 16, time.Now().Unix()-32*6)
	b := &roundBackend{applied: make(chan types.Strategy, 1)}
	started := time.Now()
	new(Instance).Run(context.Background(), types.LibraryParams{Attacker: roundAttacker{b: b, chain: common.GetChainBaseInfo()}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
	if time.Since(started) > 2500*time.Millisecond || b.AIStatus().State != "time_limit_reached" {
		t.Fatalf("runtime bound failed %+v", b.AIStatus())
	}
}

func TestAbsoluteDeadlineSurvivesRestart(t *testing.T) {
	t.Setenv("AI_STOP_AT_UNIX", "1")
	t.Setenv("AI_MAX_RUNTIME_SECONDS", "600")
	common.InitSlotTool(6, 16, time.Now().Unix()-32*6)
	b := &roundBackend{applied: make(chan types.Strategy, 1)}
	for i := 0; i < 2; i++ {
		new(Instance).Run(context.Background(), types.LibraryParams{Attacker: roundAttacker{b: b, chain: common.GetChainBaseInfo()}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
		if b.AIStatus().State != "time_limit_reached" || len(b.applied) > 0 {
			t.Fatal("expired experiment restarted")
		}
	}
}

func TestAdjacentDutyDeadline(t *testing.T) {
	chain := types.ChainBaseInfo{SecondsPerSlot: 6}
	schedule := types.AISchedule{Opportunities: []types.AIDuty{
		{Slot: 23, Roles: []string{"attester"}}, {Slot: 20, Roles: []string{"attester"}}, {Slot: 22, Roles: []string{"proposer"}}, {Slot: 21, Roles: []string{"attester"}},
	}}
	at := dutyDeadline(chain, 21).Add(-2 * time.Second)
	for _, tc := range []struct {
		at        time.Time
		attempted map[int64]bool
		want      int64
	}{
		{at, nil, 21}, {at.Add(time.Nanosecond), nil, 22}, {at, map[int64]bool{21: true, 22: true}, 23},
	} {
		got, ok := selectDuty(schedule, 20, 3, tc.attempted, chain, tc.at)
		if !ok || got.Slot != tc.want {
			t.Fatalf("got %+v want %d", got, tc.want)
		}
	}
}

func TestSelfRewards(t *testing.T) {
	raw := json.RawMessage(`[{"earnings":{"peer_mean":"secret","validators":[{"validator_index":0,"balance_gwei":"12","rank":"secret"},{"validator_index":1,"balance_gwei":"secret"}]}},{"earnings":{"summary":"secret","validators":[]}},{"earnings":null}]`)
	final := json.RawMessage(`{"available":true,"total":"secret","validators":[{"validator_index":"0","net_gwei":"15","rank":"secret"},{"validator_index":"1","net_gwei":"secret"}]}`)
	obs := observationInput{Network: json.RawMessage(`{}`), Recent: raw, Finalized: final}
	in, err := compactObservation(obs, "self_only", 0, nil)
	data := string(fixtureJSON(t, in))
	if err != nil || in.DataQuality.EarningsSlots != 1 || strings.Contains(data, "secret") || !strings.Contains(data, `"rows":[[0,"12"`) || !strings.Contains(data, `"net_gwei":"15"`) {
		t.Fatal(data, err)
	}
	if !strings.Contains(string(raw), "secret") || !strings.Contains(string(final), "secret") {
		t.Fatal("mutated original")
	}
}

func TestHistoryLimit(t *testing.T) {
	for input, want := range map[string]int{"": 64, "0": 64, "1": 1, "256": 256, "257": 64} {
		t.Setenv("AI_HISTORY_LIMIT", input)
		if historyLimit() != want {
			t.Fatal(input)
		}
	}
}

func TestMEVObservation(t *testing.T) {
	network := `{"slots_per_epoch":16,"reward_rules":{"excludes":["execution-layer fees/MEV","costs"],"excluded_or_unavailable":["execution fees/MEV","other"],"execution_fees_gwei":null}}`
	recent := `[
    {"slot":13,"blocks":[{"canonical_at_observation":true,"proposer_index":3,"node_receipt":{"since_slot_start_ms":1.5}}]},
    {"slot":14,"blocks":[
        {"canonical_at_observation":false,"proposer_index":3,"node_receipt":{"since_slot_start_ms":999}},
        {"canonical_at_observation":true,"proposer_index":3,"node_receipt":{"since_slot_start_ms":123.49}}],
        "earnings":{"validators":[{"validator_index":3,"epoch":0,"estimated_current_epoch_consensus_net_gwei":"-10","credited_current_epoch":{"proposer_gwei":"9"}},{"validator_index":4,"epoch":0,"estimated_current_epoch_consensus_net_gwei":"7"}]}},
    {"slot":15,"blocks":[{"canonical_at_observation":true,"proposer_index":"4","node_receipt":{"since_slot_start_ms":9000}}],
        "earnings":{"validators":[{"validator_index":3,"epoch":0,"estimated_current_epoch_consensus_net_gwei":"8","credited_current_epoch":{"proposer_gwei":"9"}},{"validator_index":4,"epoch":0,"estimated_current_epoch_consensus_net_gwei":null}]}},
    {"slot":16,"blocks":[
        {"canonical_at_observation":true,"proposer_index":3,"node_receipt":null},
        {"canonical_at_observation":true,"proposer_index":3,"node_receipt":{"since_slot_start_ms":-0.1}},
        {"canonical_at_observation":true,"proposer_index":3,"node_receipt":{"since_slot_start_ms":"12"}},
        {"canonical_at_observation":false},
        {"proposer_index":3,"node_receipt":{"since_slot_start_ms":12}}],
        "earnings":{"validators":[{"validator_index":3,"epoch":1,"estimated_current_epoch_consensus_net_gwei":"-1"}]}}
    ]`
	obs := observationInput{Network: json.RawMessage(network), Recent: json.RawMessage(recent)}
	for _, rate := range []string{"", "0", "-5", "bad"} {
		t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", rate)
		in, err := compactObservation(obs, "all", 3, nil)
		n, r := in.Network, in.Recent
		if err != nil || strings.Contains(string(fixtureJSON(t, in)), "el_mev") || !strings.Contains(string(fixtureJSON(t, in.EpochEarnings)), `"8"]`) {
			t.Fatal(rate, string(n), string(r), err)
		}
	}
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1000")
	t.Setenv("AI_EL_MEV_CAP_MS", "")
	in, err := compactObservation(obs, "all", 3, nil)
	n, r := in.Network, in.Recent
	if err != nil || string(obs.Recent) != recent || string(obs.Network) != network {
		t.Fatal("changed source", err)
	}
	for _, want := range []string{`"excludes":["costs"]`, `"excluded_or_unavailable":["other"]`, `"el_mev_semantics"`, "no fixed formula is assumed", "el_mev_gwei"} {
		if !strings.Contains(string(n), want) {
			t.Fatal(string(n))
		}
	}
	for _, secret := range []string{"1000", "2500", "rate_gwei", "cap_ms", "execution_fees_gwei"} {
		if strings.Contains(string(n), secret) {
			t.Fatal(string(n))
		}
	}
	var slots []struct {
		Blocks []map[string]interface{}
	}
	if err := json.Unmarshal(r, &slots); err != nil {
		t.Fatal(err)
	}
	for i, values := range [][]interface{}{{"2000"}, {"0", "123000"}, {"2500000"}, {nil, nil, nil, "0", nil}} {
		for j, want := range values {
			if val, ok := slots[i].Blocks[j]["el_mev_gwei"]; !ok || val != want {
				t.Fatal(i, j, val)
			}
		}
	}
	if len(in.EpochEarnings) != 2 || in.EpochEarnings[0].AsOf != 15 || in.EpochEarnings[1].AsOf != 16 {
		t.Fatal(in.EpochEarnings)
	}
	for i, want := range []string{
		`[[3,null,null,"unk",null,"9",null,null,"125000","125008"],[4,null,null,"unk",null,null,null,null,"2500000",null]]`,
		`[[3,null,null,"unk",null,null,null,null,"0","-1"]]`,
	} {
		if got := string(fixtureJSON(t, in.EpochEarnings[i].Rows)); got != want {
			t.Fatal(got)
		}
	}
	self, err := compactObservation(obs, "self_only", 3, nil)
	if err != nil || len(self.EpochEarnings[0].Rows) != 1 || self.EpochEarnings[0].Rows[0][8] != "125000" {
		t.Fatal(self.EpochEarnings, err)
	}
}

func TestMEVCap(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1")
	for value, want := range map[string]string{"99": "2500", "100": "100", "60000": "60000", "60001": "2500", "bad": "2500"} {
		t.Setenv("AI_EL_MEV_CAP_MS", value)
		m := newMEVCredits(16)
		var block observedBlock
		if err := json.Unmarshal([]byte(`{"canonical_at_observation":true,"node_receipt":{"since_slot_start_ms":70000}}`), &block); err != nil {
			t.Fatal(err)
		}
		if got := m.creditBlock(0, block); got != want {
			t.Fatal(value, got)
		}
	}
}

func TestMEVFullWindowAndLargeCredit(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "9223372036854775807")
	t.Setenv("AI_EL_MEV_CAP_MS", "2500")
	obs := observationInput{
		Network: json.RawMessage(`{"slots_per_epoch":16}`),
		Recent: json.RawMessage(`[
 {"slot":14,"earnings":{"validators":[{"validator_index":2,"epoch":0,"estimated_current_epoch_consensus_net_gwei":"-1"}]}},
 {"slot":15,"blocks":[{"proposer_index":2,"canonical_at_observation":true,"node_receipt":{"since_slot_start_ms":2.49}}]},
 {"slot":16,"blocks":[{"proposer_index":2,"canonical_at_observation":true,"node_receipt":{"since_slot_start_ms":100}}]}
 ]`),
	}
	in, err := compactObservation(obs, "all", 2, nil)
	if err != nil || len(in.EpochEarnings) != 1 || in.EpochEarnings[0].AsOf != 14 {
		t.Fatal(err, in.EpochEarnings)
	}
	if got := string(fixtureJSON(t, in.EpochEarnings[0].Rows)); got != `[[2,null,null,"unk",null,null,null,null,"18446744073709551614","18446744073709551613"]]` {
		t.Fatal(got)
	}
}

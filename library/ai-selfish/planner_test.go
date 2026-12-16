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
	n, r, q, err := compactObservation(obs)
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
	var slots []map[string]interface{}
	json.Unmarshal(r, &slots)
	if slots[0]["earnings"] != nil {
		t.Fatal("missing earnings fabricated")
	}
	row := slots[1]["earnings"].(map[string]interface{})["validators"].([]interface{})[0].(map[string]interface{})
	if row["epoch_estimate_gwei"] != "75" || row["provisional_attestation_gwei"] != "-20" || row["attestation_duty_state"] != "not_due" {
		t.Fatalf("misrepresented earnings %+v", row)
	}
}

func TestFeedbackDoesNotAttributeDryRunOrInferFailure(t *testing.T) {
	history := []pastDecision{{UID: "a", Target: 20, State: "validated", DryRun: true}, {UID: "b", Target: 24, State: "applied"}}
	raw := json.RawMessage(`[{"slot":21,"self_behavior":[],"blocks":[{"canonical_at_observation":true,"proposer_index":2,"votes":[{"vote_slot":20,"attesting_validator_indices":[3]}]}]}]`)
	feedback := decisionFeedback(history, raw, 3, 21)
	if feedback[0].Feedback["state"] != "not_executed_dry_run" || feedback[0].Feedback["canonical_vote_inclusions"] != 1 {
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
	if err := restrictRewards(&obs, 0); err != nil {
		t.Fatal(err)
	}
	_, r, q, err := compactObservation(obs)
	if err != nil || q.EarningsSlots != 1 || strings.Contains(string(r)+string(obs.Finalized), "secret") || !strings.Contains(string(r), `"balance_gwei":"12"`) || !strings.Contains(string(obs.Finalized), `"net_gwei":"15"`) {
		t.Fatalf("bad projection: %s %s %v", r, obs.Finalized, err)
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

package aiselfish

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
)

func testInput() decisionInput {
	return decisionInput{
		dynamicInput: dynamicInput{RequestID: "round-1", Self: 3, Current: 31, Target: 40},
		MaxDelay:     12, KnownRoots: map[int64]string{30: "0xab"},
	}
}
func testResponse(actions map[string]string) string {
	s := map[string]interface{}{"uid": "round-1", "slots": []types.SlotStrategy{{Slot: "40", Level: 0, Actions: actions}}, "validator": []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: 40, AttackerEndSlot: 40}}}
	data, _ := json.Marshal(s)
	return string(data)
}
func TestSingleSlotContract(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "")
	good := testResponse(map[string]string{"AttestBeforeSign": "modifyAttestHead:30", "BlockBeforePropose": "delayWithSecond:2"})
	if s, err := parseStrategy(good, testInput()); err != nil || s.Uid != "round-1" || s.Category != "ai-selfish" {
		t.Fatalf("%+v %v", s, err)
	}
	empty := testResponse(map[string]string{})
	if _, err := parseStrategy(empty, testInput()); err != nil {
		t.Fatal(err)
	}
	bad := []string{
		`{}`, `{"uid":"round-1","slots":[],"validator":[]}`, "```json\n" + good + "\n```", good + " trailing",
		strings.Replace(good, "round-1", "wrong", 1), strings.Replace(good, `"40"`, `"41"`, 1),
		strings.Replace(good, `"level":0`, `"level":1`, 1), strings.Replace(good, `"level":0,`, "", 1),
		strings.Replace(good, `"validator_index":3`, `"validator_index":4`, 1), strings.Replace(good, `"attacker_end_slot":40`, `"attacker_end_slot":41`, 1),
		strings.Replace(empty, `"actions":{}`, `"actions":null`, 1), strings.Replace(good, `"uid":`, `"extra":1,"uid":`, 1),
	}
	for _, actions := range []map[string]string{
		{"AttestBeforeSign": "modifyAttestHead:32"}, {"AttestBeforeSign": "modifyAttestHead:29"},
		{"AttestBeforeSign": "delayWithMilliSecond:500"}, {"AttestBeforeSign": "delayWithSecond:13"},
		{"AttestBeforeSign": "delayWithSecond:-1"}, {"AttestBeforeSign": "delayWithSecond"},
		{"AttestBeforeSign": "return"}, {"BlockBeforeSign": "rePackAttestation"}, {"BlockBeforeSign": "addAttestToPool"},
		{"AttestBeforeSign": "null#exit"}, {"AttestBeforeSign": "null:0"},
	} {
		bad = append(bad, testResponse(actions))
	}
	for _, response := range bad {
		if _, err := parseStrategy(response, testInput()); err == nil {
			t.Errorf("accepted %s", response)
		}
	}
}

func TestMillisecondHooksAndExecutor(t *testing.T) {
	t.Setenv("AI_ALLOW_MS_DELAY", "true")
	in := testInput()
	catalog := actionCatalog(in.MaxDelay)
	limits := catalog["delayWithMilliSecond"].(map[string]interface{})
	if limits["min"] != 0 || limits["max"] != int64(12000) || limits["parameter"] != "N: integer milliseconds, relative wait at hook; waits across hooks accumulate" {
		t.Fatal(limits)
	}
	actions := map[string]string{}
	for _, role := range []string{"attester", "proposer"} {
		in.TargetDuty.Roles = []string{role}
		hooks := dutyCatalog(nil, in.TargetDuty)["hooks"].(map[string]bool)
		for hook := range hooks {
			available := catalog["hooks"].(map[string][]string)[hook]
			if strings.HasPrefix(hook, "Attest") != (role == "attester") || slices.Contains(available, "delayWithMilliSecond") != slices.Contains(available, "delayWithSecond") {
				t.Fatal(role, hook, available)
			}
			if hook == "BlockGetNewParentRoot" {
				continue
			}
			actions[hook] = "delayWithMilliSecond:1"
			for _, param := range []string{"0", "750", "12000"} {
				if _, err := parseStrategy(testResponse(map[string]string{hook: "delayWithMilliSecond:" + param}), in); err != nil {
					t.Fatal(hook, err)
				}
			}
		}
	}
	if len(actions) != 7 {
		t.Fatal(actions)
	}
	for _, hook := range []string{"BlockGetNewParentRoot", "AttestBeforeSign", "BlockAfterSign"} {
		if _, err := parseStrategy(testResponse(map[string]string{hook: "delayWithMilliSecond:1"}), in); err == nil {
			t.Fatal(hook)
		}
	}
	for _, suffix := range []string{"", ":", ":-1", ":-0", ":+1", ":01", ": 1", ":1 ", ":1:2", ":1.0", ":1e3", ":12001", ":9223372036854775808"} {
		if _, err := parseStrategy(testResponse(map[string]string{"BlockBeforeSign": "delayWithMilliSecond" + suffix}), in); err == nil {
			t.Fatal(suffix)
		}
	}
	in.TargetDuty.Roles = []string{"attester", "proposer"}
	strategy, err := parseStrategy(testResponse(actions), in)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := slotstrategy.ParseToInternalSlotStrategy(nil, strategy.Slots)
	if err != nil {
		t.Fatal(err)
	}
	for hook := range actions {
		start := time.Now()
		response := parsed[0].Actions[hook].RunAction(nil, in.Target, "")
		if response.Cmd != types.CMD_NULL || time.Since(start) < time.Millisecond {
			t.Fatal(hook, response)
		}
	}
	for _, val := range []string{"false", "", "invalid"} {
		t.Setenv("AI_ALLOW_MS_DELAY", val)
		if _, err := parseStrategy(testResponse(actions), in); err == nil || actionCatalog(12)["delayWithMilliSecond"] != nil {
			t.Fatal("leaked opt-in", val)
		}
	}
}

func TestAttestWaitOptIn(t *testing.T) {
	t.Setenv("AI_ALLOW_ATTEST_GET_DATA", "false")
	t.Setenv("AI_ATTESTER_MODE", "auto")
	t.Setenv("AI_EL_MEV_BLIND", "true")
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "100")
	in := testInput()
	in.TargetDuty.Roles = []string{"attester"}
	parse := func(action string) error {
		_, err := parseStrategy(testResponse(map[string]string{"AttestBeforeGetData": action}), in)
		return err
	}
	if parse("waitForBlockMS:0") == nil || actionCatalog(12)["waitForBlockMS"] != nil || strings.Contains(systemPrompt(), "waitForBlockMS") {
		t.Fatal("wait exposed by default")
	}
	t.Setenv("AI_ALLOW_ATTEST_GET_DATA", "true")
	if !slices.Equal(allowedHooks(true)["AttestBeforeGetData"], []string{"null", "waitForBlockMS"}) {
		t.Fatal("unexpected wait actions")
	}
	system, user, _, err := in.messages()
	wire := strings.ToLower(system + string(user))
	if err != nil || strings.Contains(wire, "mev") || strings.Contains(wire, "income depends on timing") || !strings.Contains(system, "waitForBlockMS:N") || !strings.Contains(system, `"max":3500`) {
		t.Fatal("invalid blind prompt", err)
	}
	for _, action := range []string{"null", "waitForBlockMS:0", "waitForBlockMS:3500"} {
		if err := parse(action); err != nil {
			t.Fatal(action, err)
		}
	}
	for _, action := range []string{"return", "delayWithSecond:1", "waitForBlockMS", "waitForBlockMS:-1", "waitForBlockMS:01", "waitForBlockMS:1:2", "waitForBlockMS:3501"} {
		if parse(action) == nil {
			t.Fatal(action)
		}
	}
	for _, roles := range [][]string{nil, {"proposer"}} {
		in.TargetDuty.Roles = roles
		if parse("waitForBlockMS:1") == nil {
			t.Fatal("accepted wait without attester duty")
		}
	}
}

func TestDefaultDutyModes(t *testing.T) {
	t.Setenv("AI_ALLOW_ATTEST_GET_DATA", "true")
	chain := types.ChainBaseInfo{SecondsPerSlot: 6}
	both := types.AIDuty{Slot: 40, Roles: []string{"attester", "proposer"}}
	for _, tc := range []struct{ proposer, attester, active string }{
		{"auto", "default", "proposer"}, {"default", "auto", "attester"}, {"default", "default", ""},
	} {
		t.Setenv("AI_PROPOSER_MODE", tc.proposer)
		t.Setenv("AI_ATTESTER_MODE", tc.attester)
		in := testInput()
		in.TargetDuty = both
		hooks := dutyCatalog(nil, both)["hooks"].(map[string]bool)
		for hook, role := range map[string]string{"BlockBeforeSign": "proposer", "AttestBeforeSign": "attester", "AttestBeforeGetData": "attester"} {
			_, err := parseStrategy(testResponse(map[string]string{hook: "null"}), in)
			if hooks[hook] != (role == tc.active) || (err == nil) != hooks[hook] {
				t.Fatal(tc, hook, hooks, err)
			}
		}
		for _, duty := range []types.AIDuty{both, {Slot: 40, Roles: []string{"attester"}}, {Slot: 40, Roles: []string{"proposer"}}} {
			schedule := types.AISchedule{Opportunities: []types.AIDuty{duty}}
			got, ok := selectDuty(schedule, 37, 3, nil, chain, time.Unix(222, 0))
			if ok != slices.Contains(duty.Roles, tc.active) || (ok && !slices.Equal(got.Roles, []string{tc.active})) {
				t.Fatal(tc, duty, got, ok)
			}
		}
	}
}

func TestMinEarningsSamples(t *testing.T) {
	if got := minEarningsSamples(32); got != 28 {
		t.Fatalf("32 -> %d, want 28", got)
	}
	if got := minEarningsSamples(4); got != 4 {
		t.Fatalf("4 -> %d, want 4", got)
	}
	if got := minEarningsSamples(0); got != 0 {
		t.Fatalf("0 -> %d, want 0", got)
	}
}

func TestAttestWaitLimitScalesWithSlotDuration(t *testing.T) {
	if got := maxAttestWaitForSlot(6); got != 3500 {
		t.Fatalf("expected 3500ms for 6s slot, got %d", got)
	}
	if got := maxAttestWaitForSlot(12); got != 7500 {
		t.Fatalf("expected 7500ms for 12s slot, got %d", got)
	}
	t.Setenv("AI_ALLOW_ATTEST_GET_DATA", "true")
	t.Setenv("AI_ATTESTER_MODE", "auto")
	input := decisionInput{
		dynamicInput:    dynamicInput{RequestID: "req-12s", Self: 2, Current: 100, Target: 103, TargetDuty: types.AIDuty{Slot: 103, Roles: []string{"attester"}}},
		MaxDelay:        24,
		MaxAttestWaitMS: maxAttestWaitForSlot(12),
	}
	system, _, _, err := input.messages()
	if err != nil || !strings.Contains(system, "（0..7500）") || !strings.Contains(system, `"max":7500`) {
		t.Fatalf("expected 7500ms wait bound in 12s system prompt, err=%v", err)
	}
	okJSON := `{"uid":"req-12s","slots":[{"slot":"103","level":0,"actions":{"AttestBeforeGetData":"waitForBlockMS:7500"}}],"validator":[{"validator_index":2,"attacker_start_slot":103,"attacker_end_slot":103}]}`
	if _, err := parseStrategy(okJSON, input); err != nil {
		t.Fatalf("expected waitForBlockMS:7500 to pass, got %v", err)
	}
	badJSON := `{"uid":"req-12s","slots":[{"slot":"103","level":0,"actions":{"AttestBeforeGetData":"waitForBlockMS:7501"}}],"validator":[{"validator_index":2,"attacker_start_slot":103,"attacker_end_slot":103}]}`
	if _, err := parseStrategy(badJSON, input); err == nil {
		t.Fatalf("expected waitForBlockMS:7501 to be rejected")
	}
}

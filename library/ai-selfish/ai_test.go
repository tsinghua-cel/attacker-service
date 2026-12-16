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

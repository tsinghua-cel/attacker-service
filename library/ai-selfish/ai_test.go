package aiselfish

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tsinghua-cel/attacker-service/types"
)

func testInput() decisionInput {
	return decisionInput{RequestID: "round-1", Self: 3, Current: 31, Target: 40, Level: 0, MaxDelay: 12, KnownRoots: map[int64]string{30: "0xab"}}
}
func testResponse(actions map[string]string) string {
	s := map[string]interface{}{"uid": "round-1", "slots": []types.SlotStrategy{{Slot: "40", Level: 0, Actions: actions}}, "validator": []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: 40, AttackerEndSlot: 40}}}
	data, _ := json.Marshal(s)
	return string(data)
}
func TestSingleSlotContract(t *testing.T) {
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

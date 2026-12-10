package apis

import (
	"strings"
	"testing"

	ethpb "github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
)

type observedBackend struct {
	Backend
	rules  []*slotstrategy.InternalSlotStrategy
	events []types.AIBehavior
}

func (b *observedBackend) GetInternalSlotStrategy() []*slotstrategy.InternalSlotStrategy {
	return b.rules
}
func (*observedBackend) SetCurSlot(int64) {}
func (*observedBackend) GetSlotRoot(int64) (string, error) {
	return "0x" + strings.Repeat("ab", 32), nil
}
func (b *observedBackend) RecordAIBehavior(e types.AIBehavior) { b.events = append(b.events, e) }
func TestAttestationMutationReachesRPCAndRecordsActualHook(t *testing.T) {
	for _, name := range []string{"modifyAttestHead", "modifyAttestSource", "modifyAttestTarget"} {
		t.Run(name, func(t *testing.T) {
			b := &observedBackend{}
			rules, err := slotstrategy.ParseToInternalSlotStrategy(b, []types.SlotStrategy{{Slot: "40", Actions: map[string]string{"AttestBeforeSign": name + ":30"}}})
			if err != nil {
				t.Fatal(err)
			}
			rules[0].UID = "decision-1"
			b.rules = rules
			original := &ethpb.AttestationData{Slot: 40, BeaconBlockRoot: make([]byte, 32), Source: &ethpb.Checkpoint{Epoch: 1, Root: make([]byte, 32)}, Target: &ethpb.Checkpoint{Epoch: 2, Root: make([]byte, 32)}}
			encoded, err := common.AttestationDataToBase64(original)
			if err != nil {
				t.Fatal(err)
			}
			result := NewAttestAPI(b).BeforeSign(40, "", encoded)
			changed, err := common.Base64ToAttestationData(result.Result)
			if err != nil {
				t.Fatal(err)
			}
			root := changed.BeaconBlockRoot
			if name == "modifyAttestSource" {
				root = changed.Source.Root
			}
			if name == "modifyAttestTarget" {
				root = changed.Target.Root
			}
			if result.Cmd != types.CMD_UPDATE_STATE || len(root) != 32 || root[0] != 0xab || changed.Source.Epoch != 1 || changed.Target.Epoch != 2 {
				t.Fatal("mutation not delivered or checkpoint epoch changed")
			}
			if len(b.events) != 2 || b.events[0].Kind != "hook_started" || b.events[1].Kind != "hook_returned" || b.events[1].UID != "decision-1" {
				t.Fatal("missing actual execution telemetry")
			}
		})
	}
}
func TestParentRootWireEncoding(t *testing.T) {
	b := &observedBackend{}
	rules, err := slotstrategy.ParseToInternalSlotStrategy(b, []types.SlotStrategy{{Slot: "40", Actions: map[string]string{"BlockGetNewParentRoot": "modifyParentRoot:30"}}})
	if err != nil {
		t.Fatal(err)
	}
	b.rules = rules
	if got := NewBlockAPI(b).GetNewParentRoot(40, "", strings.Repeat("00", 32)); got.Result != strings.Repeat("ab", 32) {
		t.Fatalf("wrong Prysm wire root: %v", got.Result)
	}
}

package server

import (
	"github.com/tsinghua-cel/attacker-service/types"
	"testing"
)

func TestSelfishReplacesActionsAndValidatorScope(t *testing.T) {
	incoming := types.Strategy{Uid: "new", Category: "ai-selfish", Slots: []types.SlotStrategy{{Slot: "40", Actions: map[string]string{}}}, Validators: []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: 40, AttackerEndSlot: 40}}}
	old := &types.Strategy{Category: "ai-selfish", Slots: []types.SlotStrategy{{Slot: "0"}, {Slot: "40", Level: 100, Actions: map[string]string{"AttestBeforeSign": "delayWithSecond:2"}}, {Slot: "41", Actions: map[string]string{}}}, Validators: []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: 0, AttackerEndSlot: 1000}}}
	next, err := mergeSelfish(old, incoming, 3, 3, 32)
	if err != nil || len(next.Slots) != 2 || len(next.Slots[1].Actions) != 0 {
		t.Fatalf("clear failed: %+v %v", next, err)
	}
	if next.GetValidatorRole(3, 40) != types.AttackerRole || next.GetValidatorRole(3, 41) != types.AttackerRole || next.GetValidatorRole(4, 40) != types.NormalRole || next.GetValidatorRole(3, 39) != types.NormalRole {
		t.Fatal("validator scope leaked")
	}
	if len(old.Slots[1].Actions) != 1 {
		t.Fatal("modified old snapshot")
	}
	if _, err := mergeSelfish(old, incoming, 3, 3, 40); err == nil {
		t.Fatal("expired target accepted")
	}
	if _, err := mergeSelfish(old, incoming, 3, 4, 32); err == nil {
		t.Fatal("multiple validators accepted")
	}
	incoming.Validators[0].ValidatorIndex = 4
	if _, err := mergeSelfish(old, incoming, 3, 3, 32); err == nil {
		t.Fatal("other validator accepted")
	}
}

func TestSelfishKeepsCurrentAndDelayedHooks(t *testing.T) {
	incoming := types.Strategy{Uid: "next", Category: "ai-selfish", Slots: []types.SlotStrategy{{Slot: "41", Actions: map[string]string{}}}, Validators: []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: 41, AttackerEndSlot: 41}}}
	old := &types.Strategy{Category: "ai-selfish", Slots: []types.SlotStrategy{{Slot: "31", Actions: map[string]string{"AttestAfterSign": "storeSignedAttest"}}, {Slot: "32", Actions: map[string]string{"AttestBeforePropose": "return"}}}}
	next, err := mergeSelfish(old, incoming, 3, 3, 32)
	if err != nil || len(next.Slots) != 3 || next.GetValidatorRole(3, 32) != types.AttackerRole || next.GetValidatorRole(3, 31) != types.AttackerRole {
		t.Fatalf("in-flight rules removed: %+v %v", next, err)
	}
}

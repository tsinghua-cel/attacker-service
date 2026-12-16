package server

import (
	"strconv"
	"testing"

	"github.com/tsinghua-cel/attacker-service/server/apis"
	"github.com/tsinghua-cel/attacker-service/types"
)

type behaviorLog struct {
	observationCollector
	events []types.AIBehavior
}

func (b *behaviorLog) RecordBehavior(e types.AIBehavior) { b.events = append(b.events, e) }

func TestBackgroundWindowAndReplacement(t *testing.T) {
	log := new(behaviorLog)
	s := &Server{observer: log, minMaliciousIdx: 3, maxMaliciousIdx: 3, hotdata: map[string]interface{}{}}
	for i, hook := range []string{"BlockBeforeBroadCast", "AttestBeforeBroadCast"} {
		start := 256 + i*128 + 96
		strategy := types.Strategy{Uid: hook, Category: "background", Validators: []types.ValidatorStrategy{{ValidatorIndex: 3, AttackerStartSlot: start, AttackerEndSlot: start + 63}}}
		for slot := start; slot <= start+63; slot++ {
			strategy.Slots = append(strategy.Slots, types.SlotStrategy{Slot: strconv.Itoa(slot), Actions: map[string]string{hook: "delayWithMilliSecond:2"}})
		}
		log.events = nil
		if err := s.installStrategy(strategy); err != nil {
			t.Fatal(err)
		}
		if len(s.GetInternalSlotStrategy()) != 64 || s.GetValidatorRole(start, 3) != types.AttackerRole || s.GetValidatorRole(start+64, 3) != types.NormalRole || s.GetValidatorRole(start, 4) != types.NormalRole || s.GetValidatorRole(start-128, 3) != types.NormalRole {
			t.Fatal("wrong replacement scope")
		}
		if len(log.events) != 64 || log.events[63].Kind != "strategy_installed" || log.events[63].Slot != int64(start+63) {
			t.Fatal("missing installs")
		}
		if i == 0 {
			apis.NewBlockAPI(s).BeforeBroadCast(uint64(start))
		} else {
			apis.NewAttestAPI(s).BeforeBroadCast(uint64(start + 63))
		}
		if len(log.events) != 66 || log.events[64].Kind != "hook_started" || log.events[65].Kind != "hook_returned" || log.events[65].UID != hook || log.events[65].Hook != hook || log.events[65].Action != "delayWithMilliSecond:2" || log.events[65].DurationMS < 2 {
			t.Fatalf("unexpected hooks %+v", log.events[64:])
		}
		apis.NewBlockAPI(s).BeforeBroadCast(uint64(start + 64))
		if log.events[66].Kind != "broadcast_hook_default" || log.events[66].UID != "" {
			t.Fatal("unexpected action outside window")
		}
		bad := cloneStrategy(&strategy)
		bad.Validators[0].AttackerStartSlot++
		if s.installStrategy(*bad) == nil {
			t.Fatal("out of scope slot accepted")
		}
		bad.Validators[0].ValidatorIndex = 4
		if s.installStrategy(*bad) == nil {
			t.Fatal("wrong validator accepted")
		}
	}
}

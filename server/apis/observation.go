package apis

import (
	"github.com/tsinghua-cel/attacker-service/plugins"
	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
	"time"
)

func runObservedAction(b Backend, rule *slotstrategy.InternalSlotStrategy, hook string, action slotstrategy.ActionIns, slot int64, pubkey string, args ...interface{}) plugins.PluginResponse {
	started := time.Now().UTC()
	recorder, ok := b.(types.AIBehaviorBackend)
	event := types.AIBehavior{Slot: slot, UID: rule.UID, At: started, Kind: "hook_started", Hook: hook, Action: action.Name(), Level: rule.Level, Outcome: "entered executor; outcome unknown"}
	if ok {
		recorder.RecordAIBehavior(event)
	}
	result := action.RunAction(b, slot, pubkey, args...)
	if ok {
		event.At = time.Now().UTC()
		event.Kind = "hook_returned"
		event.Command = &result.Cmd
		event.DurationMS = time.Since(started).Milliseconds()
		event.Outcome = "executor returned; chain acceptance/inclusion unknown"
		recorder.RecordAIBehavior(event)
	}
	return result
}

// A default rule has no executor action. Record the actual broadcast callback
// so an installed empty action map alone is never treated as execution proof.
func observeDefaultBroadcast(b Backend, uid, hook string, slot uint64) {
	if recorder, ok := b.(types.AIBehaviorBackend); ok {
		recorder.RecordAIBehavior(types.AIBehavior{Slot: int64(slot), UID: uid, At: time.Now().UTC(), Kind: "broadcast_hook_default", Hook: hook, Action: "null", Outcome: "broadcast callback reached without action; inclusion unknown"})
	}
}

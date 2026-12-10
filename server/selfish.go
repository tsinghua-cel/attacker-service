package server

import (
	"errors"
	"strconv"
	"time"

	"github.com/tsinghua-cel/attacker-service/types"
)

// A selfish decision is a complete replacement for one slot, including {}.
// Keep recent decisions for delayed callbacks and their exact validator scopes.
func mergeSelfish(previous *types.Strategy, incoming types.Strategy, index, maxIndex int, now int64) (*types.Strategy, error) {
	if index != maxIndex || len(incoming.Slots) != 1 || len(incoming.Validators) != 1 || incoming.Uid == "" {
		return nil, errors.New("ai-selfish requires one node, one validator and one target slot")
	}
	rule, v := incoming.Slots[0], incoming.Validators[0]
	target, err := strconv.ParseInt(rule.Slot, 10, 64)
	if err != nil || target <= now || rule.Slot != strconv.FormatInt(target, 10) || rule.Actions == nil || v.ValidatorIndex != index || int64(v.AttackerStartSlot) != target || int64(v.AttackerEndSlot) != target {
		return nil, errors.New("invalid or expired selfish slot/validator scope")
	}
	next := &types.Strategy{Uid: incoming.Uid, Category: "ai-selfish"}
	if previous != nil && previous.Category == "ai-selfish" {
		for _, old := range previous.Slots {
			slot, err := strconv.ParseInt(old.Slot, 10, 64)
			if err == nil && slot >= now-31 && slot != target {
				next.Slots = append(next.Slots, old)
				next.Validators = append(next.Validators, types.ValidatorStrategy{ValidatorIndex: index, AttackerStartSlot: int(slot), AttackerEndSlot: int(slot)})
			}
		}
	}
	next.Slots = append(next.Slots, rule)
	next.Validators = append(next.Validators, v)
	return next, nil
}
func (s *Server) RecordAIBehavior(event types.AIBehavior) {
	if s.observer != nil {
		s.observer.RecordBehavior(event)
	}
}
func (s *Server) recordInstalled(strategy types.Strategy) {
	if s.observer == nil {
		return
	}
	for _, rule := range strategy.Slots {
		slot, err := strconv.ParseInt(rule.Slot, 10, 64)
		if err != nil {
			continue
		}
		s.RecordAIBehavior(types.AIBehavior{Slot: slot, UID: strategy.Uid, At: time.Now().UTC(), Kind: "strategy_installed", Level: rule.Level, Actions: rule.Actions, Outcome: "planned; execution and chain acceptance not confirmed"})
	}
}

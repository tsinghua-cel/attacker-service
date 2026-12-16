package aiselfish

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"
	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/ai/compatible"
	"github.com/tsinghua-cel/attacker-service/ai/roundlog"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/types"
)

type Instance struct{}

func (*Instance) Name() string { return "ai-selfish" }
func (*Instance) Description() string {
	return "Round-based AI strategy with an independent rational self-interest policy prompt."
}

func slotSetting(name string) int64 {
	n, err := strconv.ParseInt(os.Getenv(name), 10, 64)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func historyLimit() int {
	if n, err := strconv.Atoi(os.Getenv("AI_HISTORY_LIMIT")); err == nil && n >= 1 && n <= 256 {
		return n
	}
	return 64
}

func (*Instance) Run(ctx context.Context, p types.LibraryParams, _ types.FeedBacker) {
	backend := p.Attacker.GetBackend()
	telemetry, ok := backend.(types.AIObservationBackend)
	if !ok {
		log.Error("AI observation backend unavailable")
		return
	}
	startObserve, endTarget := slotSetting("AI_START_OBSERVE_SLOT"), slotSetting("AI_END_TARGET_SLOT")
	limit := historyLimit()
	view := os.Getenv("AI_REWARD_VIEW")
	if view == "" {
		view = "all"
	}
	if view != "all" && view != "self_only" {
		telemetry.SetAIStatus(types.AIStatus{State: "error", Error: "AI_REWARD_VIEW must be all or self_only"})
		return
	}
	runtimeLimit := 0
	if n, e := strconv.Atoi(os.Getenv("AI_MAX_RUNTIME_SECONDS")); e == nil && n > 0 {
		runtimeLimit = n
		if runtimeLimit > 7200 {
			runtimeLimit = 7200
		}
	}
	if runtimeLimit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(runtimeLimit)*time.Second)
		defer cancel()
	}
	bounded := runtimeLimit > 0
	if stopAt, e := strconv.ParseInt(os.Getenv("AI_STOP_AT_UNIX"), 10, 64); e == nil && stopAt > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, time.Unix(stopAt, 0))
		defer cancel()
		bounded = true
	}
	minHistory := 32
	if n, e := strconv.Atoi(os.Getenv("AI_MIN_HISTORY_SLOTS")); e == nil && n >= 0 && n <= 32 {
		minHistory = n
	}
	chain := p.Attacker.GetChainBaseInfo()
	if p.MinValidatorIndex != p.MaxValidatorIndex || chain.SecondsPerSlot <= 0 || chain.SlotsPerEpoch <= 0 {
		telemetry.SetAIStatus(types.AIStatus{State: "error", Error: "ai-selfish requires one validator and valid chain timing"})
		return
	}
	roundSlots := int64(1)
	if n, e := strconv.ParseInt(os.Getenv("AI_SELFISH_ROUND_SLOTS"), 10, 64); e == nil && n > 0 && n <= int64(chain.SlotsPerEpoch) {
		roundSlots = n
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	roundLimit := 0
	if n, e := strconv.Atoi(os.Getenv("AI_MAX_ROUNDS")); e == nil && n > 0 && n <= 10000 {
		roundLimit = n
	}
	dryRun, _ := strconv.ParseBool(os.Getenv("AI_DRY_RUN"))
	warmupSlots := 0
	if n, e := strconv.Atoi(os.Getenv("AI_WARMUP_SLOTS")); e == nil && n > 0 && n <= 256 {
		warmupSlots = n
	}
	warmupUntil := time.Now().Add(time.Duration(warmupSlots) * time.Duration(chain.SecondsPerSlot) * time.Second)
	completedRounds := 0
	attempted := int64(-1)
	lastUID := ""
	targets := map[int64]bool{}
	history := []pastDecision{}
	for {
		select {
		case <-ctx.Done():
			if bounded && ctx.Err() == context.DeadlineExceeded {
				telemetry.SetAIStatus(types.AIStatus{State: "time_limit_reached", CompletedRounds: completedRounds, RoundLimit: roundLimit, DryRun: dryRun, LastAppliedUID: lastUID})
			}
			return
		case <-ticker.C:
		}
		cfg := compatible.FromEnv()
		status := types.AIStatus{Model: cfg.Model, LastAppliedUID: lastUID, DryRun: dryRun, RoundLimit: roundLimit, CompletedRounds: completedRounds}
		if err := cfg.Validate(); err != nil {
			status.State = "waiting_for_configuration"
			status.Error = err.Error()
			telemetry.SetAIStatus(status)
			continue
		}
		if time.Now().Before(warmupUntil) {
			status.State = "warming_up"
			telemetry.SetAIStatus(status)
			continue
		}
		now := common.CurrentSlot()
		if endTarget > 0 && now >= endTarget {
			status.State = "completed"
			telemetry.SetAIStatus(status)
			return
		}
		round := now / roundSlots
		if attempted == round && endTarget == 0 {
			continue
		}
		raw := telemetry.AIObservation()
		var obs observationInput
		if json.Unmarshal(raw, &obs) != nil || obs.Current == nil || len(obs.Recent) == 0 || string(obs.Recent) == "null" || len(obs.Network) == 0 || time.Since(obs.ObservedAt) > time.Duration(2*chain.SecondsPerSlot)*time.Second || obs.ObservedAt.After(time.Now().Add(time.Second)) || *obs.Current > now {
			status.State = "waiting_for_observation"
			telemetry.SetAIStatus(status)
			continue
		}
		if *obs.Current < startObserve {
			status.State = "waiting_for_window"
			telemetry.SetAIStatus(status)
			continue
		}
		// Default lead accommodates the configured provider timeout, including
		// a partial current slot. Calls remain sequential; missed slots aren't replayed.
		seconds := int64(chain.SecondsPerSlot)
		lead := int64((cfg.Timeout+time.Duration(seconds)*time.Second-1)/(time.Duration(seconds)*time.Second)) + 1
		if n, e := strconv.ParseInt(os.Getenv("AI_TARGET_LEAD_SLOTS"), 10, 64); e == nil && n >= 1 && n <= 256 {
			lead = n
		}
		duty, ready := selectDuty(obs.Duties, now, lead, targets, chain, time.Now())
		if !ready || (endTarget > 0 && duty.Slot > endTarget) {
			if endTarget > 0 && now+lead > endTarget {
				status.State = "completed"
				telemetry.SetAIStatus(status)
				return
			}
			status.State = "waiting_for_duty"
			telemetry.SetAIStatus(status)
			continue
		}
		if attempted == round {
			continue
		}
		if view == "self_only" {
			if err := restrictRewards(&obs, p.MinValidatorIndex); err != nil {
				status.State = "waiting_for_observation"
				telemetry.SetAIStatus(status)
				continue
			}
		}
		compactNetwork, compactRecent, quality, compactErr := compactObservation(obs)
		if compactErr != nil {
			status.State = "waiting_for_observation"
			telemetry.SetAIStatus(status)
			continue
		}
		if quality.WindowSlots < minHistory || quality.EarningsSlots < minHistory {
			status.State = "waiting_for_history"
			status.Error = fmt.Sprintf("earnings samples %d/%d", quality.EarningsSlots, minHistory)
			telemetry.SetAIStatus(status)
			continue
		}
		start := duty.Slot
		end := start
		deadline := dutyDeadline(chain, start)
		attempted = round
		status.RoundStartSlot = start
		status.RoundEndSlot = end
		status.State = "generating"
		telemetry.SetAIStatus(status)
		level := 0
		if n, e := strconv.Atoi(os.Getenv("AI_STRATEGY_LEVEL")); e == nil && n >= 0 && n <= 100 {
			level = n
		}
		roots := map[int64]string{}
		var recent []struct {
			Slot   int64 `json:"slot"`
			Blocks []struct {
				Root      string `json:"root"`
				Canonical bool   `json:"canonical_at_observation"`
			} `json:"blocks"`
		}
		if json.Unmarshal(obs.Recent, &recent) != nil || len(recent) == 0 {
			continue
		}
		for _, entry := range recent {
			for _, block := range entry.Blocks {
				if block.Canonical && entry.Slot <= *obs.Current {
					roots[entry.Slot] = block.Root
				}
			}
		}
		input := decisionInput{RequestID: uuid.NewString(), Self: p.MinValidatorIndex, Current: *obs.Current, Target: start, Level: level, Network: compactNetwork, Recent: compactRecent, KnownRoots: roots, MaxDelay: 2 * seconds}
		input.SchemaVersion = "3.0"
		input.TargetDuty = duty
		input.SelfDuties = obs.Duties
		input.DataQuality = quality
		input.ExecutionMode = "apply"
		if dryRun {
			input.ExecutionMode = "dry_run"
		}
		input.History = decisionFeedback(history, obs.Recent, p.MinValidatorIndex, *obs.Current)
		input.RewardView = view
		input.MemoryScope = fmt.Sprintf("current service process; last %d decisions; chain observations are not causal profit attribution", limit)
		input.Finalized = obs.Finalized
		input.Timing = map[string]interface{}{"observed_at": obs.ObservedAt, "request_at": time.Now().UTC(), "wall_clock_slot": now, "observation_age_ms": time.Since(obs.ObservedAt).Milliseconds(), "target_start_at": time.Unix(chain.GenesisTime+start*seconds, 0).UTC(), "request_deadline": deadline, "provider_timeout_seconds": cfg.Timeout.Seconds()}
		input.Available = dutyCatalog(input.MaxDelay, roots, duty)
		data, err := json.Marshal(input)
		if err != nil {
			status.State = "error"
			status.Error = "input serialization failed"
			telemetry.SetAIStatus(status)
			continue
		}
		targets[start] = true
		for slot := range targets {
			if slot < now-32 {
				delete(targets, slot)
			}
		}
		callCtx, cancel := context.WithDeadline(ctx, deadline)
		callStarted := time.Now()
		system := systemPrompt()
		if view == "self_only" {
			system += "\n- reward_view=self_only：本轮仅提供自身收益。"
		}
		content, err := cfg.Complete(callCtx, system, data)
		elapsed := time.Since(callStarted).Milliseconds()
		cancel()
		var strategy types.Strategy
		if err == nil {
			strategy, err = parseStrategy(content, input)
		}
		if err == nil {
			err = checkSelectedRoots(strategy, input, backend)
		}
		if err == nil {
			err = checkDutyStillKnown(telemetry.AIObservation(), duty, time.Now(), chain.SecondsPerSlot)
		}
		if err == nil && (!time.Now().Before(deadline) || common.CurrentSlot() >= start) {
			err = fmt.Errorf("response missed target slot")
		}
		if err == nil && !dryRun {
			err = p.Attacker.UpdateStrategy(strategy)
		}
		if err != nil {
			status.State = "error"
			status.Error = err.Error()
			log.WithError(err).Warn("AI round rejected")
		} else if dryRun {
			status.State = "validated"
			log.WithFields(log.Fields{"target_slot": start, "uid": strategy.Uid}).Info("AI strategy validated in dry run")
		} else {
			status.State = "applied"
			lastUID = strategy.Uid
			status.LastAppliedUID = lastUID
			log.WithFields(log.Fields{"start_slot": start, "end_slot": end, "uid": lastUID}).Info("AI strategy applied")
		}
		actions := map[string]string{}
		if len(strategy.Slots) > 0 {
			actions = strategy.Slots[0].Actions
		}
		history = append(history, pastDecision{UID: input.RequestID, Target: start, Roles: duty.Roles, Actions: actions, State: status.State, Error: status.Error, DryRun: dryRun})
		if len(history) > limit {
			history = history[len(history)-limit:]
		}
		completedRounds++
		status.CompletedRounds = completedRounds
		telemetry.SetAIStatus(status)
		if err := roundlog.Append(cfg, system, data, content, strategy, status, "ai-selfish", p.MinValidatorIndex, callStarted, elapsed); err != nil {
			log.WithError(err).Error("could not append AI round log")
		}
		if dir := os.Getenv("AI_DATA_DIR"); dir != "" {
			audit := map[string]interface{}{"input": json.RawMessage(data), "response": content, "strategy": strategy, "status": status, "elapsed_ms": elapsed, "request_config": map[string]interface{}{"model": cfg.Model, "token_limit_field": cfg.TokenLimitField, "max_tokens": cfg.MaxTokens, "reasoning_effort": cfg.ReasoningEffort}}
			encoded, _ := json.MarshalIndent(audit, "", "  ")
			// Fixed-size round ring bounds disk growth; latest observation is stored separately.
			path := filepath.Join(dir, fmt.Sprintf("ai-selfish-round-%03d.json", round%256))
			if err := os.WriteFile(path+".tmp", encoded, 0600); err == nil {
				err = os.Rename(path+".tmp", path)
				if err != nil {
					log.Warn("could not persist AI round")
				}
			} else {
				log.Warn("could not persist AI round")
			}
		}
		if roundLimit > 0 && completedRounds >= roundLimit {
			status.State = "completed"
			telemetry.SetAIStatus(status)
			return
		}
	}
}

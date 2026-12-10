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

func (*Instance) Run(ctx context.Context, p types.LibraryParams, _ types.FeedBacker) {
	backend := p.Attacker.GetBackend()
	telemetry, ok := backend.(types.AIObservationBackend)
	if !ok {
		log.Error("AI observation backend unavailable")
		return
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
	for {
		select {
		case <-ctx.Done():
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
		round := now / roundSlots
		if attempted == round {
			continue
		}
		raw := telemetry.AIObservation()
		var obs struct {
			ObservedAt time.Time       `json:"observed_at"`
			Current    *int64          `json:"current_slot"`
			Network    json.RawMessage `json:"network"`
			Recent     json.RawMessage `json:"recent_slots"`
		}
		if json.Unmarshal(raw, &obs) != nil || obs.Current == nil || len(obs.Recent) == 0 || string(obs.Recent) == "null" || len(obs.Network) == 0 || time.Since(obs.ObservedAt) > time.Duration(2*chain.SecondsPerSlot)*time.Second || obs.ObservedAt.After(time.Now().Add(time.Second)) || *obs.Current > now {
			status.State = "waiting_for_observation"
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
		start := now + lead
		end := start
		// A response must arrive before the target window, otherwise it is discarded.
		deadline := time.Unix(chain.GenesisTime+start*int64(chain.SecondsPerSlot), 0).Add(-250 * time.Millisecond)
		if time.Until(deadline) < time.Second {
			continue
		}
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
		input := decisionInput{RequestID: uuid.NewString(), Self: p.MinValidatorIndex, Current: *obs.Current, Target: start, Level: level, Network: obs.Network, Recent: obs.Recent, KnownRoots: roots, MaxDelay: 2 * seconds}
		input.Available = actionCatalog(input.MaxDelay, roots)
		data, err := json.Marshal(input)
		if err != nil {
			status.State = "error"
			status.Error = "input serialization failed"
			telemetry.SetAIStatus(status)
			continue
		}
		callCtx, cancel := context.WithDeadline(ctx, deadline)
		callStarted := time.Now()
		system := systemPrompt()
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
		if err == nil && common.CurrentSlot() >= start {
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

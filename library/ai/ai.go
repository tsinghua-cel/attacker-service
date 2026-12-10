package aiattack

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/ai/compatible"
	"github.com/tsinghua-cel/attacker-service/ai/roundlog"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/types"
)

type Instance struct{}

func (*Instance) Name() string { return "ai" }
func (*Instance) Description() string {
	return "Per-node AI strategies with structured observations and provider-neutral HTTP."
}

func (*Instance) Run(ctx context.Context, p types.LibraryParams, _ types.FeedBacker) {
	backend := p.Attacker.GetBackend()
	telemetry, ok := backend.(types.AIObservationBackend)
	if !ok {
		log.Error("AI observation backend unavailable")
		return
	}
	chain := p.Attacker.GetChainBaseInfo()
	roundSlots := int64(chain.SlotsPerEpoch)
	if n, e := strconv.ParseInt(os.Getenv("AI_ROUND_SLOTS"), 10, 64); e == nil && n > 0 && n <= int64(chain.SlotsPerEpoch) {
		roundSlots = n
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	attempted := int64(-1)
	lastUID := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		cfg := compatible.FromEnv()
		status := types.AIStatus{Model: cfg.Model, LastAppliedUID: lastUID}
		if err := cfg.Validate(); err != nil {
			status.State = "waiting_for_configuration"
			status.Error = err.Error()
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
			ObservedAt  time.Time `json:"observed_at"`
			HeadSlot    *int64    `json:"head_slot"`
			LatestBlock struct {
				Receipt      *json.RawMessage `json:"node_receipt"`
				Attestations *json.RawMessage `json:"attestations"`
			} `json:"latest_block"`
			Earnings *json.RawMessage `json:"earnings"`
		}
		if json.Unmarshal(raw, &obs) != nil || obs.HeadSlot == nil || obs.LatestBlock.Receipt == nil || obs.LatestBlock.Attestations == nil || obs.Earnings == nil || time.Since(obs.ObservedAt) > time.Duration(2*chain.SecondsPerSlot)*time.Second || now-*obs.HeadSlot > int64(chain.SlotsPerEpoch) {
			status.State = "waiting_for_observation"
			telemetry.SetAIStatus(status)
			continue
		}
		start := (round + 1) * roundSlots
		end := start + roundSlots - 1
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
		input := map[string]interface{}{"schema_version": "1.0", "observation": json.RawMessage(raw), "target_window": map[string]int64{"start_slot": start, "end_slot": end}, "controlled_validator_index": p.MinValidatorIndex, "previous_strategy": backend.GetStrategy()}
		data, err := json.Marshal(input)
		if err != nil {
			status.State = "error"
			status.Error = "input serialization failed"
			telemetry.SetAIStatus(status)
			continue
		}
		callCtx, cancel := context.WithDeadline(ctx, deadline)
		callStarted := time.Now()
		content, err := cfg.Complete(callCtx, prompt, data)
		elapsed := time.Since(callStarted).Milliseconds()
		cancel()
		var strategy types.Strategy
		if err == nil {
			strategy, err = parseStrategy(content, start, end, int64(chain.SecondsPerSlot))
		}
		if err == nil && common.CurrentSlot() >= start {
			err = fmt.Errorf("response missed target window")
		}
		if err == nil {
			err = p.Attacker.UpdateStrategy(strategy)
		}
		if err != nil {
			status.State = "error"
			status.Error = err.Error()
			log.WithError(err).Warn("AI round rejected")
		} else {
			status.State = "applied"
			lastUID = strategy.Uid
			status.LastAppliedUID = lastUID
			log.WithFields(log.Fields{"start_slot": start, "end_slot": end, "uid": lastUID}).Info("AI strategy applied")
		}
		telemetry.SetAIStatus(status)
		if err := roundlog.Append(cfg, prompt, data, content, strategy, status, "ai", p.MinValidatorIndex, callStarted, elapsed); err != nil {
			log.WithError(err).Error("could not append AI round log")
		}
		if dir := os.Getenv("AI_DATA_DIR"); dir != "" {
			audit := map[string]interface{}{"input": json.RawMessage(data), "response": content, "strategy": strategy, "status": status}
			encoded, _ := json.MarshalIndent(audit, "", "  ")
			// Fixed-size round ring bounds disk growth; latest observation is stored separately.
			path := filepath.Join(dir, fmt.Sprintf("round-%03d.json", round%256))
			if err := os.WriteFile(path+".tmp", encoded, 0600); err == nil {
				err = os.Rename(path+".tmp", path)
				if err != nil {
					log.Warn("could not persist AI round")
				}
			} else {
				log.Warn("could not persist AI round")
			}
		}
	}
}

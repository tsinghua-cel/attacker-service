// Package roundlog persists completed model calls as append-only JSON Lines.
package roundlog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tsinghua-cel/attacker-service/ai/compatible"
	"github.com/tsinghua-cel/attacker-service/types"
)

var appendMu sync.Mutex

type Record struct {
	SchemaVersion  int               `json:"schema_version"`
	AgentID        string            `json:"agent_id"`
	ValidatorIndex int               `json:"validator_index"`
	StrategyName   string            `json:"strategy_name"`
	StartedAt      time.Time         `json:"started_at"`
	FinishedAt     time.Time         `json:"finished_at"`
	ElapsedMS      int64             `json:"elapsed_ms"`
	Request        json.RawMessage   `json:"request"`
	Input          json.RawMessage   `json:"input"`
	Output         string            `json:"output"`
	Strategy       types.Strategy    `json:"strategy"`
	Status         types.AIStatus    `json:"status"`
	Usage          *compatible.Usage `json:"usage,omitempty"`
}

// Append saves one complete round. Each service must own its file. No keys,
// Authorization headers or provider error bodies are persisted.
func Append(cfg compatible.Config, system string, input json.RawMessage, output string, strategy types.Strategy, status types.AIStatus, name string, validator int, started time.Time, elapsed int64) error {
	return AppendWithUsage(cfg, system, input, input, output, strategy, status, name, validator, started, elapsed, nil)
}

// AppendWithUsage records provider usage even if strategy validation failed.
// user is the exact wire message. input is the full structured decision input.
func AppendWithUsage(cfg compatible.Config, system string, user, input json.RawMessage, output string, strategy types.Strategy, status types.AIStatus, name string, validator int, started time.Time, elapsed int64, usage *compatible.Usage) error {
	path := os.Getenv("AI_ROUND_LOG_FILE")
	if path == "" {
		if dir := os.Getenv("AI_DATA_DIR"); dir != "" {
			path = filepath.Join(dir, "agent-rounds.jsonl")
		} else {
			return nil
		}
	}
	request, err := cfg.RequestBody(system, user)
	if err != nil {
		return err
	}
	agent := os.Getenv("AI_NODE_ID")
	if agent == "" {
		agent = fmt.Sprintf("validator-%d", validator)
	}
	record := Record{
		SchemaVersion: 1, AgentID: agent, ValidatorIndex: validator, StrategyName: name,
		StartedAt: started.UTC(), FinishedAt: time.Now().UTC(), ElapsedMS: elapsed,
		Request: request, Input: input, Output: output, Strategy: strategy, Status: status, Usage: usage,
	}
	return appendRecord(path, record)
}

func appendRecord(path string, record Record) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	appendMu.Lock()
	defer appendMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

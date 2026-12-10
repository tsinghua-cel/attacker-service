package types

import (
	"encoding/json"
	"time"
)

// BlockReceipt is timestamped by the beacon process, never by the polling service.
type BlockReceipt struct {
	Slot               uint64 `json:"slot"`
	BlockRoot          string `json:"block_root"`
	ReceivedAtUnixNano int64  `json:"received_at_unix_nano,string"`
	Source             string `json:"source"`
}

type AIStatus struct {
	DryRun          bool   `json:"dry_run,omitempty"`
	CompletedRounds int    `json:"completed_rounds,omitempty"`
	RoundLimit      int    `json:"round_limit,omitempty"`
	State           string `json:"state"`
	UpdatedAt       string `json:"updated_at"`
	Model           string `json:"model,omitempty"`
	RoundStartSlot  int64  `json:"round_start_slot"`
	RoundEndSlot    int64  `json:"round_end_slot"`
	LastAppliedUID  string `json:"last_applied_uid,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Optional interface keeps existing strategy backends compatible.
type AIObservationBackend interface {
	AIObservation() json.RawMessage
	AIStatus() AIStatus
	SetAIStatus(AIStatus)
	RecordBlockReceipt(BlockReceipt) error
}

// AIBehavior distinguishes installed plans from actual hook returns. A hook
// return is not evidence of propagation, inclusion or chain acceptance.
type AIBehavior struct {
	Slot       int64             `json:"slot"`
	UID        string            `json:"strategy_uid"`
	At         time.Time         `json:"at"`
	Kind       string            `json:"kind"`
	Hook       string            `json:"hook,omitempty"`
	Action     string            `json:"action,omitempty"`
	Level      int               `json:"level"`
	Actions    map[string]string `json:"actions"`
	Command    *AttackerCommand  `json:"command,omitempty"`
	DurationMS int64             `json:"duration_ms,omitempty"`
	Outcome    string            `json:"outcome"`
}
type AIBehaviorBackend interface{ RecordAIBehavior(AIBehavior) }

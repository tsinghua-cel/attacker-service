package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/observation"
	"github.com/tsinghua-cel/attacker-service/types"
)

type observationCollector interface {
	Collect(context.Context) json.RawMessage
	Snapshot() json.RawMessage
	Record(types.BlockReceipt) error
	RecordBehavior(types.AIBehavior)
}

func (s *Server) startObservations() {
	if os.Getenv("AI_NODE_ID") == "" {
		return
	}
	s.observer = observation.New(s.config.BeaconRpc, os.Getenv("AI_NODE_ID"), s.minMaliciousIdx, common.GetChainBaseInfo())
	go func() {
		interval := time.Duration(common.GetChainBaseInfo().SecondsPerSlot) * time.Second
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			data := s.observer.Collect(ctx)
			cancel()
			if dir := os.Getenv("AI_DATA_DIR"); dir != "" {
				if err := os.MkdirAll(dir, 0700); err == nil {
					path := filepath.Join(dir, "observation.json")
					if err = os.WriteFile(path+".tmp", data, 0600); err == nil {
						err = os.Rename(path+".tmp", path)
					}
					if err != nil {
						log.Warn("cannot persist AI observation")
					}
				}
			}
			<-ticker.C
		}
	}()
}
func (s *Server) RecordBlockReceipt(r types.BlockReceipt) error {
	if s.observer == nil {
		return errors.New("observation collector disabled")
	}
	return s.observer.Record(r)
}
func (s *Server) AIObservation() json.RawMessage {
	if s.observer == nil {
		return json.RawMessage(`{"state":"disabled"}`)
	}
	data := s.observer.Snapshot()
	if len(data) == 0 {
		return json.RawMessage(`{"state":"collecting"}`)
	}
	return data
}
func (s *Server) AIStatus() types.AIStatus { s.aiMu.RLock(); defer s.aiMu.RUnlock(); return s.aiStatus }
func (s *Server) SetAIStatus(status types.AIStatus) {
	status.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	s.aiMu.Lock()
	s.aiStatus = status
	s.aiMu.Unlock()
}

func (s *Server) RecordAttestationEvent(ev types.AttestationEvent) error {
	if ev.RequestedWaitMS > 0 || ev.UID != "" {
		cmd := types.CMD_CONTINUE
		s.RecordAIBehavior(types.AIBehavior{
			Slot: int64(ev.Slot), UID: ev.UID, At: time.Unix(0, ev.SelectedAtUnixNano).UTC(),
			Kind: "hook_returned", Hook: string(types.AttestBeforeGetData),
			Action:     fmt.Sprintf("waitForBlockMS:%d", ev.RequestedWaitMS),
			DurationMS: ev.ActualWaitMS, Command: &cmd, Outcome: ev.WakeReason,
		})
	}
	return observation.AppendAttestationEvent(os.Getenv("AI_DATA_DIR"), ev)
}

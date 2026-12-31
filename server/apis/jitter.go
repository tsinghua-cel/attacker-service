package apis

import (
	crand "crypto/rand"
	"fmt"
	"math/big"
	"os"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/types"
)

const (
	envBroadcastJitterMinMS = "BROADCAST_JITTER_MIN_MS"
	envBroadcastJitterMaxMS = "BROADCAST_JITTER_MAX_MS"
)

var sleepBroadcastJitter = time.Sleep

func broadcastJitterBoundsMS() (int, int) {
	minRaw := strings.TrimSpace(os.Getenv(envBroadcastJitterMinMS))
	maxRaw := strings.TrimSpace(os.Getenv(envBroadcastJitterMaxMS))
	if minRaw == "" && maxRaw == "" {
		return 0, 0
	}
	minMS, err1 := strconv.Atoi(minRaw)
	maxMS, err2 := strconv.Atoi(maxRaw)
	if err1 != nil || err2 != nil || minMS < 0 || maxMS <= 0 || maxMS < minMS {
		return 0, 0
	}
	return minMS, maxMS
}

func sampleBroadcastJitterMS(minMS, maxMS int) int {
	if maxMS <= 0 || minMS < 0 || maxMS < minMS {
		return 0
	}
	if maxMS == minMS {
		return minMS
	}
	span := int64(maxMS - minMS + 1)
	n, err := crand.Int(crand.Reader, big.NewInt(span))
	if err != nil {
		return minMS
	}
	return minMS + int(n.Int64())
}

// applyBroadcastJitter injects an optional uniform random delay in [minMS, maxMS]
// directly before broadcasting a block or attestation, independent of strategies.
func applyBroadcastJitter(b Backend, uid, hook string, slot uint64) int {
	minMS, maxMS := broadcastJitterBoundsMS()
	delayMS := sampleBroadcastJitterMS(minMS, maxMS)
	if delayMS <= 0 {
		return 0
	}
	sleepBroadcastJitter(time.Duration(delayMS) * time.Millisecond)
	log.WithFields(log.Fields{
		"hook":      hook,
		"slot":      slot,
		"jitter_ms": delayMS,
	}).Info("applied broadcast jitter")
	if recorder, ok := b.(types.AIBehaviorBackend); ok {
		recorder.RecordAIBehavior(types.AIBehavior{
			Slot:       int64(slot),
			UID:        uid,
			At:         time.Now().UTC(),
			Kind:       "broadcast_jitter",
			Hook:       hook,
			Action:     fmt.Sprintf("jitter:%dms", delayMS),
			DurationMS: int64(delayMS),
			Outcome:    "random broadcast delay applied before gossip broadcast",
		})
	}
	return delayMS
}

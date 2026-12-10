package aiselfish

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/types"
)

type roundBackend struct {
	types.ServiceBackend
	mu      sync.Mutex
	status  types.AIStatus
	applied chan types.Strategy
}

func (b *roundBackend) AIObservation() json.RawMessage {
	d, _ := json.Marshal(map[string]interface{}{"current_slot": common.CurrentSlot(), "observed_at": time.Now().UTC(), "network": map[string]int{"seconds_per_slot": 6, "slots_per_epoch": 16}, "recent_slots": []map[string]interface{}{{"slot": common.CurrentSlot(), "blocks": []interface{}{}, "earnings": nil}}})
	return d
}
func (b *roundBackend) AIStatus() types.AIStatus                  { b.mu.Lock(); defer b.mu.Unlock(); return b.status }
func (b *roundBackend) SetAIStatus(s types.AIStatus)              { b.mu.Lock(); b.status = s; b.mu.Unlock() }
func (*roundBackend) RecordBlockReceipt(types.BlockReceipt) error { return nil }
func (*roundBackend) GetStrategy() *types.Strategy                { return &types.Strategy{} }
func (b *roundBackend) UpdateStrategy(s types.Strategy) error     { b.applied <- s; return nil }

type roundAttacker struct {
	types.AttackerInc
	b     *roundBackend
	chain types.ChainBaseInfo
}

func (a roundAttacker) GetBackend() types.ServiceBackend      { return a.b }
func (a roundAttacker) GetChainBaseInfo() types.ChainBaseInfo { return a.chain }
func (a roundAttacker) UpdateStrategy(s types.Strategy) error { return a.b.UpdateStrategy(s) }
func TestSelfishAIRoundsUseOwnPromptAndContinue(t *testing.T) {
	windows := make(chan int64, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		var input decisionInput
		if len(request.Messages) != 2 || json.Unmarshal([]byte(request.Messages[1].Content), &input) != nil {
			t.Error("invalid input")
			return
		}
		if request.Messages[0].Content != systemPrompt() {
			t.Error("independent policy and protocol were not sent to the model")
		}
		if input.Self != 3 || input.Current < 32 || input.Target <= input.Current || input.Available == nil || len(input.Recent) == 0 {
			t.Error("wrong single-slot input")
		}
		windows <- input.Target
		response := map[string]interface{}{"uid": input.RequestID, "slots": []types.SlotStrategy{{Slot: strconv.FormatInt(input.Target, 10), Level: input.Level, Actions: map[string]string{}}}, "validator": []types.ValidatorStrategy{{ValidatorIndex: input.Self, AttackerStartSlot: int(input.Target), AttackerEndSlot: int(input.Target)}}}
		content, _ := json.Marshal(response)
		json.NewEncoder(w).Encode(map[string]interface{}{"choices": []interface{}{map[string]interface{}{"message": map[string]string{"content": string(content)}, "finish_reason": "stop"}}})
	}))
	defer srv.Close()
	t.Setenv("AI_BASE_URL", srv.URL+"/v1")
	t.Setenv("AI_MODEL", "mock-test-only")
	t.Setenv("AI_API_KEY", "")
	t.Setenv("AI_TOKEN", "")
	t.Setenv("AI_SELFISH_ROUND_SLOTS", "1")
	t.Setenv("AI_ROUND_SLOTS", "16") // legacy AI cadence must not suppress selfish rounds
	t.Setenv("AI_TARGET_LEAD_SLOTS", "2")
	t.Setenv("AI_DATA_DIR", t.TempDir())
	chain := types.ChainBaseInfo{SecondsPerSlot: 6, SlotsPerEpoch: 16, GenesisTime: time.Now().Unix() - 32*6}
	common.InitSlotTool(6, 16, chain.GenesisTime)
	b := &roundBackend{applied: make(chan types.Strategy, 2)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		new(Instance).Run(ctx, types.LibraryParams{Attacker: roundAttacker{b: b, chain: chain}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
	}()
	previousWindow := int64(0)
	previousUID := ""
	for round := 0; round < 2; round++ {
		select {
		case s := <-b.applied:
			if s.Category != "ai-selfish" || s.Uid == "" || s.Uid == previousUID {
				t.Fatal("each round needs a distinct selfish strategy")
			}
			window := <-windows
			if window <= previousWindow {
				t.Fatal("next round did not advance its target window")
			}
			previousWindow, previousUID = window, s.Uid
		case <-time.After(20 * time.Second):
			t.Fatalf("round %d not applied: %+v", round, b.AIStatus())
		}
	}
	cancel()
	<-done
}

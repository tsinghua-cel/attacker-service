package aiattack

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	d, _ := json.Marshal(map[string]interface{}{"head_slot": 32, "observed_at": time.Now().UTC(), "latest_block": map[string]interface{}{"attestations": []interface{}{}, "node_receipt": map[string]string{"source": "gossip"}}, "earnings": map[string]string{"balance_gwei": "32000000000"}})
	return d
}
func (b *roundBackend) AIStatus() types.AIStatus                          { b.mu.Lock(); defer b.mu.Unlock(); return b.status }
func (b *roundBackend) SetAIStatus(s types.AIStatus)                      { b.mu.Lock(); b.status = s; b.mu.Unlock() }
func (*roundBackend) RecordAttestationEvent(types.AttestationEvent) error { return nil }
func (*roundBackend) RecordBlockReceipt(types.BlockReceipt) error         { return nil }
func (*roundBackend) GetStrategy() *types.Strategy                        { return &types.Strategy{} }
func (b *roundBackend) UpdateStrategy(s types.Strategy) error             { b.applied <- s; return nil }

type roundAttacker struct {
	types.AttackerInc
	b     *roundBackend
	chain types.ChainBaseInfo
}

func (a roundAttacker) GetBackend() types.ServiceBackend      { return a.b }
func (a roundAttacker) GetChainBaseInfo() types.ChainBaseInfo { return a.chain }
func (a roundAttacker) UpdateStrategy(s types.Strategy) error { return a.b.UpdateStrategy(s) }
func TestAIRoundUsesStructuredObservationAndApplies(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		var input struct {
			Observation map[string]interface{}
			Target      map[string]int64 `json:"target_window"`
		}
		if len(request.Messages) != 2 || json.Unmarshal([]byte(request.Messages[1].Content), &input) != nil {
			t.Error("invalid input")
			return
		}
		if input.Observation["earnings"] == nil || input.Observation["latest_block"] == nil || input.Target["start_slot"] != 48 {
			t.Error("missing observations or wrong window")
		}
		w.Write([]byte(`{"choices":[{"message":{"content":"{\"slots\":[]}"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()
	t.Setenv("AI_BASE_URL", srv.URL+"/v1")
	t.Setenv("AI_MODEL", "mock-test-only")
	t.Setenv("AI_API_KEY", "")
	t.Setenv("AI_TOKEN", "")
	t.Setenv("AI_ROUND_SLOTS", "16")
	t.Setenv("AI_DATA_DIR", t.TempDir())
	chain := types.ChainBaseInfo{SecondsPerSlot: 6, SlotsPerEpoch: 16, GenesisTime: time.Now().Unix() - 32*6}
	common.InitSlotTool(6, 16, chain.GenesisTime)
	b := &roundBackend{applied: make(chan types.Strategy, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		new(Instance).Run(ctx, types.LibraryParams{Attacker: roundAttacker{b: b, chain: chain}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
	}()
	select {
	case s := <-b.applied:
		if s.Category != "ai" || s.Uid == "" {
			t.Fatal("not an AI strategy")
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no strategy applied: %+v", b.AIStatus())
	}
	cancel()
	<-done
}

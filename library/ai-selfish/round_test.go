package aiselfish

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/ai/roundlog"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/types"
)

type roundBackend struct {
	types.ServiceBackend
	mu      sync.Mutex
	status  types.AIStatus
	applied chan types.Strategy
	recent  json.RawMessage
}

func (b *roundBackend) AIObservation() json.RawMessage {
	duties := types.AISchedule{Opportunities: []types.AIDuty{}}
	for n := int64(1); n <= 16; n++ {
		duties.Opportunities = append(duties.Opportunities, types.AIDuty{Slot: common.CurrentSlot() + n, Roles: []string{"attester", "proposer"}})
	}
	recent := b.recent
	if recent == nil {
		recent, _ = json.Marshal([]map[string]interface{}{{"slot": common.CurrentSlot(), "blocks": []interface{}{}, "earnings": nil}})
	}
	d, _ := json.Marshal(map[string]interface{}{"self_duties": duties, "current_slot": common.CurrentSlot(), "observed_at": time.Now().UTC(), "network": map[string]int{"seconds_per_slot": 6, "slots_per_epoch": 16}, "recent_slots": recent})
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

type modelRequest struct {
	Messages []struct{ Role, Content string }
}

func (r modelRequest) decode() (decisionInput, error) {
	var in decisionInput
	if len(r.Messages) != 2 || r.Messages[0].Role != "system" || r.Messages[1].Role != "user" {
		return in, fmt.Errorf("expected system and user messages")
	}
	prompt, shared, ok := strings.Cut(r.Messages[0].Content, sharedContextMarker)
	if !ok || !strings.HasPrefix(prompt, systemPrompt()) {
		return in, fmt.Errorf("missing policy, protocol or shared context")
	}
	if err := json.Unmarshal([]byte(shared), &in.sharedContext); err != nil {
		return in, err
	}
	err := json.Unmarshal([]byte(r.Messages[1].Content), &in.dynamicInput)
	return in, err
}

func TestSelfishAIRoundsUseOwnPromptAndContinue(t *testing.T) {
	t.Setenv("AI_MIN_HISTORY_SLOTS", "0")
	t.Setenv("AI_MAX_RUNTIME_SECONDS", "0")
	t.Setenv("AI_WARMUP_SLOTS", "0")
	t.Setenv("AI_MAX_ROUNDS", "0")
	t.Setenv("AI_DRY_RUN", "false")
	windows := make(chan int64, 4)
	var roundCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request modelRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		input, err := request.decode()
		if err != nil {
			t.Error(err)
			return
		}
		if input.SchemaVersion != "5.2" || input.RewardView != "all" || input.ActionRules == nil || input.Network == nil {
			t.Error("independent policy and protocol were not sent to the model")
		}
		if input.Self != 3 || input.Current < 32 || input.Target <= input.Current || input.Available == nil || len(input.CurEpochBlocks) == 0 {
			t.Error("wrong single-slot input")
		}
		if input.TargetDuty.Slot != input.Target || len(input.TargetDuty.Roles) == 0 || input.Timing == nil {
			t.Error("missing duty/timing context")
		}
		if roundCalls.Add(1) > 1 && len(input.History) == 0 {
			t.Error("previous decision not supplied")
		}
		windows <- input.Target
		response := map[string]interface{}{"uid": input.RequestID, "slots": []types.SlotStrategy{{Slot: strconv.FormatInt(input.Target, 10), Level: input.Level, Actions: map[string]string{}}}, "validator": []types.ValidatorStrategy{{ValidatorIndex: input.Self, AttackerStartSlot: int(input.Target), AttackerEndSlot: int(input.Target)}}}
		content, _ := json.Marshal(response)
		json.NewEncoder(w).Encode(map[string]interface{}{"usage": map[string]any{"prompt_tokens": 2048, "prompt_tokens_details": map[string]int{"cached_tokens": 1024}}, "choices": []interface{}{map[string]interface{}{"message": map[string]string{"content": string(content)}, "finish_reason": "stop"}}})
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

func TestBoundedDryRunDoesNotInstallOrRetryPastLimit(t *testing.T) {
	for _, scenario := range []string{"default", "provider_failure", "timing_game"} {
		t.Run(scenario, func(t *testing.T) {
			failure := scenario == "provider_failure"
			timingGame := scenario == "timing_game"
			t.Setenv("AI_ALLOW_MS_DELAY", strconv.FormatBool(timingGame))
			t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "0")
			if timingGame {
				t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "1000")
				t.Setenv("AI_EL_MEV_CAP_MS", "2500")
			}
			var calls atomic.Int32
			requests := make(chan []byte, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				if calls.Add(1) == 1 {
					requests <- raw
				}
				if failure {
					w.WriteHeader(429)
					return
				}
				var wire modelRequest
				if err := json.Unmarshal(raw, &wire); err != nil {
					t.Error(err)
					return
				}
				in, err := wire.decode()
				if err != nil {
					t.Error(err)
					return
				}
				actions := map[string]string{}
				if timingGame {
					if in.ActionRules["delayWithMilliSecond"] == nil || !strings.Contains(wire.Messages[0].Content, "delayWithMilliSecond:N") ||
						!strings.Contains(string(in.Network), "el_mev_semantics") || len(in.EpochEarnings) != 1 || len(in.EpochEarnings[0].Rows) != 1 || in.EpochEarnings[0].Rows[0][9] != float64(11005) {
						t.Errorf("unexpected timing game input: %s", wire.Messages[1].Content)
					}
					if got := string(fixtureJSON(t, in.SelfSlotRewards)); got != `[[32,17,null,null,-2]]` || in.CurEpochBlocks[0].Rewards != nil {
						t.Errorf("unexpected self rewards: %s", got)
					}
					if got := string(fixtureJSON(t, in.LocalReceipts.Rows)); got != `[[32,"32",3,10.5,null,"11000"]]` {
						t.Errorf("unexpected receipt: %s", got)
					}
					actions["BlockBeforeBroadCast"] = "delayWithMilliSecond:300"
				}
				reply := map[string]interface{}{"uid": in.RequestID, "slots": []types.SlotStrategy{{Slot: strconv.FormatInt(in.Target, 10), Level: in.Level, Actions: actions}}, "validator": []types.ValidatorStrategy{{ValidatorIndex: in.Self, AttackerStartSlot: int(in.Target), AttackerEndSlot: int(in.Target)}}}
				content, _ := json.Marshal(reply)
				json.NewEncoder(w).Encode(map[string]interface{}{"usage": map[string]any{"prompt_tokens": 2048, "prompt_tokens_details": map[string]int{"cached_tokens": 1024}}, "choices": []interface{}{map[string]interface{}{"message": map[string]string{"content": string(content)}, "finish_reason": "stop"}}})
			}))
			defer srv.Close()
			t.Setenv("AI_BASE_URL", srv.URL)
			t.Setenv("AI_REWARD_VIEW", "self_only")
			t.Setenv("AI_HISTORY_LIMIT", "91")
			t.Setenv("AI_MODEL", "test-only")
			t.Setenv("AI_MIN_HISTORY_SLOTS", "0")
			t.Setenv("AI_MAX_RUNTIME_SECONDS", "0")
			t.Setenv("AI_WARMUP_SLOTS", "0")
			t.Setenv("AI_MAX_ROUNDS", "1")
			t.Setenv("AI_DRY_RUN", "true")
			t.Setenv("AI_SELFISH_ROUND_SLOTS", "1")
			t.Setenv("AI_TARGET_LEAD_SLOTS", "2")
			dir := t.TempDir()
			t.Setenv("AI_DATA_DIR", dir)
			common.InitSlotTool(6, 16, time.Now().Unix()-32*6)
			chain := common.GetChainBaseInfo()
			b := &roundBackend{applied: make(chan types.Strategy, 2)}
			if timingGame {
				b.recent = json.RawMessage(`[{"slot":32,
                    "blocks":[{"proposer_index":3,"canonical_at_observation":true,"node_receipt":{"since_slot_start_ms":10.5}}],
                    "earnings":{"validators":[{"validator_index":3,"epoch":2,"estimated_current_epoch_consensus_net_gwei":"5",
                    "credited_current_epoch":{"proposer_gwei":"17","sync_committee_net_gwei":"-2"}},
                    {"validator_index":4,"epoch":2,"credited_current_epoch":{"proposer_gwei":"555"}}]}
                }]`)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			new(Instance).Run(ctx, types.LibraryParams{Attacker: roundAttacker{b: b, chain: chain}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
			status := b.AIStatus()
			if ctx.Err() != nil || calls.Load() != 1 || len(b.applied) != 0 || status.State != "completed" || status.CompletedRounds != 1 || !status.DryRun || status.LastAppliedUID != "" {
				t.Fatalf("bad bounded dry run: %+v, calls %d", status, calls.Load())
			}
			paths, err := filepath.Glob(filepath.Join(dir, "ai-selfish-round-*.json"))
			if err != nil || len(paths) != 1 {
				t.Fatal("missing final audit")
			}
			raw, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			var audit struct {
				Status types.AIStatus  `json:"status"`
				Input  json.RawMessage `json:"input"`
			}
			if err := json.Unmarshal(raw, &audit); err != nil {
				t.Fatal(err)
			}
			want := "validated"
			if failure {
				want = "error"
			}
			journal, err := os.ReadFile(filepath.Join(dir, "agent-rounds.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			var record roundlog.Record
			if err := json.Unmarshal(journal, &record); err != nil {
				t.Fatal(err)
			}
			if failure && record.Usage != nil || !failure && (record.Usage == nil || record.Usage.PromptTokens != 2048 || record.Usage.CachedTokens != 1024) {
				t.Fatal(record.Usage)
			}
			if !bytes.Equal(record.Request, <-requests) {
				t.Fatal("journal request differs from HTTP body")
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, audit.Input); err != nil || !bytes.Equal(compact.Bytes(), record.Input) {
				t.Fatal("audit and journal inputs differ", err)
			}
			var sent decisionInput
			if json.Unmarshal(record.Input, &sent) != nil || sent.SchemaVersion != "5.2" || sent.Network == nil ||
				sent.ActionRules == nil || sent.Available == nil || sent.TargetDuty.Slot != sent.Target {
				t.Fatal("incomplete merged decision input")
			}
			if sent.RewardView != "self_only" || !strings.Contains(sent.MemoryScope, "91 decisions") || !strings.Contains(string(record.Request), "仅提供自身收益") {
				t.Fatalf("reward view or memory scope missing")
			}
			if record.Status.State != want || record.ValidatorIndex != 3 || len(record.Input) == 0 || len(record.Request) == 0 || (!failure && record.Output == "") {
				t.Fatalf("incomplete round journal: %+v", record)
			}
			if audit.Status.State != want {
				t.Fatalf("audit outcome %s != %s", audit.Status.State, want)
			}
		})
	}
}

func TestWarmupDoesNotCallModel(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(500) }))
	defer srv.Close()
	t.Setenv("AI_BASE_URL", srv.URL)
	t.Setenv("AI_MODEL", "test-only")
	t.Setenv("AI_WARMUP_SLOTS", "4")
	common.InitSlotTool(6, 16, time.Now().Unix()-32*6)
	b := &roundBackend{applied: make(chan types.Strategy, 1)}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	new(Instance).Run(ctx, types.LibraryParams{Attacker: roundAttacker{b: b, chain: common.GetChainBaseInfo()}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
	if calls.Load() != 0 || b.AIStatus().State != "warming_up" {
		t.Fatalf("warmup called model: %d %+v", calls.Load(), b.AIStatus())
	}
}

func TestWindowBoundaries(t *testing.T) {
	t.Setenv("AI_MODEL", "window-test")
	t.Setenv("AI_BASE_URL", "http://127.0.0.1:1")
	t.Setenv("AI_MIN_HISTORY_SLOTS", "0")
	t.Setenv("AI_TARGET_LEAD_SLOTS", "3")
	t.Setenv("AI_MAX_RUNTIME_SECONDS", "0")
	t.Setenv("AI_WARMUP_SLOTS", "0")
	t.Setenv("AI_REWARD_VIEW", "self_only")
	common.InitSlotTool(6, 16, time.Now().Unix()-32*6)
	for _, tc := range []struct{ start, end, state string }{
		{"4000", "4800", "waiting_for_window"}, {"1", "31", "completed"},
	} {
		t.Setenv("AI_START_OBSERVE_SLOT", tc.start)
		t.Setenv("AI_END_TARGET_SLOT", tc.end)
		b := &roundBackend{applied: make(chan types.Strategy, 1)}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		new(Instance).Run(ctx, types.LibraryParams{Attacker: roundAttacker{b: b, chain: common.GetChainBaseInfo()}, MinValidatorIndex: 3, MaxValidatorIndex: 3}, nil)
		cancel()
		if status := b.AIStatus(); status.State != tc.state || status.CompletedRounds != 0 {
			t.Fatalf("unexpected window state %+v", status)
		}
	}
}

func TestTimingGameProtocolOptIns(t *testing.T) {
	base := strings.TrimSpace(policyPrompt) + "\n\n" + strings.TrimSpace(protocolPrompt)
	for _, ms := range []bool{false, true} {
		for _, rate := range []string{"0", "1234567"} {
			t.Setenv("AI_ALLOW_MS_DELAY", strconv.FormatBool(ms))
			t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", rate)
			t.Setenv("AI_EL_MEV_CAP_MS", "4321")
			prompt := systemPrompt()
			note := strings.TrimPrefix(prompt, base)
			if !strings.HasPrefix(prompt, base) || (!ms && rate == "0" && note != "") ||
				strings.Contains(note, "delayWithMilliSecond:N") != ms || strings.Contains(note, "local_receipts.el_mev") != (rate != "0") ||
				strings.Contains(note, "1234567") || strings.Contains(note, "4321") {
				t.Fatalf("unexpected protocol amendment %q", note)
			}
		}
	}
}

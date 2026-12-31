package apis

import (
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
)

func TestBroadcastJitterDisabledByDefault(t *testing.T) {
	t.Setenv(envBroadcastJitterMinMS, "")
	t.Setenv(envBroadcastJitterMaxMS, "")
	var slept []time.Duration
	orig := sleepBroadcastJitter
	sleepBroadcastJitter = func(d time.Duration) { slept = append(slept, d) }
	defer func() { sleepBroadcastJitter = orig }()

	b := &observedBackend{}
	NewBlockAPI(b).BeforeBroadCast(42)
	NewAttestAPI(b).BeforeBroadCast(42)
	if len(slept) != 0 {
		t.Fatalf("expected no sleep when jitter disabled, got %v", slept)
	}
	for _, ev := range b.events {
		if ev.Kind == "broadcast_jitter" {
			t.Fatalf("unexpected broadcast_jitter event when disabled: %+v", ev)
		}
	}
}

func TestBroadcastJitterAppliesToBlockAndAttestWithoutStrategy(t *testing.T) {
	t.Setenv(envBroadcastJitterMinMS, "100")
	t.Setenv(envBroadcastJitterMaxMS, "1000")
	var slept []time.Duration
	orig := sleepBroadcastJitter
	sleepBroadcastJitter = func(d time.Duration) { slept = append(slept, d) }
	defer func() { sleepBroadcastJitter = orig }()

	b := &observedBackend{}
	NewBlockAPI(b).BeforeBroadCast(64)
	NewAttestAPI(b).BeforeBroadCast(64)
	if len(slept) != 2 {
		t.Fatalf("expected 2 jitter sleeps, got %d", len(slept))
	}
	for i, d := range slept {
		if d < 100*time.Millisecond || d > 1000*time.Millisecond {
			t.Fatalf("sleep[%d]=%v out of [100ms, 1000ms]", i, d)
		}
	}
	var jitterHooks []string
	for _, ev := range b.events {
		if ev.Kind == "broadcast_jitter" {
			jitterHooks = append(jitterHooks, ev.Hook)
			if ev.DurationMS < 100 || ev.DurationMS > 1000 {
				t.Fatalf("recorded duration %d out of range", ev.DurationMS)
			}
		}
	}
	if len(jitterHooks) != 2 || jitterHooks[0] != "BlockBeforeBroadCast" || jitterHooks[1] != "AttestBeforeBroadCast" {
		t.Fatalf("unexpected jitter hooks: %v", jitterHooks)
	}
}

func TestBroadcastJitterSkippedOnReturnAndInvalidBounds(t *testing.T) {
	t.Setenv(envBroadcastJitterMinMS, "100")
	t.Setenv(envBroadcastJitterMaxMS, "1000")
	var slept []time.Duration
	orig := sleepBroadcastJitter
	sleepBroadcastJitter = func(d time.Duration) { slept = append(slept, d) }
	defer func() { sleepBroadcastJitter = orig }()

	b := &observedBackend{}
	rules, err := slotstrategy.ParseToInternalSlotStrategy(b, []types.SlotStrategy{{
		Slot: "70",
		Actions: map[string]string{
			"BlockBeforeBroadCast":  "return",
			"AttestBeforeBroadCast": "return",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b.rules = rules
	if r := NewBlockAPI(b).BeforeBroadCast(70); r.Cmd != types.CMD_RETURN {
		t.Fatalf("expected CMD_RETURN, got %v", r.Cmd)
	}
	if r := NewAttestAPI(b).BeforeBroadCast(70); r.Cmd != types.CMD_RETURN {
		t.Fatalf("expected CMD_RETURN, got %v", r.Cmd)
	}
	if len(slept) != 0 {
		t.Fatalf("expected no jitter sleep on CMD_RETURN, got %v", slept)
	}

	// Reversed bounds safely disable jitter
	t.Setenv(envBroadcastJitterMinMS, "1000")
	t.Setenv(envBroadcastJitterMaxMS, "100")
	b.rules = nil
	NewBlockAPI(b).BeforeBroadCast(71)
	if len(slept) != 0 {
		t.Fatalf("expected no sleep for reversed bounds, got %v", slept)
	}
}

func TestBroadcastJitterSpread(t *testing.T) {
	seen := map[int]bool{}
	for i := 0; i < 200; i++ {
		v := sampleBroadcastJitterMS(100, 1000)
		if v < 100 || v > 1000 {
			t.Fatalf("sample %d out of [100,1000]", v)
		}
		seen[v] = true
	}
	if len(seen) < 50 {
		t.Fatalf("expected random spread across [100,1000], only saw %d unique values", len(seen))
	}
}

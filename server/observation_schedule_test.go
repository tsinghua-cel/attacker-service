package server

import (
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/types"
)

func TestNextObservationTimeSlotAligned(t *testing.T) {
	chain := types.ChainBaseInfo{GenesisTime: 1000, SecondsPerSlot: 6}
	now := time.Unix(1061, 0)
	got := nextObservationTime(now, chain)
	want := time.Unix(1060, 0).Add(4200 * time.Millisecond)
	if !got.Equal(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	got2 := nextObservationTime(want, chain)
	want2 := time.Unix(1066, 0).Add(4200 * time.Millisecond)
	if !got2.Equal(want2) {
		t.Fatalf("got %v want %v", got2, want2)
	}
	gotPre := nextObservationTime(time.Unix(995, 0), chain)
	wantPre := time.Unix(1000, 0).Add(4200 * time.Millisecond)
	if !gotPre.Equal(wantPre) {
		t.Fatalf("got %v want %v", gotPre, wantPre)
	}
}

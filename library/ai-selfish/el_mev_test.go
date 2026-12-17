package aiselfish

import (
	"encoding/json"
	"testing"
)

func TestMEVThreshold(t *testing.T) {
	t.Setenv("AI_EL_MEV_RATE_GWEI_PER_MS", "2")
	t.Setenv("AI_EL_MEV_CAP_MS", "100")
	var block observedBlock
	if err := json.Unmarshal([]byte(`{"canonical_at_observation":true,"node_receipt":{}}`), &block); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		threshold string
		ms        float64
		want      string
	}{
		{"0", 25.5, "52"},
		{"0", 110, "200"},
		{"20", 10, "0"},
		{"20", 20, "0"},
		{"20", 25.5, "12"},
		{"20", 100, "160"},
		{"20", 110, "160"},
		{"100", 110, "0"},
	} {
		t.Setenv("AI_EL_MEV_THRESHOLD_MS", tc.threshold)
		block.Receipt.MS = tc.ms
		if got := newMEVCredits(16).creditBlock(0, block); got != tc.want {
			t.Errorf("threshold=%s ms=%v: got %v, want %s", tc.threshold, tc.ms, got, tc.want)
		}
	}
}

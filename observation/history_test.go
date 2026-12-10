package observation

import (
	"reflect"
	"testing"
)

func TestBitlistCommitteeDecoding(t *testing.T) {
	for _, tc := range []struct {
		bits      string
		committee []string
		want      []int64
	}{
		{"0x0d", []string{"5", "8", "12"}, []int64{5, 12}},
		{"0x08", []string{"5", "8", "12"}, []int64{}},
		{"0x0101", []string{"0", "1", "2", "3", "4", "5", "6", "7"}, []int64{0}},
	} {
		got, err := attestingIndices(tc.bits, tc.committee)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%s: %v %v", tc.bits, got, err)
		}
	}
	for _, bad := range []string{"0x", "0x00", "0xff", "0x0200", "xx"} {
		if _, err := attestingIndices(bad, []string{"1"}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
func TestAllValidatorEarningsDoNotMixEpochsOrMissingData(t *testing.T) {
	state, spec := fixture()
	c := &Collector{spec: spec}
	rows := c.allEarnings(state, 2, map[int][2]int64{3: {1200, -20}, 4: {0, 30}}, true)
	if len(rows) != 16 || rows[3]["epoch"] != int64(2) {
		t.Fatal("missing validator/epoch")
	}
	base := number(rows[0]["estimated_current_epoch_consensus_net_gwei"].(string))
	if number(rows[3]["estimated_current_epoch_consensus_net_gwei"].(string))-base != 1180 || number(rows[4]["estimated_current_epoch_consensus_net_gwei"].(string))-base != 30 {
		t.Fatal("credits misattributed")
	}
	missing := c.allEarnings(state, 3, nil, false)
	if missing[3]["estimated_current_epoch_consensus_net_gwei"] != nil || missing[3]["credited_current_epoch"] != nil {
		t.Fatal("unknown credits treated as zero or previous epoch reused")
	}
	state.Validators[3].Slashed = true
	if c.allEarnings(state, 3, nil, true)[3]["estimated_current_epoch_consensus_net_gwei"] != nil {
		t.Fatal("slashed estimate fabricated")
	}
}

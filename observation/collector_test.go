package observation

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/types"
)

func fixture() (State, map[string]string) {
	s := State{Slot: "47", Validators: make([]Validator, 16), Balances: make([]string, 16), Participation: make([]string, 16)}
	s.Finalized.Epoch = "0"
	for i := range s.Validators {
		s.Validators[i] = Validator{Effective: "32000000000", Activation: "0", Exit: "18446744073709551615"}
		s.Balances[i] = "32000000000"
		s.Participation[i] = "7"
	}
	spec := map[string]string{"EFFECTIVE_BALANCE_INCREMENT": "1000000000", "BASE_REWARD_FACTOR": "64", "WEIGHT_DENOMINATOR": "64", "TIMELY_SOURCE_WEIGHT": "14", "TIMELY_TARGET_WEIGHT": "26", "TIMELY_HEAD_WEIGHT": "14", "MIN_EPOCHS_TO_INACTIVITY_PENALTY": "4"}
	return s, spec
}
func TestEstimateRewardsAndUncertainty(t *testing.T) {
	s, spec := fixture()
	r, e := EstimateAttestation(s, 3, 2, spec)
	// sqrt(512e9)=715541, base reward = 32 * floor(64e9/715541)=2862144.
	// Full participation: floor(base*14/64)+floor(base*26/64)+floor(base*14/64).
	want := int64(2862144*14/64 + 2862144*26/64 + 2862144*14/64)
	if e != nil || number(r["net_gwei"].(string)) != want {
		t.Fatalf("estimate %v %v want %d", r, e, want)
	}
	s.Participation[3] = "0"
	r, e = EstimateAttestation(s, 3, 2, spec)
	if e != nil || number(r["net_gwei"].(string)) >= 0 {
		t.Fatal("missing votes must show provisional penalties")
	}
	if _, e = EstimateAttestation(s, 3, 8, spec); e == nil {
		t.Fatal("inactivity leak must not get ordinary estimate")
	}
	if _, e = EstimateAttestation(s, 16, 2, spec); e == nil {
		t.Fatal("out-of-range validator accepted")
	}
}
func TestCollectorAnchorsReceiptsVotesAndOwnRewards(t *testing.T) {
	root := "0x" + strings.Repeat("ab", 32)
	stateRoot := "0x" + strings.Repeat("cd", 32)
	s, spec := fixture()
	s.Slot = "32"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data interface{}
		switch r.URL.Path {
		case "/eth/v1/beacon/headers/head":
			data = M{"root": root, "header": M{"message": M{"slot": "32", "proposer_index": "3", "state_root": stateRoot}}}
		case "/eth/v2/beacon/blocks/" + root:
			data = M{"message": M{"slot": "32", "proposer_index": "3", "state_root": stateRoot, "body": M{"attestations": []M{{"aggregation_bits": "0x03", "data": M{"slot": "31", "index": "0", "beacon_block_root": root}}}}}}
		case "/eth/v1/beacon/states/" + stateRoot + "/committees":
			data = []M{{"slot": "31", "index": "0", "validators": []string{"7"}}}
		case "/eth/v1/validator/duties/proposer/2", "/eth/v1/validator/duties/proposer/3":
			data = []M{}
		case "/eth/v1/config/spec":
			data = spec
		case "/eth/v2/debug/beacon/states/" + stateRoot:
			data = s
		case "/eth/v1/beacon/rewards/blocks/" + root:
			data = M{"total": "1200"}
		case "/eth/v1/beacon/rewards/sync_committee/" + root:
			var indices []string
			json.NewDecoder(r.Body).Decode(&indices)
			if len(indices) != 0 {
				t.Error("must request rewards for all validators")
			}
			data = []M{{"validator_index": "3", "reward": "-20"}}
		default:
			t.Errorf("unanchored or unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(M{"data": data})
	}))
	defer srv.Close()
	c := New(srv.URL, "node04", 3, types.ChainBaseInfo{SecondsPerSlot: 6, SlotsPerEpoch: 16, GenesisTime: time.Now().Unix() - 32*6})
	at := time.Now().Add(-time.Second).UnixNano()
	if e := c.Record(types.BlockReceipt{Slot: 32, BlockRoot: root, ReceivedAtUnixNano: at, Source: "gossip"}); e != nil {
		t.Fatal(e)
	}
	c.Record(types.BlockReceipt{Slot: 32, BlockRoot: root, ReceivedAtUnixNano: at + 1, Source: "block_processing"})
	raw := c.Collect(context.Background())
	var out M
	json.Unmarshal(raw, &out)
	b := out["latest_block"].(map[string]interface{})
	receipt := b["node_receipt"].(map[string]interface{})
	if receipt["received_at_unix_nano"] != fmt.Sprint(at) || receipt["source"] != "gossip" {
		t.Fatal("earliest node receipt lost")
	}
	if len(out["warnings"].([]interface{})) != 0 || out["earnings"].(map[string]interface{})["estimated_current_epoch_consensus_net_gwei"] == nil {
		t.Fatalf("incomplete observation %s", raw)
	}
	recent := out["recent_slots"].([]interface{})
	if len(recent) != 32 {
		t.Fatalf("history length %d", len(recent))
	}
	last := recent[len(recent)-1].(map[string]interface{})
	validators := last["earnings"].(map[string]interface{})["validators"].([]interface{})
	if len(validators) != 16 {
		t.Fatalf("earnings missing validators: %d", len(validators))
	}
	votes := last["blocks"].([]interface{})[0].(map[string]interface{})["votes"].([]interface{})
	if votes[0].(map[string]interface{})["attesting_validator_indices"].([]interface{})[0] != float64(7) {
		t.Fatal("wrong decoded voter")
	}
	if recent[0].(map[string]interface{})["earnings"] != nil {
		t.Fatal("backdated current earnings")
	}
	c2 := New(srv.URL, "node04", 3, c.Chain)
	json.Unmarshal(c2.Collect(context.Background()), &out)
	if out["latest_block"].(map[string]interface{})["node_receipt"] != nil {
		t.Fatal("poll time fabricated as receipt")
	}
}

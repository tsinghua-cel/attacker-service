package observation

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tsinghua-cel/attacker-service/types"
)

func TestDutiesFallbackAndHeadChange(t *testing.T) {
	changed := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data interface{}
		switch {
		case strings.Contains(r.URL.Path, "states/root/"):
			w.WriteHeader(404)
			return
		case strings.Contains(r.URL.Path, "/committees"):
			if r.URL.Query().Get("epoch") == "2" {
				data = []M{{"slot": "40", "index": "0", "validators": []string{"3"}}, {"slot": "41", "index": "0", "validators": []string{"4"}}}
			} else {
				data = []M{{"slot": "51", "index": "0", "validators": []string{"3"}}}
			}
		case strings.HasSuffix(r.URL.Path, "proposer/2"):
			data = []M{{"slot": "42", "validator_index": "3"}, {"slot": "43", "validator_index": "4"}}
		case strings.HasSuffix(r.URL.Path, "proposer/3"):
			w.WriteHeader(400)
			return
		case r.URL.Path == "/eth/v1/beacon/headers/head":
			root := "anchor"
			if changed {
				root = "changed"
			}
			data = M{"root": root}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		json.NewEncoder(w).Encode(M{"data": data})
	}))
	defer srv.Close()
	c := New(srv.URL, "node", 3, types.ChainBaseInfo{SlotsPerEpoch: 16})
	d, slots := c.collectDuties(context.Background(), Header{Slot: "39", State: "root"}, "anchor")
	if len(d.Opportunities) != 3 || d.Opportunities[0].Slot != 40 || d.Opportunities[1].Roles[0] != "proposer" || slots[4] != 41 || len(d.Unavailable) != 1 {
		t.Fatalf("bad schedule %+v %+v", d, slots)
	}
	changed = true
	d, slots = c.collectDuties(context.Background(), Header{Slot: "39", State: "root"}, "anchor")
	if len(d.Opportunities) != 0 || len(slots) != 0 {
		t.Fatal("stale duties exposed after head change")
	}
}

func TestFutureDutyIsNotRecordedAsMissed(t *testing.T) {
	s, spec := fixture()
	s.Participation[3] = "0"
	c := &Collector{spec: spec, attesterSlots: map[int]int64{3: 49}}
	rows := c.allEarnings(s, 2, nil, true)
	if rows[3]["attestation_duty_state"] != "not_due" || rows[3]["attestation_estimate"] == nil {
		t.Fatal("future duty missing explicit pending status")
	}
}

func TestFinalizedRewardsUseSettledEpochAndAPIFinality(t *testing.T) {
	final := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/eth/v1/beacon/rewards/attestations/8" {
			t.Errorf("requested unsettled epoch: %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(M{"finalized": final, "data": M{"total_rewards": []M{{"validator_index": "3", "head": "10", "source": "20", "target": "30", "inactivity": "-2"}}}})
	}))
	defer srv.Close()
	c := New(srv.URL, "node", 3, types.ChainBaseInfo{SlotsPerEpoch: 16})
	if r := c.finalizedAttestations(context.Background(), 10); r["available"] != false {
		t.Fatal("unfinalized API rewards accepted")
	}
	final = true
	r := c.finalizedAttestations(context.Background(), 10)
	if r["available"] != true || r["epoch"] != int64(8) || r["validators"].([]M)[0]["net_gwei"] != "58" {
		t.Fatalf("incorrect settled rewards %+v", r)
	}
}

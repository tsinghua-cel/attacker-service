package collection

import (
	"github.com/tsinghua-cel/attacker-service/beaconapi"
	"os"
	"strings"
	"testing"
)

func TestGetAttRewards(t *testing.T) {
	beacon := os.Getenv("TEST_BEACON_REWARDS_URL")
	if beacon == "" {
		t.Skip("requires TEST_BEACON_REWARDS_URL")
	}
	client := beaconapi.NewBeaconGwClient(beacon)
	slot := 62
	root, err := client.GetSlotRoot(int64(slot))
	if err != nil {
		t.Error("GetSlotRoot failed", "slot", slot, "error", err)
	} else {
		t.Log("GetSlotRoot", "slot", slot, "root", root)
	}
	bre, err := client.GetBlockReward(slot)
	if err != nil {
		t.Error("GetBlockReward failed", "slot", slot, "error", err)
	} else {
		t.Log("GetBlockReward", "slot", slot, "reward", bre)
	}
	//for epoch := 0; epoch < 6; epoch++ {
	//	rewards, err := client.GetAllValReward(int(epoch))
	//	if err != nil {
	//		t.Error("GetAllValReward failed", "epoch", epoch, "error", err)
	//	} else {
	//		t.Log("GetAllValReward", "epoch", epoch, "rewards", rewards)
	//	}
	//}
}

func TestGetBlockRewards(t *testing.T) {
	urls := os.Getenv("TEST_BEACON_BLOCK_URLS")
	if urls == "" {
		t.Skip("requires TEST_BEACON_BLOCK_URLS")
	}
	clList := strings.Split(urls, ",")
	for i, beacon := range clList {
		client := beaconapi.NewBeaconGwClient(beacon)
		slot := 7
		t.Log("node index", i)
		root, err := client.GetSlotRoot(int64(slot))
		if err != nil {
			t.Error("GetSlotRoot failed", "slot", slot, "error", err)
		} else {
			t.Log("GetSlotRoot", "slot", slot, "root", root)
		}
		_, err = client.GetBlockReward(slot)
		if err != nil {
			t.Error("GetBlockReward failed", "slot", slot, "error", err)
		}
		//for slot := 10000; slot < 10010; slot++ {
		//	_, err := client.GetBlockReward(slot)

		//}

	}

}

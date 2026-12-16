package beaconapi

import (
	"fmt"
	"os"
	"testing"
)

func TestBeaconGwClient_MonitorReorgEvent(t *testing.T) {
	url := os.Getenv("TEST_BEACON_HEADER_URL")
	if url == "" {
		t.Skip("requires TEST_BEACON_HEADER_URL")
	}
	beaconGwClient := NewBeaconGwClient(url)
	//ch := beaconGwClient.MonitorReorgEvent()
	//for {
	//	select {
	//	case reorgEvent := <-ch:
	//		fmt.Sprintf("reorg event: %v", reorgEvent)
	//		t.Log(reorgEvent)
	//	}
	//}
	header, err := beaconGwClient.GetBlockHeaderById("0x410152ba2011e946c3d305d38d842548d5f68281c07e30a18b2e8927db4346a2")
	if err != nil {
		t.Error(err)
	}
	fmt.Println("header slot and proposer is ", header.Header.Message.Slot, header.Header.Message.ProposerIndex)

}

func TestBeaconGwClient_GetGenesis(t *testing.T) {
	url := os.Getenv("TEST_BEACON_GENESIS_URL")
	if url == "" {
		t.Skip("requires TEST_BEACON_GENESIS_URL")
	}
	beaconGwClient := NewBeaconGwClient(url)
	genesis, err := beaconGwClient.GetGenesis()
	if err != nil {
		t.Error(err)
	}
	fmt.Println("genesis time is ", genesis.GenesisTime)
}

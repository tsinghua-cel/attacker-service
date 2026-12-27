package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tsinghua-cel/attacker-service/rpc"
	"github.com/tsinghua-cel/attacker-service/server/apis"
	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
)

func attestationClient(t *testing.T, s *Server) *rpc.Client {
	t.Helper()
	handler := rpc.NewServer()
	t.Cleanup(handler.Stop)
	for _, api := range apis.GetAPIs(s) {
		if err := handler.RegisterName(api.Namespace, api.Service); err != nil {
			t.Fatal(err)
		}
	}
	client := rpc.DialInProc(handler)
	t.Cleanup(client.Close)
	return client
}

func TestBeforeGetData(t *testing.T) {
	s := new(Server)
	client := attestationClient(t, s)
	for _, action := range []string{"waitForBlockMS", "waitForBlockMS:-1", "waitForBlockMS:x", "waitForBlockMS:1:x", "waitForBlockMS:1#return"} {
		if _, err := slotstrategy.GetFunctionAction(nil, action); err == nil {
			t.Fatal(action)
		}
	}
	for _, tc := range []struct {
		action string
		cmd    types.AttackerCommand
		wait   int
	}{
		{"waitForBlockMS:3500", types.CMD_CONTINUE, 3500},
		{"waitForBlockMS:0", types.CMD_CONTINUE, 0},
		{"return", types.CMD_RETURN, 0},
		{"null", types.CMD_NULL, 0},
	} {
		rules, err := slotstrategy.ParseToInternalSlotStrategy(s, []types.SlotStrategy{{Slot: "42", Actions: map[string]string{"AttestBeforeGetData": tc.action}}})
		if err != nil {
			t.Fatal(err)
		}
		rules[0].UID = "round"
		s.internal = rules
		var got types.AttackerResponse
		if err := client.Call(&got, "attest_beforeGetData", 42); err != nil {
			t.Fatal(err)
		}
		if got.Cmd != tc.cmd || apis.NewAttestAPI(s).BeforeGetData(43).Cmd != types.CMD_NULL {
			t.Fatal(tc, got)
		}
		if tc.cmd == types.CMD_CONTINUE {
			var plan struct {
				UID  string `json:"uid"`
				Wait int    `json:"max_wait_ms"`
			}
			if json.Unmarshal([]byte(got.Result), &plan) != nil || plan.UID != "round" || plan.Wait != tc.wait {
				t.Fatal(got)
			}
		}
	}
}

func TestReportAttestationEvent(t *testing.T) {
	t.Setenv("AI_MODEL", "")
	t.Setenv("LLM_MODEL", "")
	s := new(Server)
	client := attestationClient(t, s)
	dir := t.TempDir()
	send := func(run string, ev types.AttestationEvent) {
		t.Helper()
		t.Setenv("AI_DATA_DIR", filepath.Join(dir, run))
		var ok bool
		if err := client.Call(&ok, "admin_reportAttestationEvent", ev); !ok || err != nil {
			t.Fatal(err)
		}
	}
	baseline := types.AttestationEvent{Slot: 40, WakeReason: "default"}
	send("a", baseline)
	log := new(behaviorLog)
	s.observer = log
	send("b", baseline)
	ev := types.AttestationEvent{Slot: 41, UID: "uid", EnteredAtUnixNano: 1700000000000000001, SelectedAtUnixNano: 1700000000123000001, RequestedWaitMS: 3500, ActualWaitMS: 123, WakeReason: "block_arrived", HeadSlotAtEntry: 40, HeadSlotAtSelect: 41, HeadRoot: "0xab", SourceEpoch: 1, TargetEpoch: 2, TargetRoot: "0xcd"}
	send("b", ev)
	for run, want := range map[string][]types.AttestationEvent{"a": {baseline}, "b": {baseline, ev}} {
		data, err := os.ReadFile(filepath.Join(dir, run, "attestation-events.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var expected string
		for _, item := range want {
			line, _ := json.Marshal(item)
			expected += string(line) + "\n"
		}
		if string(data) != expected {
			t.Fatal(run, string(data))
		}
	}
	if len(log.events) != 1 {
		t.Fatal(log.events)
	}
	got := log.events[0]
	if got.Kind != "hook_returned" || got.Hook != "AttestBeforeGetData" || got.Action != "waitForBlockMS:3500" || got.UID != ev.UID || got.DurationMS != 123 || got.Command == nil || *got.Command != types.CMD_CONTINUE {
		t.Fatal(got)
	}
	ev.RequestedWaitMS = 0
	send("b", ev)
	ev.UID, ev.RequestedWaitMS = "", 1
	send("b", ev)
	if len(log.events) != 3 {
		t.Fatal(log.events)
	}
}

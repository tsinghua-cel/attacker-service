package apis

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	ethpb "github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1"
	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/strategy/slotstrategy"
	"github.com/tsinghua-cel/attacker-service/types"
)

// AttestAPI offers and API for attestation operations.
type AttestAPI struct {
	b Backend
}

// NewAttestAPI creates a new tx pool service that gives information about the transaction pool.
func NewAttestAPI(b Backend) *AttestAPI {
	return &AttestAPI{b}
}

func findMaxLevelStrategy(is []*slotstrategy.InternalSlotStrategy, slot int64) (*slotstrategy.InternalSlotStrategy, bool) {
	if len(is) == 0 {
		return nil, false
	}
	last := is[0]
	for _, s := range is {
		if s.Slot.Compare(slot) == 0 {
			if last.Slot.Compare(slot) != 0 {
				last = s
			} else if s.Level > last.Level {
				last = s
			}
		}
	}
	//log.WithFields(log.Fields{
	//	"slot":      slot,
	//	"last.slot": last.Slot.StrValue(),
	//	"actions":   last.Actions,
	//	"find":      last.Slot.Compare(slot) == 0,
	//}).Debug("find max level strategy for slot")
	return last, last.Slot.Compare(slot) == 0
}

// BeforeGetData returns a plan. Only Prysm knows when the wait actually ends.
func (s *AttestAPI) BeforeGetData(slot uint64) types.AttackerResponse {
	st, ok := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot))
	if !ok {
		return types.AttackerResponse{}
	}
	action := st.Actions[string(types.AttestBeforeGetData)]
	if action == nil || (action.Name() != "return" && !strings.HasPrefix(action.Name(), "waitForBlockMS:")) {
		return types.AttackerResponse{}
	}
	r := action.RunAction(s.b, int64(slot), "")
	if r.Cmd == types.CMD_RETURN {
		return types.AttackerResponse{Cmd: r.Cmd}
	}
	raw, _ := r.Result.(string)
	wait, err := strconv.Atoi(raw)
	if err != nil || wait < 0 {
		return types.AttackerResponse{}
	}
	plan, _ := json.Marshal(map[string]any{"uid": st.UID, "max_wait_ms": wait})
	return types.AttackerResponse{Cmd: r.Cmd, Result: string(plan)}
}

func (s *AttestAPI) BeforeBroadCast(slot uint64) types.AttackerResponse {
	t1 := time.Now()
	s.b.SetCurSlot(int64(slot))
	result := types.AttackerResponse{
		Cmd: types.CMD_NULL,
	}
	report := false

	uid := ""
	if st, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		uid = st.UID

		action := st.Actions["AttestBeforeBroadCast"]
		if action != nil {
			log.WithField("slot", slot).Trace("find action AttestBeforeBroadCast")
			r := runObservedAction(s.b, st, "AttestBeforeBroadCast", action, int64(slot), "")
			report = true
			result.Cmd = r.Cmd
		} else {
			//log.WithField("slot", slot).Trace("not find action AttestBeforeBroadCast")
		}
	}
	if !report {
		observeDefaultBroadcast(s.b, uid, "AttestBeforeBroadCast", slot)
	}
	if result.Cmd != types.CMD_RETURN {
		applyBroadcastJitter(s.b, uid, "AttestBeforeBroadCast", slot)
	}
	if report {
		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestBeforeBroadCast")
	}

	return result
}

func (s *AttestAPI) AfterBroadCast(slot uint64) types.AttackerResponse {
	t1 := time.Now()
	report := false
	s.b.SetCurSlot(int64(slot))
	result := types.AttackerResponse{
		Cmd: types.CMD_NULL,
	}
	if st, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		action := st.Actions["AttestAfterBroadCast"]
		if action != nil {
			r := runObservedAction(s.b, st, "AttestAfterBroadCast", action, int64(slot), "")
			result.Cmd = r.Cmd
			report = true
		}
	}
	if report {

		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestAfterBroadCast")
	}

	return result
}

func (s *AttestAPI) BeforeSign(slot uint64, pubkey string, attestDataBase64 string) types.AttackerResponse {
	t1 := time.Now()
	report := false
	s.b.SetCurSlot(int64(slot))
	result := types.AttackerResponse{
		Cmd:    types.CMD_NULL,
		Result: attestDataBase64,
	}

	attestation, err := common.Base64ToAttestationData(attestDataBase64)
	if err != nil {
		return types.AttackerResponse{
			Cmd:    types.CMD_NULL,
			Result: attestDataBase64,
		}
	}

	if st, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		action := st.Actions["AttestBeforeSign"]
		if action != nil {
			r := runObservedAction(s.b, st, "AttestBeforeSign", action, int64(slot), pubkey, attestation)
			result.Cmd = r.Cmd
			report = true
			if encoded, ok := r.Result.(string); ok && r.Cmd == types.CMD_UPDATE_STATE {
				if _, err := common.Base64ToAttestationData(encoded); err == nil {
					result.Result = encoded
				}
			}
			newAttestation, ok := r.Result.(*ethpb.AttestationData)
			if ok {
				if newData, err := common.AttestationDataToBase64(newAttestation); err == nil {
					result.Result = newData
				}

			}
		}
	}
	if report {

		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestBeforeSign")

	}
	return result
}

func (s *AttestAPI) AfterSign(slot uint64, pubkey string, signedAttestDataBase64 string) types.AttackerResponse {
	t1 := time.Now()
	report := false
	s.b.SetCurSlot(int64(slot))
	signedAttestData, err := common.Base64ToSignedAttestation(signedAttestDataBase64)
	if err != nil {
		return types.AttackerResponse{
			Cmd:    types.CMD_NULL,
			Result: signedAttestDataBase64,
		}
	}
	// default action: add attestation to pool.
	//s.b.AddAttestToPool(slot, pubkey, signedAttestData)

	result := types.AttackerResponse{
		Cmd:    types.CMD_NULL,
		Result: signedAttestDataBase64,
	}

	if t, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		action := t.Actions["AttestAfterSign"]
		if action != nil {
			r := runObservedAction(s.b, t, "AttestAfterSign", action, int64(slot), pubkey, signedAttestData)
			result.Cmd = r.Cmd
			report = true
			newAttestation, ok := r.Result.(*ethpb.Attestation)
			if ok {
				if newData, err := common.SignedAttestationToBase64(newAttestation); err == nil {
					result.Result = newData
				}

			}
		}
	}
	if report {

		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestAfterSign")

	}
	return result
}

func (s *AttestAPI) BeforePropose(slot uint64, pubkey string, signedAttestDataBase64 string) types.AttackerResponse {
	t1 := time.Now()
	report := false
	s.b.SetCurSlot(int64(slot))
	signedAttest, err := common.Base64ToSignedAttestation(signedAttestDataBase64)
	if err != nil {
		return types.AttackerResponse{
			Cmd:    types.CMD_NULL,
			Result: signedAttestDataBase64,
		}
	}
	result := types.AttackerResponse{
		Cmd:    types.CMD_NULL,
		Result: signedAttestDataBase64,
	}

	if t, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		action := t.Actions["AttestBeforePropose"]
		if action != nil {
			r := runObservedAction(s.b, t, "AttestBeforePropose", action, int64(slot), pubkey, signedAttest)
			result.Cmd = r.Cmd
			report = true
			newAttestation, ok := r.Result.(*ethpb.Attestation)
			if ok {
				if newData, err := common.SignedAttestationToBase64(newAttestation); err == nil {
					result.Result = newData
				}

			}
		}
	}
	if report {

		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestBeforePropose")

	}
	return result
}

func (s *AttestAPI) AfterPropose(slot uint64, pubkey string, signedAttestDataBase64 string) types.AttackerResponse {
	t1 := time.Now()
	report := false
	s.b.SetCurSlot(int64(slot))
	signedAttest, err := common.Base64ToSignedAttestation(signedAttestDataBase64)
	if err != nil {
		return types.AttackerResponse{
			Cmd:    types.CMD_NULL,
			Result: signedAttestDataBase64,
		}
	}
	result := types.AttackerResponse{
		Cmd:    types.CMD_NULL,
		Result: signedAttestDataBase64,
	}

	if t, find := findMaxLevelStrategy(s.b.GetInternalSlotStrategy(), int64(slot)); find {
		action := t.Actions["AttestAfterPropose"]
		if action != nil {
			r := runObservedAction(s.b, t, "AttestAfterPropose", action, int64(slot), pubkey, signedAttest)
			result.Cmd = r.Cmd
			report = true
			newAttestation, ok := r.Result.(*ethpb.Attestation)
			if ok {
				if newData, err := common.SignedAttestationToBase64(newAttestation); err == nil {
					result.Result = newData
				}

			}
		}
	}
	if report {

		log.WithFields(log.Fields{
			"cmd":      result.Cmd,
			"slot":     slot,
			"duration": time.Since(t1),
		}).Debug("exit AttestAfterPropose")

	}
	return result
}

package slotstrategy

import (
	"errors"
	"fmt"
	ethpb "github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1"
	"github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1/attestation"
	attaggregation "github.com/prysmaticlabs/prysm/v5/proto/prysm/v1alpha1/attestation/aggregation/attestations"
	log "github.com/sirupsen/logrus"
	"github.com/tsinghua-cel/attacker-service/common"
	"github.com/tsinghua-cel/attacker-service/plugins"
	"github.com/tsinghua-cel/attacker-service/types"
	"math/rand"
	"strconv"
	"strings"
	"time"
)

type ActionDo func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse

type FunctionAction struct {
	doFunc ActionDo
	name   string
}

func (f FunctionAction) RunAction(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
	if f.doFunc != nil {
		return f.doFunc(backend, slot, pubkey, params...)
	}
	return plugins.PluginResponse{
		Cmd: types.CMD_NULL,
	}
}

func (f FunctionAction) Name() string {
	return f.name
}

func getCmdFromName(name string) types.AttackerCommand {
	switch name {
	case "null":
		return types.CMD_NULL
	case "return":
		return types.CMD_RETURN
	case "continue":
		return types.CMD_CONTINUE
	case "abort":
		return types.CMD_ABORT
	case "skip":
		return types.CMD_SKIP
	case "exit":
		return types.CMD_EXIT
	default:
		return types.CMD_NULL
	}
}

type ActionStructure struct {
	Name   string
	Params []int
}

func ParseActionName(actions string) []ActionStructure {
	actionList := make([]ActionStructure, 0)
	actionArray := strings.Split(actions, "#")
	for _, action := range actionArray {
		strs := strings.Split(action, ":")
		params := make([]int, 0)
		if len(strs) > 1 {
			for _, v := range strs[1:] {
				val, err := strconv.Atoi(v)
				if err != nil {
					continue
				}
				params = append(params, val)
			}
		}
		actionList = append(actionList, ActionStructure{
			Name:   strs[0],
			Params: params,
		})
	}
	return actionList
}

func GetFunctionAction(backend types.ServiceBackend, actions string) (ActionDo, error) {
	actionList := ParseActionName(actions)
	// todo: support multiple actions
	name := actionList[0].Name
	params := actionList[0].Params
	switch name {
	case "null", "return", "continue", "abort", "skip", "exit":
		cmd := getCmdFromName(name)
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")
			r := plugins.PluginResponse{
				Cmd: cmd,
			}
			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "waitForBlockMS":
		if len(actionList) != 1 || strings.Count(actions, ":") != 1 || len(params) != 1 || params[0] < 0 {
			return nil, errors.New("waitForBlockMS requires one non-negative integer")
		}
		wait := strconv.Itoa(params[0])
		return func(types.ServiceBackend, int64, string, ...interface{}) plugins.PluginResponse {
			return plugins.PluginResponse{Cmd: types.CMD_CONTINUE, Result: wait}
		}, nil
	case "addAttestToPool":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			var attestation *ethpb.Attestation
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")

			if len(params) > 0 {
				attestation = params[0].(*ethpb.Attestation)
				backend.AddAttestToPool(uint64(slot), pubkey, attestation)
				r.Result = attestation
			}

			return r
		}, nil
	case "storeSignedAttest":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			var attestation *ethpb.Attestation
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")

			if len(params) > 0 {
				attestation = params[0].(*ethpb.Attestation)
				backend.AddSignedAttestation(uint64(slot), pubkey, attestation)
				r.Result = attestation
			}

			return r
		}, nil
	case "delayWithDuration":
		var duration int
		if len(params) == 0 {
			duration = rand.Intn(10)
		} else {
			duration = params[0]
		}
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")
			seconds := time.Duration(duration) * 4 * time.Second

			log.WithFields(log.Fields{
				"slot":     slot,
				"duration": duration,
			}).Debug("delayWithDuration")
			time.Sleep(seconds)
			return r
		}, nil

	case "delayWithSecond":
		var seconds int
		if len(params) == 0 {
			seconds = rand.Intn(10)
		} else {
			seconds = params[0]
		}

		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":    slot,
				"action":  name,
				"seconds": seconds,
			}).Debug("do action ")

			time.Sleep(time.Second * time.Duration(seconds))
			return r
		}, nil
	case "delayWithMilliSecond":
		var milliseconds int
		if len(params) == 0 {
			milliseconds = rand.Intn(1000)
		} else {
			milliseconds = params[0]
		}

		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":         slot,
				"action":       name,
				"milliseconds": milliseconds,
			}).Debug("do action ")
			time.Sleep(time.Millisecond * time.Duration(milliseconds))
			return r
		}, nil
	case "delayToNextSlot":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			targetTime := common.TimeToSlot(slot + 1)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			return r
		}, nil
	case "delayToAfterNextSlot":
		afters := rand.Intn(10)
		if len(params) > 0 {
			afters = params[0]
		}
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			targetTime := common.TimeToSlot(slot + 1)
			targetTime += int64(afters)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			return r
		}, nil
	case "delayToNextNEpochStart":
		n := 1
		if len(params) > 0 {
			n = params[0]
		}
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {

			epoch := common.SlotToEpoch(slot)
			start := common.EpochStart(epoch + int64(n))
			targetTime := common.TimeToSlot(start)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "delayToNextNEpochEnd":
		n := 0
		if len(params) > 0 {
			n = params[0]
		}
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			epoch := common.SlotToEpoch(slot)
			end := common.EpochEnd(epoch + int64(n))
			targetTime := common.TimeToSlot(end)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"target": end,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "delayToNextNEpochHalf":
		n := 1
		if len(params) > 0 {
			n = params[0]
		}
		slotsPerEpoch := backend.GetSlotsPerEpoch()
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			epoch := common.SlotToEpoch(slot)
			start := common.EpochStart(epoch + int64(n))
			start += int64(slotsPerEpoch) / 2
			targetTime := common.TimeToSlot(start)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "delayToMilliTime":
		target := int64(0)
		if len(params) > 0 {
			target = int64(params[0])
		}
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			// parse milli timestamp to time.
			targetTime := time.Unix(int64(target)/1000, (int64(target)%1000)*1000000)
			interval := target - time.Now().UnixMilli()
			log.WithFields(log.Fields{
				"slot":     slot,
				"action":   name,
				"interval": interval,
			}).Debug("do action ")
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			select {
			case <-time.After(targetTime.Sub(time.Now())):
				if len(params) > 0 {
					r.Result = params[0]
				}
			}
			return r
		}, nil
	case "delayToEpochEnd":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			epoch := common.SlotToEpoch(slot)
			end := common.EpochEnd(epoch)
			targetTime := common.TimeToSlot(end)
			total := targetTime - time.Now().Unix()
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "delayHalfEpoch":
		slotsPerEpoch := backend.GetSlotsPerEpoch()
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			seconds := backend.GetIntervalPerSlot()
			if seconds == 0 {
				seconds = 12 // default 12 seconds
			}
			total := (seconds) * (slotsPerEpoch / 2)
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
				"total":  total,
			}).Debug("do action ")
			time.Sleep(time.Second * time.Duration(total))
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			if len(params) > 0 {
				r.Result = params[0]
			}
			return r
		}, nil
	case "packPooledAttest":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			epoch := common.SlotToEpoch(slot)
			last := epoch - 1
			if last < 0 {
				last = 0
			}
			minSlot := common.EpochStart(last)
			maxSlot := slot //common.EpochEnd(epoch)
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")

			if len(params) == 0 {
				return r
			}
			block, ok := params[0].(*ethpb.SignedBeaconBlockDeneb)
			if !ok {
				log.WithFields(log.Fields{
					"param": fmt.Sprintf("%T", params[0]),
				}).Error("invalid param type, require *ethpb.SignedBeaconBlockDeneb")
				r.Result = params[0]
				return r
			}

			attackerAttestations := make([]ethpb.Att, 0)
			pool := backend.GetAttestPool()
			for ns, atts := range pool {
				if int64(ns) < minSlot || int64(ns) > maxSlot {
					log.WithField("slot", ns).Debug("skip attestation at slot")
					continue
				} else {
					log.WithFields(log.Fields{
						"slot": ns,
						"atts": len(atts),
					}).Debug("pack attestation at slot")
				}
				for _, att := range atts {
					attackerAttestations = append(attackerAttestations, att)
				}
			}
			backend.ResetAttestPool(uint64(slot))
			allAtt := make([]ethpb.Att, 0)
			for _, att := range block.Block.Body.Attestations {
				allAtt = append(allAtt, att)
			}
			for _, att := range attackerAttestations {
				allAtt = append(allAtt, att)
			}
			{
				attsById := make(map[attestation.Id][]ethpb.Att, len(allAtt))
				for _, att := range allAtt {
					id, err := attestation.NewId(att, attestation.Data)
					if err != nil {
						log.WithField("att", att).Error("failed to create attestation ID")
						continue
					}
					attsById[id] = append(attsById[id], att)
				}

				for id, as := range attsById {
					as, err := attaggregation.Aggregate(as)
					if err != nil {
						log.WithField("id", id).Error("pack attestation failed")
						continue
					}
					attsById[id] = as
				}
				var attsForInclusion types.ProposerAtts
				attsForInclusion = make([]ethpb.Att, 0)
				for _, as := range attsById {
					attsForInclusion = append(attsForInclusion, as...)
				}

				deduped, err := attsForInclusion.Dedup()
				if err != nil {
					log.WithField("atts", attsForInclusion).Error("dedup attestation failed")
					return r
				}
				var sorted types.ProposerAtts
				sorted, err = deduped.Sort()
				if err != nil {
					log.WithError(err).Error("sort attestation failed")
				} else {
					atts := sorted.LimitToMaxAttestations()
					natts := make([]*ethpb.Attestation, 0)
					for _, att := range atts {
						if a, ok := att.(*ethpb.Attestation); ok {
							natts = append(natts, a)
						}
					}

					block.Block.Body.Attestations = natts
					log.WithFields(log.Fields{
						"att count": len(natts),
						"slot":      slot,
					}).Debug("finally pack attestation success")
				}
			}

			r.Result = block
			return r
		}, nil
	case "packCurrentEpochAttest":
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			epoch := common.SlotToEpoch(slot)
			duties, err := backend.GetProposeDuties(int(epoch))
			if err != nil {
				log.WithFields(log.Fields{
					"slot":   slot,
					"action": name,
				}).WithError(err).Error("get propose duties failed")
			} else {
				slots := make([]int64, 0)
				for _, duty := range duties {
					s, _ := strconv.Atoi(duty.Slot)
					if int64(s) < slot {
						slots = append(slots, int64(s))
					}
				}
				atts, err := backend.FetchHonestBlocksAttestations(slots)
				if err != nil {
					log.WithFields(log.Fields{
						"slot":   slot,
						"action": name,
					}).WithError(err).Error("fetch attestations failed")
				} else {
					// add fetched atts to pool.
					for _, att := range atts {
						log.WithFields(log.Fields{
							"attSlot": att.Data.Slot,
							"action":  name,
						}).Debug("fetch attestation from honest")
						backend.AddAttestToPool(uint64(att.Data.Slot), "", att)
					}
				}
			}

			minSlot := common.EpochStart(epoch)
			maxSlot := slot //common.EpochEnd(epoch)
			log.WithFields(log.Fields{
				"slot":   slot,
				"action": name,
			}).Debug("do action ")

			if len(params) == 0 {
				return r
			}
			block, ok := params[0].(*ethpb.SignedBeaconBlockDeneb)
			if !ok {
				log.WithFields(log.Fields{
					"param": fmt.Sprintf("%T", params[0]),
				}).Error("invalid param type, require *ethpb.SignedBeaconBlockDeneb")
				r.Result = params[0]
				return r
			}

			attackerAttestations := make([]ethpb.Att, 0)
			pool := backend.GetAttestPool()
			for ns, atts := range pool {
				if int64(ns) < minSlot || int64(ns) > maxSlot {
					log.WithField("slot", ns).Debug("skip attestation at slot")
					continue
				} else {
					log.WithFields(log.Fields{
						"slot": ns,
						"atts": len(atts),
					}).Debug("pack attestation at slot")
				}
				for _, att := range atts {
					attackerAttestations = append(attackerAttestations, att)
				}
			}
			backend.ResetAttestPool(uint64(slot))
			allAtt := make([]ethpb.Att, 0)
			for _, att := range block.Block.Body.Attestations {
				allAtt = append(allAtt, att)
			}
			for _, att := range attackerAttestations {
				allAtt = append(allAtt, att)
			}
			{
				attsById := make(map[attestation.Id][]ethpb.Att, len(allAtt))
				for _, att := range allAtt {
					id, err := attestation.NewId(att, attestation.Data)
					if err != nil {
						log.WithField("att", att).Error("failed to create attestation ID")
						continue
					}
					attsById[id] = append(attsById[id], att)
				}
				log.WithFields(log.Fields{
					"att count": len(attsById),
					"slot":      slot,
					"action":    name,
				}).Debug("before aggregate")

				for id, as := range attsById {
					as, err := attaggregation.Aggregate(as)
					if err != nil {
						log.WithField("id", id).Error("pack attestation failed")
						continue
					}
					attsById[id] = as
				}
				var attsForInclusion types.ProposerAtts
				attsForInclusion = make([]ethpb.Att, 0)
				for _, as := range attsById {
					attsForInclusion = append(attsForInclusion, as...)
				}

				log.WithFields(log.Fields{
					"att count": len(attsById),
					"slot":      slot,
					"action":    name,
				}).Debug("after aggregate")

				deduped, err := attsForInclusion.Dedup()
				if err != nil {
					log.WithField("atts", attsForInclusion).Error("dedup attestation failed")
					return r
				}
				log.WithFields(log.Fields{
					"att count": len(deduped),
					"slot":      slot,
					"action":    name,
				}).Debug("after dedup")

				var sorted types.ProposerAtts
				sorted, err = deduped.Sort()
				if err != nil {
					log.WithError(err).Error("sort attestation failed")
				} else {
					atts := sorted.LimitToMaxAttestations()
					natts := make([]*ethpb.Attestation, 0)
					for _, att := range atts {
						if a, ok := att.(*ethpb.Attestation); ok {
							natts = append(natts, a)
						}
					}

					block.Block.Body.Attestations = natts
					log.WithFields(log.Fields{
						"att count": len(natts),
						"slot":      slot,
					}).Info("finally pack attestation success")
				}
			}

			r.Result = block
			return r
		}, nil
	case "modifyAttestSource":
		if len(params) < 1 {
			log.WithField("action", actions).Error("need at least 1 param.")
			return nil, errors.New("invalid param")
		}
		newSourceSlot := params[0]
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			var attestation *ethpb.AttestationData
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			log.WithFields(log.Fields{
				"slot":          slot,
				"action":        name,
				"newSourceSlot": newSourceSlot,
			}).Debug("do action ")

			if len(params) > 0 {
				attestation = params[0].(*ethpb.AttestationData)
				if root, err := backend.GetSlotRoot(int64(newSourceSlot)); err == nil {
					attestation.Source.Root = common.FromHex(root)
					if r.Result, err = common.AttestationDataToBase64(attestation); err == nil {
						r.Cmd = types.CMD_UPDATE_STATE
					}
				}
			}

			return r
		}, nil
	case "modifyAttestTarget":
		if len(params) < 1 {
			log.WithField("action", actions).Error("need at least 1 param.")
			return nil, errors.New("invalid param")
		}
		newTargetSlot := params[0]
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			var attestation *ethpb.AttestationData
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			log.WithFields(log.Fields{
				"slot":          slot,
				"action":        name,
				"newTargetSlot": newTargetSlot,
			}).Debug("do action ")

			if len(params) > 0 {
				attestation = params[0].(*ethpb.AttestationData)
				if root, err := backend.GetSlotRoot(int64(newTargetSlot)); err == nil {
					attestation.Target.Root = common.FromHex(root)
					if r.Result, err = common.AttestationDataToBase64(attestation); err == nil {
						r.Cmd = types.CMD_UPDATE_STATE
					}
				}
			}

			return r
		}, nil
	case "modifyAttestHead":
		if len(params) < 1 {
			log.WithField("action", actions).Error("need at least 1 param.")
			return nil, errors.New("invalid param")
		}
		newHeadSlot := params[0]
		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			var attestation *ethpb.AttestationData
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}

			log.WithFields(log.Fields{
				"slot":        slot,
				"action":      name,
				"newHeadSlot": newHeadSlot,
			}).Debug("do action ")

			if len(params) > 0 {
				attestation = params[0].(*ethpb.AttestationData)
				if root, err := backend.GetSlotRoot(int64(newHeadSlot)); err == nil {
					attestation.BeaconBlockRoot = common.FromHex(root)
					if r.Result, err = common.AttestationDataToBase64(attestation); err == nil {
						r.Cmd = types.CMD_UPDATE_STATE
					}
				}
			}
			return r
		}, nil

	case "modifyParentRoot":
		if len(params) < 1 {
			// error.
			log.WithField("action", actions).Error("need at least 1 param.")
			return nil, errors.New("invalid param")
		}
		newSlot := params[0]

		return func(backend types.ServiceBackend, slot int64, pubkey string, params ...interface{}) plugins.PluginResponse {
			r := plugins.PluginResponse{
				Cmd: types.CMD_NULL,
			}
			log.WithFields(log.Fields{
				"slot":      slot,
				"action":    name,
				"newparent": newSlot,
			}).Debug("do action ")
			// get parent root by newSlot.
			newRoot, err := backend.GetSlotRoot(int64(newSlot))
			if err != nil {
				log.WithError(err).Error("get slot root failed")
				return r
			}

			// The Prysm parent-root hook decodes unprefixed hexadecimal.
			r.Result = strings.TrimPrefix(newRoot, "0x")
			return r
		}, nil
	default:
		log.WithField("name", name).Error("unknown function action name")
		return nil, errors.New(fmt.Sprintf("unknown function action name:%s", name))
	}
}

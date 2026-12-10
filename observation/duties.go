package observation

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/tsinghua-cel/attacker-service/types"
)

// Duties are accepted only if the node's head stays on the observation anchor
// while querying. Next-epoch proposer duties may legitimately be unavailable.
func (c *Collector) collectDuties(ctx context.Context, header Header, root string) (types.AISchedule, map[int]int64) {
	schedule := types.AISchedule{AnchorRoot: root, Opportunities: []types.AIDuty{}, Unavailable: []string{}}
	attesters := map[int]int64{}
	roles := map[int64][]string{}
	epoch := number(header.Slot) / int64(c.Chain.SlotsPerEpoch)
	for e := epoch; e <= epoch+1; e++ {
		var committees []committee
		suffix := fmt.Sprintf("/committees?epoch=%d", e)
		err := c.request(ctx, "/eth/v1/beacon/states/"+header.State+suffix, nil, &committees)
		if err != nil {
			err = c.request(ctx, "/eth/v1/beacon/states/"+header.Slot+suffix, nil, &committees)
		}
		if err != nil {
			schedule.Unavailable = append(schedule.Unavailable, fmt.Sprintf("attester duties epoch %d unavailable", e))
		} else {
			for _, cm := range committees {
				slot, err := strconv.ParseInt(cm.Slot, 10, 64)
				if err != nil || slot/int64(c.Chain.SlotsPerEpoch) != e {
					continue
				}
				for _, validator := range cm.Validators {
					index, err := strconv.Atoi(validator)
					if err != nil {
						continue
					}
					if e == epoch {
						attesters[index] = slot
					}
					if index == c.Index {
						roles[slot] = append(roles[slot], "attester")
					}
				}
			}
		}
		var proposers []struct {
			Slot  string `json:"slot"`
			Index string `json:"validator_index"`
		}
		if err := c.request(ctx, fmt.Sprintf("/eth/v1/validator/duties/proposer/%d", e), nil, &proposers); err != nil {
			schedule.Unavailable = append(schedule.Unavailable, fmt.Sprintf("proposer duties epoch %d unavailable", e))
		} else {
			for _, d := range proposers {
				slot, err := strconv.ParseInt(d.Slot, 10, 64)
				if err == nil && slot/int64(c.Chain.SlotsPerEpoch) == e && d.Index == strconv.Itoa(c.Index) {
					roles[slot] = append(roles[slot], "proposer")
				}
			}
		}
	}
	var current struct {
		Root string `json:"root"`
	}
	if c.request(ctx, "/eth/v1/beacon/headers/head", nil, &current) != nil || current.Root != root {
		schedule.Opportunities = []types.AIDuty{}
		schedule.Unavailable = append(schedule.Unavailable, "head changed during duty collection; retry with fresh observation")
		return schedule, map[int]int64{}
	}
	for slot, kinds := range roles {
		schedule.Opportunities = append(schedule.Opportunities, types.AIDuty{Slot: slot, Roles: kinds})
	}
	sort.Slice(schedule.Opportunities, func(i, j int) bool { return schedule.Opportunities[i].Slot < schedule.Opportunities[j].Slot })
	return schedule, attesters
}

// Finalized attestation rewards are separate from provisional current-epoch
// estimates. This endpoint does not represent full consensus or economic profit.
func (c *Collector) finalizedAttestations(ctx context.Context, finalizedEpoch int64) M {
	// Rewards for epoch E use participation through the end of E+1.
	// A finalized checkpoint at F only guarantees this for E <= F-2.
	epoch := finalizedEpoch - 2
	if epoch <= 0 {
		return M{"epoch": epoch, "available": false, "scope": "attestation rewards only"}
	}
	if c.finalizedRewards != nil && c.finalizedRewards["epoch"] == epoch {
		return c.finalizedRewards
	}
	var rewards struct {
		Total []M `json:"total_rewards"`
	}
	finalized, err := c.requestFinality(ctx, fmt.Sprintf("/eth/v1/beacon/rewards/attestations/%d", epoch), []string{}, &rewards)
	if err != nil || !finalized || len(rewards.Total) == 0 {
		return M{"epoch": epoch, "available": false, "scope": "attestation rewards only", "unavailable_reason": "reward API unavailable, empty, or not finalized"}
	}
	rows := []M{}
	for _, v := range rewards.Total {
		sum := int64(0)
		for _, key := range []string{"head", "source", "target", "inactivity"} {
			if value, ok := v[key].(string); ok {
				sum += number(value)
			}
		}
		v["net_gwei"] = str(sum)
		rows = append(rows, v)
	}
	c.finalizedRewards = M{"epoch": epoch, "finalized_checkpoint_epoch": finalizedEpoch, "api_finalized": true, "available": true, "scope": "finalized attestation rewards only; excludes proposer, sync and execution rewards", "unit": "gwei", "validators": rows}
	return c.finalizedRewards
}

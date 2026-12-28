// Package observation collects root-anchored data from one assigned beacon node.
package observation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/attestantio/go-eth2-client/spec/deneb"
	ssz "github.com/ferranbt/fastssz"
	"github.com/tsinghua-cel/attacker-service/types"
)

type M = map[string]interface{}
type Header struct {
	Slot     string `json:"slot"`
	Proposer string `json:"proposer_index"`
	Parent   string `json:"parent_root"`
	State    string `json:"state_root"`
}
type Block struct {
	Message struct {
		Header
		Body struct {
			Attestations  []json.RawMessage `json:"attestations"`
			SyncAggregate struct {
				Bits string `json:"sync_committee_bits"`
			} `json:"sync_aggregate"`
		} `json:"body"`
	} `json:"message"`
}
type Validator struct {
	Effective  string `json:"effective_balance"`
	Activation string `json:"activation_epoch"`
	Exit       string `json:"exit_epoch"`
	Slashed    bool   `json:"slashed"`
	Pubkey     string `json:"pubkey"`
}
type State struct {
	Slot          string      `json:"slot"`
	Balances      []string    `json:"balances"`
	Validators    []Validator `json:"validators"`
	Participation []string    `json:"current_epoch_participation"`
	Finalized     struct {
		Epoch string `json:"epoch"`
		Root  string `json:"root"`
	} `json:"finalized_checkpoint"`
}
type credit struct {
	Header         Header
	Proposer, Sync int64
	All            map[int][2]int64
}
type Collector struct {
	BaseURL, NodeID  string
	Index            int
	Chain            types.ChainBaseInfo
	Client           *http.Client
	mu               sync.RWMutex
	receipts         map[string]types.BlockReceipt
	order            []string
	snapshot         json.RawMessage
	credits          map[string]credit // accessed only by Collect's single worker
	spec             map[string]string
	stateBySlot      bool
	votes            map[string][]M
	blocks           map[string]Block
	samples          map[int64]M
	behaviors        []types.AIBehavior
	attesterSlots    map[int]int64
	finalizedRewards M
}

func New(base, node string, index int, chain types.ChainBaseInfo) *Collector {
	return &Collector{BaseURL: strings.TrimRight(base, "/"), NodeID: node, Index: index, Chain: chain, Client: &http.Client{Timeout: 8 * time.Second}, receipts: map[string]types.BlockReceipt{}, credits: map[string]credit{}, votes: map[string][]M{}, blocks: map[string]Block{}, samples: map[int64]M{}}
}
func (c *Collector) Record(r types.BlockReceipt) error {
	root := strings.TrimPrefix(r.BlockRoot, "0x")
	if len(root) != 64 {
		return errors.New("invalid block root")
	}
	if _, ok := new(big.Int).SetString(root, 16); !ok {
		return errors.New("invalid block root")
	}
	if r.ReceivedAtUnixNano <= 0 || r.ReceivedAtUnixNano > time.Now().Add(time.Minute).UnixNano() {
		return errors.New("invalid receipt timestamp")
	}
	if r.Source != "gossip" && r.Source != "block_processing" {
		return errors.New("invalid receipt source")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.receipts[r.BlockRoot]; ok {
		if old.ReceivedAtUnixNano <= r.ReceivedAtUnixNano {
			return nil
		}
	} else {
		c.order = append(c.order, r.BlockRoot)
	}
	c.receipts[r.BlockRoot] = r
	if len(c.order) > 4096 {
		delete(c.receipts, c.order[0])
		c.order = c.order[1:]
	}
	return nil
}
func (c *Collector) Snapshot() json.RawMessage {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return append(json.RawMessage(nil), c.snapshot...)
}
func (c *Collector) request(ctx context.Context, path string, body interface{}, out interface{}) error {
	_, err := c.requestFinality(ctx, path, body, out)
	return err
}
func (c *Collector) requestFinality(ctx context.Context, path string, body interface{}, out interface{}) (bool, error) {
	method := http.MethodGet
	var payload []byte
	if body != nil {
		method = http.MethodPost
		payload, _ = json.Marshal(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Client.Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, fmt.Errorf("%s: HTTP %d", path, resp.StatusCode)
	}
	var envelope struct {
		Data      json.RawMessage `json:"data"`
		Finalized bool            `json:"finalized"`
	}
	if err = json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&envelope); err != nil {
		return false, err
	}
	return envelope.Finalized, json.Unmarshal(envelope.Data, out)
}
func number(s string) int64 { n, _ := strconv.ParseInt(s, 10, 64); return n }
func str(n int64) string    { return strconv.FormatInt(n, 10) }

// EstimateAttestation estimates the current epoch's eventual attester net reward
// if participation stopped changing now. Missing source/target flags are provisional
// penalties, not already incurred losses. It deliberately declines inactivity leaks.
func EstimateAttestation(s State, index int, epoch int64, spec map[string]string) (M, error) {
	if index < 0 || index >= len(s.Validators) || len(s.Participation) != len(s.Validators) {
		return nil, errors.New("validator participation unavailable")
	}
	inc, factor, denominator := number(spec["EFFECTIVE_BALANCE_INCREMENT"]), number(spec["BASE_REWARD_FACTOR"]), number(spec["WEIGHT_DENOMINATOR"])
	if inc <= 0 || factor <= 0 || denominator <= 0 {
		return nil, errors.New("reward constants unavailable")
	}
	if epoch-number(s.Finalized.Epoch)-1 > number(spec["MIN_EPOCHS_TO_INACTIVITY_PENALTY"]) {
		return nil, errors.New("inactivity leak: ordinary reward estimate unavailable")
	}
	active := func(v Validator) bool {
		return number(v.Activation) <= epoch && (v.Exit == "18446744073709551615" || epoch < number(v.Exit))
	}
	if !active(s.Validators[index]) || s.Validators[index].Slashed {
		return nil, errors.New("own validator inactive or slashed")
	}
	total := int64(0)
	participating := [3]int64{}
	for i, v := range s.Validators {
		if !active(v) {
			continue
		}
		b := number(v.Effective)
		total += b
		if !v.Slashed {
			for f := 0; f < 3; f++ {
				if number(s.Participation[i])&(1<<f) != 0 {
					participating[f] += b
				}
			}
		}
	}
	if total < inc {
		total = inc
	}
	sqrt := new(big.Int).Sqrt(big.NewInt(total)).Int64()
	base := number(s.Validators[index].Effective) / inc * (inc * factor / sqrt)
	weights := []int64{number(spec["TIMELY_SOURCE_WEIGHT"]), number(spec["TIMELY_TARGET_WEIGHT"]), number(spec["TIMELY_HEAD_WEIGHT"])}
	names := []string{"source", "target", "head"}
	components := M{}
	net := int64(0)
	for f, w := range weights {
		if w <= 0 {
			return nil, errors.New("participation weights unavailable")
		}
		value := int64(0)
		present := number(s.Participation[index])&(1<<f) != 0
		if present {
			bal := participating[f]
			if bal < inc {
				bal = inc
			}
			n := new(big.Int).Mul(big.NewInt(base*w), big.NewInt(bal/inc))
			value = n.Div(n, big.NewInt((total/inc)*denominator)).Int64()
		} else if f != 2 {
			value = -(base * w / denominator)
		}
		components[names[f]] = M{"included": present, "estimated_net_gwei": str(value)}
		net += value
	}
	return M{"epoch": epoch, "net_gwei": str(net), "components": components, "method": "Altair participation flags at anchored head; net if epoch ended now", "provisional": true, "note": "Future inclusions and participation can change both rewards and missing-vote penalties; not yet credited."}, nil
}

func (c *Collector) blockCredit(ctx context.Context, root string) (credit, error) {
	if v, ok := c.credits[root]; ok {
		return v, nil
	}
	b, err := c.getBlock(ctx, root)
	if err != nil {
		return credit{}, err
	}
	v := credit{Header: b.Message.Header, All: map[int][2]int64{}}
	// The synthetic genesis block has no proposer or sync rewards.
	if v.Header.Slot == "0" {
		c.credits[root] = v
		return v, nil
	}
	{
		var reward struct {
			Total string `json:"total"`
		}
		if err := c.request(ctx, "/eth/v1/beacon/rewards/blocks/"+root, nil, &reward); err != nil {
			return credit{}, err
		}
		idx := int(number(v.Header.Proposer))
		v.All[idx] = [2]int64{number(reward.Total), 0}
		if idx == c.Index {
			v.Proposer = number(reward.Total)
		}
	}
	var syncRewards []struct {
		Index  string `json:"validator_index"`
		Reward string `json:"reward"`
	}
	if err := c.request(ctx, "/eth/v1/beacon/rewards/sync_committee/"+root, []string{}, &syncRewards); err != nil {
		return credit{}, err
	}
	for _, r := range syncRewards {
		idx := int(number(r.Index))
		pair := v.All[idx]
		pair[1] += number(r.Reward)
		v.All[idx] = pair
		if number(r.Index) == int64(c.Index) {
			v.Sync += number(r.Reward)
		}
	}
	c.credits[root] = v
	return v, nil
}

func (c *Collector) Collect(ctx context.Context) json.RawMessage {
	return c.collectOnce(ctx, true)
}

func (c *Collector) collectOnce(ctx context.Context, allowRetry bool) json.RawMessage {
	started := time.Now().UTC()
	warnings := []string{}
	out := M{"schema_version": "2.0", "observed_at": started.Format(time.RFC3339Nano), "node_id": c.NodeID, "validator_index": c.Index, "chain": M{"seconds_per_slot": c.Chain.SecondsPerSlot, "slots_per_epoch": c.Chain.SlotsPerEpoch, "genesis_time": c.Chain.GenesisTime}, "latest_block": nil, "earnings": nil}
	var h struct {
		Root   string `json:"root"`
		Header struct {
			Message Header `json:"message"`
		} `json:"header"`
	}
	if err := c.request(ctx, "/eth/v1/beacon/headers/head", nil, &h); err != nil {
		warnings = append(warnings, err.Error())
		return c.publish(out, warnings)
	}
	slot := number(h.Header.Message.Slot)
	epoch := slot / int64(c.Chain.SlotsPerEpoch)
	out["head_slot"] = slot
	out["head_epoch"] = epoch
	out["head_root"] = h.Root
	out["state_root"] = h.Header.Message.State
	block := M{"slot": slot, "root": h.Root, "proposer_index": h.Header.Message.Proposer, "parent_root": h.Header.Message.Parent, "node_receipt": nil, "attestations": nil}
	c.mu.RLock()
	receipt, found := c.receipts[h.Root]
	c.mu.RUnlock()
	if found && receipt.Slot == uint64(slot) {
		block["node_receipt"] = M{"received_at": time.Unix(0, receipt.ReceivedAtUnixNano).UTC().Format(time.RFC3339Nano), "received_at_unix_nano": str(receipt.ReceivedAtUnixNano), "source": receipt.Source, "since_slot_start_ms": float64(receipt.ReceivedAtUnixNano-time.Unix(c.Chain.GenesisTime+slot*int64(c.Chain.SecondsPerSlot), 0).UnixNano()) / 1e6}
	} else {
		warnings = append(warnings, "node receipt missing for anchored block; poll time is not a substitute")
	}
	b, err := c.getBlock(ctx, h.Root)
	if err != nil {
		warnings = append(warnings, err.Error())
	} else {
		block["attestations"] = b.Message.Body.Attestations
		block["attestation_count"] = len(b.Message.Body.Attestations)
	}
	out["latest_block"] = block
	if c.spec == nil {
		var spec map[string]string
		if err := c.request(ctx, "/eth/v1/config/spec", nil, &spec); err != nil {
			warnings = append(warnings, err.Error())
		} else {
			c.spec = spec
		}
	}
	var state State
	if err := c.anchoredState(ctx, h.Header.Message, &state); err != nil {
		warnings = append(warnings, err.Error())
	} else if c.Index < 0 || c.Index >= len(state.Balances) || c.Index >= len(state.Validators) {
		warnings = append(warnings, "own validator absent in anchored state")
	} else {
		schedule, slots := c.collectDuties(ctx, h.Header.Message, h.Root)
		if allowRetry && len(schedule.Opportunities) == 0 && slices.Contains(schedule.Unavailable, "head changed during duty collection; retry with fresh observation") && ctx.Err() == nil {
			return c.collectOnce(ctx, false)
		}
		c.attesterSlots = slots
		out["self_duties"] = schedule
		out["finalized_attestation_rewards"] = c.finalizedAttestations(ctx, number(state.Finalized.Epoch))
		earnings := M{"unit": "gwei", "validator_index": c.Index, "balance_gwei": state.Balances[c.Index], "effective_balance_gwei": state.Validators[c.Index].Effective, "current_epoch": epoch, "attestation_estimate": nil, "credited_current_epoch": nil, "estimated_current_epoch_consensus_net_gwei": nil, "excludes": []string{"execution-layer fees/MEV", "deposits and withdrawals", "slashing rewards and penalties outside proposer reward endpoint"}}
		out["finalized_checkpoint"] = state.Finalized
		estimate, err := EstimateAttestation(state, c.Index, epoch, c.spec)
		if err != nil {
			warnings = append(warnings, err.Error())
		} else {
			earnings["attestation_estimate"] = estimate
		}
		root := h.Root
		proposer, syncReward := int64(0), int64(0)
		allCredits := map[int][2]int64{}
		complete := true
		for n := 0; n < c.Chain.SlotsPerEpoch; n++ {
			v, e := c.blockCredit(ctx, root)
			if e != nil {
				warnings = append(warnings, e.Error())
				complete = false
				break
			}
			if number(v.Header.Slot)/int64(c.Chain.SlotsPerEpoch) != epoch {
				break
			}
			for idx, pair := range v.All {
				total := allCredits[idx]
				total[0] += pair[0]
				total[1] += pair[1]
				allCredits[idx] = total
			}
			proposer += v.Proposer
			syncReward += v.Sync
			if number(v.Header.Slot)%int64(c.Chain.SlotsPerEpoch) == 0 {
				break
			}
			root = v.Header.Parent
		}
		if complete {
			earnings["credited_current_epoch"] = M{"proposer_gwei": str(proposer), "sync_committee_net_gwei": str(syncReward), "method": "sum of per-block reward API results along anchored ancestry"}
			if estimate != nil {
				earnings["estimated_current_epoch_consensus_net_gwei"] = str(proposer + syncReward + number(estimate["net_gwei"].(string)))
			}
		}
		out["earnings"] = earnings
		out["validator_earnings"] = c.allEarnings(state, epoch, allCredits, complete)
	}
	// Keep only a bounded recent reward cache, including alternative roots after reorgs.
	if len(c.credits) > 4*c.Chain.SlotsPerEpoch {
		for root, v := range c.credits {
			if number(v.Header.Slot) < slot-int64(2*c.Chain.SlotsPerEpoch) {
				delete(c.credits, root)
			}
		}
	}
	c.enrichHistory(ctx, out, h.Root, time.Now().UTC())
	return c.publish(out, warnings)
}
func (c *Collector) publish(out M, warnings []string) json.RawMessage {
	out["warnings"] = warnings
	out["collection_completed_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	data, _ := json.Marshal(out)
	c.mu.Lock()
	c.snapshot = data
	c.mu.Unlock()
	return data
}

// Prysm v5's state-root lookup only searches historical state_roots and cannot
// resolve the current post-state. A slot lookup is safe only after SSZ verification.
func (c *Collector) anchoredState(ctx context.Context, header Header, out *State) error {
	if !c.stateBySlot {
		if err := c.request(ctx, "/eth/v2/debug/beacon/states/"+header.State, nil, out); err == nil {
			return nil
		}
	}
	var raw json.RawMessage
	if err := c.request(ctx, "/eth/v2/debug/beacon/states/"+header.Slot, nil, &raw); err != nil {
		return err
	}
	var state deneb.BeaconState
	if err := json.Unmarshal(raw, &state); err != nil {
		return fmt.Errorf("decode Deneb state: %w", err)
	}
	limit := number(c.spec["EPOCHS_PER_ETH1_VOTING_PERIOD"]) * int64(c.Chain.SlotsPerEpoch)
	if limit <= 0 || limit > 2048 || int64(len(state.ETH1DataVotes)) > limit {
		return errors.New("unsupported ETH1 voting period for Deneb state verification")
	}
	hasher := ssz.NewHasher()
	if err := state.HashTreeRootWith(votingPeriodHasher{HashWalker: hasher, limit: uint64(limit)}); err != nil {
		return err
	}
	root, err := hasher.HashRoot()
	if err != nil {
		return fmt.Errorf("hash Deneb state: %w", err)
	}
	if fmt.Sprintf("0x%x", root) != header.State {
		return errors.New("state changed during collection: SSZ root differs from anchored header")
	}
	c.stateBySlot = true
	return json.Unmarshal(raw, out)
}

// The generated Deneb SSZ implementation fixes ETH1DataVotes at the mainnet
// 32*64 limit. The experiment changes SLOTS_PER_EPOCH to 16; field 9 must use
// that chain's actual 16*64 list limit. Other mainnet preset limits are unchanged.
type votingPeriodHasher struct {
	ssz.HashWalker
	limit uint64
}

func (h votingPeriodHasher) MerkleizeWithMixin(index int, num, limit uint64) {
	if index == 9*32 && limit == 2048 {
		limit = h.limit
	}
	h.HashWalker.MerkleizeWithMixin(index, num, limit)
}

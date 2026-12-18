package aiselfish

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/tsinghua-cel/attacker-service/types"
)

// Decode only fields needed for the model, accounting and decision feedback.
// json.Number accepts decimal strings from the Beacon API as well as integers.
type observedSlot struct {
	Slot     int64              `json:"slot"`
	Blocks   []observedBlock    `json:"blocks"`
	Events   []types.AIBehavior `json:"self_behavior"`
	Earnings *earningsSample    `json:"earnings"`
}

type observedBlock struct {
	ID        string      `json:"-"`
	Root      string      `json:"root"`
	Parent    string      `json:"parent_root"`
	Proposer  json.Number `json:"proposer_index"`
	Canonical *bool       `json:"canonical_at_observation"`
	Receipt   *struct {
		MS     any    `json:"since_slot_start_ms"`
		Source string `json:"source"`
	} `json:"node_receipt"`
	Sync struct {
		Available bool `json:"available"`
		Signed    int  `json:"signed_positions"`
		Total     int  `json:"total_positions"`
	} `json:"sync_aggregate"`
	Votes       []observedVote `json:"votes"`
	Unavailable string         `json:"unavailable_reason"`
}

type checkpoint struct {
	Epoch json.Number `json:"epoch"`
	Root  string      `json:"root"`
}

type observedVote struct {
	Slot        *int64      `json:"vote_slot"`
	Committee   json.Number `json:"committee_index"`
	Validators  []int       `json:"attesting_validator_indices"`
	Head        string      `json:"head_root"`
	Source      checkpoint  `json:"source"`
	Target      checkpoint  `json:"target"`
	Unavailable string      `json:"unavailable_reason"`
}

type rootLabels map[string]string

// Extend the alphabet after #z so even large fork sets get unique IDs.
func forkSuffix(index int) string {
	if index < 26 {
		return string(rune('a' + index))
	}
	return forkSuffix(index/26-1) + forkSuffix(index%26)
}

// Sort the decoded copy, never the disk observation. Assign all block IDs
// before resolving references, including votes for competing blocks.
func blockIDs(slots []observedSlot) rootLabels {
	labels := rootLabels{}
	for _, s := range slots {
		slices.SortStableFunc(s.Blocks, func(a, b observedBlock) int {
			if a.canonical() != b.canonical() {
				if a.canonical() {
					return -1
				}
				return 1
			}
			return strings.Compare(strings.ToLower(a.Root), strings.ToLower(b.Root))
		})
		fork := 0
		for i := range s.Blocks {
			b := &s.Blocks[i]
			b.ID = strconv.FormatInt(s.Slot, 10)
			if !b.canonical() {
				b.ID += "#" + forkSuffix(fork)
				fork++
			}
			if b.Root != "" {
				labels[strings.ToLower(b.Root)] = b.ID
			}
		}
	}
	return labels
}

func (b observedBlock) canonical() bool { return b.Canonical != nil && *b.Canonical }

func (labels rootLabels) id(root string) string {
	root = strings.ToLower(root)
	if id, ok := labels[root]; ok {
		return id
	}
	// A fixed prefix must not depend on other roots in the current window.
	return root[:min(10, len(root))]
}

func (labels rootLabels) checkpoint(c checkpoint) any {
	if c.Epoch == "" || c.Root == "" {
		return nil
	}
	return c.Epoch.String() + ":" + labels.id(c.Root)
}

// Merge only known memberships within a single block, in first-seen order.
// A failed decode must stay distinct from a known (possibly empty) set.
func (labels rootLabels) votes(raw []observedVote) [][]any {
	if raw == nil {
		return nil
	}
	type key struct {
		slot           int64
		committee      json.Number
		head           string
		source, target checkpoint
	}
	groups := make(map[key]int, len(raw))
	votes := make([]observedVote, 0, len(raw))
	for _, v := range raw {
		if v.Slot != nil && v.Validators != nil && v.Unavailable == "" {
			k := key{*v.Slot, v.Committee, v.Head, v.Source, v.Target}
			if i, ok := groups[k]; ok {
				votes[i].Validators = append(votes[i].Validators, v.Validators...)
				continue
			}
			groups[k] = len(votes)
			v.Validators = slices.Clone(v.Validators)
		}
		votes = append(votes, v)
	}
	rows := make([][]any, 0, len(votes))
	for _, v := range votes {
		if v.Slot != nil && v.Validators != nil && v.Unavailable == "" {
			slices.Sort(v.Validators)
			v.Validators = slices.Compact(v.Validators)
		}
		row := []any{v.Slot, integer(v.Committee), v.Validators, labels.id(v.Head), labels.checkpoint(v.Source), labels.checkpoint(v.Target)}
		if v.Unavailable != "" {
			row = append(row, v.Unavailable)
		}
		rows = append(rows, row)
	}
	return rows
}

func integer(value json.Number) any {
	n, err := value.Int64()
	if err != nil {
		return nil
	}
	return n
}

type modelSlot struct {
	Slot    int64        `json:"slot"`
	Blocks  []modelBlock `json:"blocks"`
	Rewards *slotRewards `json:"rewards,omitempty"`
}

type modelBlock struct {
	ID        string  `json:"id"`
	Parent    string  `json:"parent"`
	Proposer  any     `json:"proposer"`
	Canonical *bool   `json:"canon"`
	Sync      *string `json:"sync"`
	Votes     [][]any `json:"votes"`
}

func (labels rootLabels) block(b observedBlock) modelBlock {
	out := modelBlock{ID: b.ID, Parent: labels.id(b.Parent), Proposer: integer(b.Proposer), Canonical: b.Canonical, Votes: labels.votes(b.Votes)}
	if b.Sync.Available {
		sync := fmt.Sprintf("%d/%d", b.Sync.Signed, b.Sync.Total)
		out.Sync = &sync
	}
	return out
}

type receiptTable struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

func receiptColumns(mev *mevCredits) []string {
	columns := []string{"slot", "id", "proposer", "ms", "src"}
	if mev != nil && !mev.blind {
		columns = append(columns, "el_mev")
	}
	return columns
}

func (in *decisionInput) addReceipt(slot int64, b observedBlock, mev *mevCredits) bool {
	var ms, source any
	if b.Receipt != nil {
		if value, ok := b.Receipt.MS.(float64); ok {
			ms = math.Round(value*10) / 10
		}
		switch b.Receipt.Source {
		case "gossip":
			source = "g"
		case "block_processing":
			source = "b"
		}
	}
	proposer := integer(b.Proposer)
	row := []any{slot, b.ID, proposer, ms, source}
	if mev != nil {
		var credit any
		if in.RewardView == "all" || proposer == int64(in.Self) {
			credit = mev.creditBlock(slot, b)
		}
		if !mev.blind {
			row = append(row, credit)
		}
	}
	in.LocalReceipts.Rows = append(in.LocalReceipts.Rows, row)
	return ms != nil
}

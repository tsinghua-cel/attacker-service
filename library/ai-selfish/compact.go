package aiselfish

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"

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

// Compare sorted neighbors so every occurrence, including a checkpoint that
// collides with a parent, gets the same shortest unambiguous prefix.
type rootLabels map[string]string

func shortRoots(slots []observedSlot) rootLabels {
	labels := rootLabels{}
	for _, s := range slots {
		for _, b := range s.Blocks {
			labels[b.Root] = ""
			labels[b.Parent] = ""
			for _, v := range b.Votes {
				labels[v.Head] = ""
				labels[v.Source.Root] = ""
				labels[v.Target.Root] = ""
			}
		}
	}
	roots := slices.Sorted(maps.Keys(labels))
	for i, r := range roots {
		n := min(10, len(r))
		for _, other := range roots[max(0, i-1):min(len(roots), i+2)] {
			if other == r {
				continue
			}
			for n < len(r) && n <= len(other) && r[:n] == other[:n] {
				n++
			}
		}
		labels[r] = r[:n]
	}
	return labels
}

func (labels rootLabels) checkpoint(c checkpoint) any {
	if c.Epoch == "" || c.Root == "" {
		return nil
	}
	return c.Epoch.String() + ":" + labels[c.Root]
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
		row := []any{v.Slot, integer(v.Committee), v.Validators, labels[v.Head], labels.checkpoint(v.Source), labels.checkpoint(v.Target)}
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
	Slot   int64              `json:"slot"`
	Blocks []map[string]any   `json:"blocks"`
	Events []types.AIBehavior `json:"self_behavior,omitempty"`
}

func (labels rootLabels) block(slot int64, b observedBlock, mev *mevCredits) map[string]any {
	out := map[string]any{
		"root": labels[b.Root], "parent": labels[b.Parent],
		"proposer": integer(b.Proposer), "canon": b.Canonical,
		"receipt_ms": nil, "sync": nil, "votes": labels.votes(b.Votes),
	}
	if b.Unavailable != "" {
		out["unavailable_reason"] = b.Unavailable
	}
	if b.Receipt != nil {
		if ms, ok := b.Receipt.MS.(float64); ok {
			out["receipt_ms"] = math.Round(ms*10) / 10
		}
		if b.Receipt.Source != "" {
			out["receipt_src"] = b.Receipt.Source
		}
	}
	if b.Sync.Available {
		out["sync"] = fmt.Sprintf("%d/%d", b.Sync.Signed, b.Sync.Total)
	}
	if mev != nil {
		out["el_mev_gwei"] = mev.creditBlock(slot, b)
	}
	return out
}

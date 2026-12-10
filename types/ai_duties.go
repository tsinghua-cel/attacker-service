package types

// AIDuty is an opportunity for this validator, derived from the assigned node.
type AIDuty struct {
	Slot  int64    `json:"slot"`
	Roles []string `json:"roles"`
}

type AISchedule struct {
	AnchorRoot    string   `json:"anchor_root"`
	Opportunities []AIDuty `json:"opportunities"`
	Unavailable   []string `json:"unavailable"`
}

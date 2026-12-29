package aiselfish

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/tsinghua-cel/attacker-service/types"
)

//go:embed prompt.txt
var policyPrompt string

//go:embed protocol.txt
var protocolPrompt string

func allowMSDelay() bool {
	enabled, _ := strconv.ParseBool(os.Getenv("AI_ALLOW_MS_DELAY"))
	return enabled
}

const defaultMaxAttestWaitMS = 3500

func maxAttestWaitForSlot(secondsPerSlot int64) int64 {
	if secondsPerSlot <= 0 {
		return defaultMaxAttestWaitMS
	}
	limit := secondsPerSlot*1000*2/3 - 500
	if limit < 500 {
		return 500
	}
	return limit
}

func allowAttestWait() bool {
	enabled, _ := strconv.ParseBool(os.Getenv("AI_ALLOW_ATTEST_GET_DATA"))
	return enabled && os.Getenv("AI_ATTESTER_MODE") != "default"
}

func blindMEV() bool {
	enabled, _ := strconv.ParseBool(os.Getenv("AI_EL_MEV_BLIND"))
	return enabled && slotSetting("AI_EL_MEV_RATE_GWEI_PER_MS") > 0
}

func systemPrompt() string { return systemPromptFor(defaultMaxAttestWaitMS) }

func systemPromptFor(maxWaitMS int64) string {
	if maxWaitMS <= 0 {
		maxWaitMS = defaultMaxAttestWaitMS
	}
	prompt := strings.TrimSpace(policyPrompt) + "\n\n" + strings.TrimSpace(protocolPrompt)
	if allowMSDelay() {
		prompt += "\n- 本轮 available_actions 已启用 delayWithMilliSecond:N，可在列出的 Hook 相对等待 N 毫秒，覆盖默认动作说明。"
	}
	if blindMEV() {
		prompt = strings.ReplaceAll(prompt, "，启用时追加 el_mev", "")
		prompt = strings.ReplaceAll(prompt, "仅列共识变化", "列出收益变化")
	} else if slotSetting("AI_EL_MEV_RATE_GWEI_PER_MS") > 0 {
		prompt += "\n- 本轮 est 含 el_mev（本窗口同 epoch 内 canonical 区块已知的 local_receipts.el_mev 之和）。"
	}
	if allowAttestWait() {
		prompt += fmt.Sprintf("\n- 本轮已启用 AttestBeforeGetData（确定投票对象前执行）的 waitForBlockMS:N：在默认 1/3 槽截止后最多额外等块 N 毫秒（0..%d），当槽区块成为本地 head 时立即唤醒并采用最新链头；其余 Attest* Hook 仍在确定投票对象之后执行。", maxWaitMS)
	}
	return prompt
}

const sharedContextMarker = "\n\n共享基准上下文（只读观察数据，不改变以上规则与输出格式）：\n"

type sharedContext struct {
	SchemaVersion     string          `json:"schema_version"`
	RewardView        string          `json:"reward_view"`
	ExecutionMode     string          `json:"execution_mode"`
	MemoryScope       string          `json:"memory_scope"`
	Network           json.RawMessage `json:"network"`
	ActionRules       map[string]any  `json:"action_rules"`
	PrevEpochEarnings *epochTable     `json:"prev_epoch_earnings,omitempty"`
	PrevEpochBlocks   []modelSlot     `json:"prev_epoch_blocks"`
}

type dynamicInput struct {
	CurEpochBlocks  []modelSlot            `json:"cur_epoch_blocks"`
	OlderBlocks     []modelSlot            `json:"older_blocks,omitempty"`
	Finalized       json.RawMessage        `json:"finalized_attestation_rewards,omitempty"`
	EpochEarnings   []epochTable           `json:"epoch_earnings"`
	SelfSlotRewards [][]any                `json:"self_slot_rewards,omitempty"`
	SelfFinalized   json.RawMessage        `json:"self_finalized_attestation_rewards,omitempty"`
	LocalReceipts   receiptTable           `json:"local_receipts"`
	SelfBehavior    [][]any                `json:"self_behavior,omitempty"`
	Self            int                    `json:"self_validator_index"`
	Level           int                    `json:"strategy_level"`
	History         [][]any                `json:"decision_history,omitempty"`
	Available       map[string]any         `json:"available_actions"`
	DataQuality     coverage               `json:"data_quality"`
	SelfDuties      types.AISchedule       `json:"self_duties"`
	TargetDuty      types.AIDuty           `json:"target_duty"`
	Current         int64                  `json:"current_slot"`
	Target          int64                  `json:"target_slot"`
	RequestID       string                 `json:"request_id"`
	Timing          map[string]interface{} `json:"timing"`
}

// Embedding keeps the journal and audit input flat and complete.
type decisionInput struct {
	sharedContext
	dynamicInput
	KnownRoots      map[int64]string `json:"-"`
	MaxDelay        int64            `json:"-"`
	MaxAttestWaitMS int64            `json:"-"`
}

func (input decisionInput) attestWaitLimit() int64 {
	if input.MaxAttestWaitMS > 0 {
		return input.MaxAttestWaitMS
	}
	return defaultMaxAttestWaitMS
}

func (input decisionInput) messages() (system string, user, merged json.RawMessage, err error) {
	maxWait := input.attestWaitLimit()
	system = systemPromptFor(maxWait)
	if input.RewardView == "self_only" {
		system += "\n- reward_view=self_only：本轮仅提供自身收益。"
	}
	input.ActionRules = actionCatalog(input.MaxDelay, maxWait)
	input.Available = dutyCatalog(input.KnownRoots, input.TargetDuty)
	shared, err := json.Marshal(input.sharedContext)
	if err != nil {
		return "", nil, nil, err
	}
	user, err = json.Marshal(input.dynamicInput)
	if err != nil {
		return "", nil, nil, err
	}
	merged, err = json.Marshal(input)
	return system + sharedContextMarker + string(shared), user, merged, err
}

var hookActions = map[string][]string{
	"AttestBeforeSign":      {"null", "delayWithSecond", "modifyAttestHead", "modifyAttestSource", "modifyAttestTarget"},
	"AttestAfterSign":       {"null", "delayWithSecond", "storeSignedAttest", "addAttestToPool"},
	"AttestBeforePropose":   {"null", "delayWithSecond", "return"},
	"AttestBeforeBroadCast": {"null", "delayWithSecond"},
	"BlockBeforeSign":       {"null", "delayWithSecond", "packPooledAttest"},
	"BlockBeforePropose":    {"null", "delayWithSecond", "return"},
	"BlockBeforeBroadCast":  {"null", "delayWithSecond"},
	"BlockGetNewParentRoot": {"null", "modifyParentRoot"},
}

func allowedHooks(ms bool) map[string][]string {
	hooks := make(map[string][]string, len(hookActions)+1)
	proposer := os.Getenv("AI_PROPOSER_MODE") != "default"
	attester := os.Getenv("AI_ATTESTER_MODE") != "default"
	if allowAttestWait() {
		hooks[string(types.AttestBeforeGetData)] = []string{"null", "waitForBlockMS"}
	}
	for hook, actions := range hookActions {
		if (!proposer && strings.HasPrefix(hook, "Block")) || (!attester && strings.HasPrefix(hook, "Attest")) {
			continue
		}
		if ms && slices.Contains(actions, "delayWithSecond") {
			actions = append(slices.Clone(actions), "delayWithMilliSecond")
		}
		hooks[hook] = actions
	}
	return hooks
}

func actionCatalog(maxDelay int64, maxWaitMS ...int64) map[string]any {
	maxWait := int64(defaultMaxAttestWaitMS)
	if len(maxWaitMS) > 0 && maxWaitMS[0] > 0 {
		maxWait = maxWaitMS[0]
	}
	ms := allowMSDelay()
	catalog := map[string]interface{}{
		"hooks":           allowedHooks(ms),
		"delayWithSecond": map[string]interface{}{"parameter": "N: integer seconds, relative wait at hook; waits across hooks accumulate", "min": 0, "max": maxDelay},
		"root_selectors":  map[string]interface{}{"parameter": "S: observed canonical absolute slot, resolved again at execution", "checkpoint_note": "modifyAttestSource/Target changes root only, not epoch"},
	}
	if ms {
		catalog["delayWithMilliSecond"] = map[string]interface{}{"parameter": "N: integer milliseconds, relative wait at hook; waits across hooks accumulate", "min": 0, "max": maxDelay * 1000}
	}
	if allowAttestWait() {
		catalog["waitForBlockMS"] = map[string]any{"parameter": "N: maximum extra milliseconds after the default 1/3-slot deadline; wake immediately when the current slot block becomes head", "min": 0, "max": maxWait}
	}
	return catalog
}

func hasHookDuty(hook string, duty types.AIDuty) bool {
	return strings.HasPrefix(hook, "Attest") && hasRole(duty.Roles, "attester") ||
		strings.HasPrefix(hook, "Block") && hasRole(duty.Roles, "proposer")
}

func dutyCatalog(roots map[int64]string, duty types.AIDuty) map[string]any {
	hooks := map[string]bool{}
	for hook := range allowedHooks(allowMSDelay()) {
		if hasHookDuty(hook, duty) {
			hooks[hook] = true
		}
	}
	slots := slices.Sorted(maps.Keys(roots))
	if slots == nil {
		slots = []int64{}
	}
	return map[string]any{"hooks": hooks, "root_selectors": map[string]any{"observed_slots": slots}}
}

func parseStrategy(content string, input decisionInput) (types.Strategy, error) {
	var result struct {
		UID   string `json:"uid"`
		Slots []struct {
			Slot    string            `json:"slot"`
			Level   *int              `json:"level"`
			Actions map[string]string `json:"actions"`
		} `json:"slots"`
		Validators []struct {
			Index *int   `json:"validator_index"`
			Start *int64 `json:"attacker_start_slot"`
			End   *int64 `json:"attacker_end_slot"`
		} `json:"validator"`
	}
	d := json.NewDecoder(strings.NewReader(content))
	d.DisallowUnknownFields()
	if err := d.Decode(&result); err != nil {
		return types.Strategy{}, err
	}
	if err := d.Decode(new(interface{})); err != io.EOF {
		return types.Strategy{}, errors.New("trailing response data")
	}
	if result.UID != input.RequestID || result.UID == "" || len(result.Slots) != 1 || len(result.Validators) != 1 {
		return types.Strategy{}, errors.New("response must echo request_id with exactly one slot and one validator")
	}
	rule, v := result.Slots[0], result.Validators[0]
	if rule.Slot != strconv.FormatInt(input.Target, 10) || rule.Level == nil || *rule.Level != input.Level || rule.Actions == nil {
		return types.Strategy{}, errors.New("target slot, level or actions missing/mismatched")
	}
	if v.Index == nil || *v.Index != input.Self || v.Start == nil || v.End == nil || *v.Start != input.Target || *v.End != input.Target {
		return types.Strategy{}, errors.New("validator scope must be self at the single target slot")
	}
	hooks := allowedHooks(allowMSDelay())
	for hook, action := range rule.Actions {
		if (len(input.TargetDuty.Roles) > 0 || hook == string(types.AttestBeforeGetData)) && !hasHookDuty(hook, input.TargetDuty) {
			return types.Strategy{}, errors.New("hook has no corresponding target duty")
		}

		parts := strings.Split(action, ":")
		if !slices.Contains(hooks[hook], parts[0]) {
			return types.Strategy{}, fmt.Errorf("unsupported hook/action pair: %s", hook)
		}
		delay := parts[0] == "delayWithSecond" || parts[0] == "delayWithMilliSecond" || parts[0] == "waitForBlockMS"
		if delay || strings.HasPrefix(parts[0], "modify") {
			if len(parts) != 2 {
				return types.Strategy{}, errors.New("action requires one explicit integer parameter")
			}
			n, err := strconv.ParseInt(parts[1], 10, 64)
			if err != nil || n < 0 || strconv.FormatInt(n, 10) != parts[1] {
				return types.Strategy{}, errors.New("invalid action parameter")
			}
			if delay {
				limit := input.MaxDelay
				switch parts[0] {
				case "delayWithMilliSecond":
					limit *= 1000
				case "waitForBlockMS":
					limit = input.attestWaitLimit()
				}
				if n > limit {
					return types.Strategy{}, errors.New("delay exceeds advertised bound")
				}
			} else {
				if _, ok := input.KnownRoots[n]; !ok || n > input.Current {
					return types.Strategy{}, errors.New("root selector references unknown or future block slot")
				}
			}
		} else if len(parts) != 1 {
			return types.Strategy{}, errors.New("unexpected action parameter")
		}
	}
	return types.Strategy{Uid: result.UID, Category: "ai-selfish", Slots: []types.SlotStrategy{{Slot: rule.Slot, Level: *rule.Level, Actions: rule.Actions}}, Validators: []types.ValidatorStrategy{{ValidatorIndex: *v.Index, AttackerStartSlot: int(*v.Start), AttackerEndSlot: int(*v.End)}}}, nil
}

// A slot selector may resolve differently after a reorg. Refuse a now-unseen
// root instead of silently executing a decision against different input data.
func checkSelectedRoots(s types.Strategy, input decisionInput, backend types.ServiceBackend) error {
	for _, action := range s.Slots[0].Actions {
		p := strings.Split(action, ":")
		if !strings.HasPrefix(p[0], "modify") {
			continue
		}
		slot, _ := strconv.ParseInt(p[1], 10, 64)
		root, err := backend.GetSlotRoot(slot)
		if err != nil || !strings.EqualFold(strings.TrimPrefix(root, "0x"), strings.TrimPrefix(input.KnownRoots[slot], "0x")) {
			return errors.New("selected root is no longer queryable or changed since observation")
		}
	}
	return nil
}

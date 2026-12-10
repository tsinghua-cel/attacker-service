package aiattack

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/tsinghua-cel/attacker-service/types"
)

//go:embed prompt.txt
var prompt string

func parseStrategy(content string, start, end, seconds int64) (types.Strategy, error) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "```json") && strings.HasSuffix(content, "```") {
		content = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(content, "```json"), "```"))
	}
	var result struct {
		Slots *[]types.SlotStrategy `json:"slots"`
	}
	d := json.NewDecoder(strings.NewReader(content))
	d.DisallowUnknownFields()
	if err := d.Decode(&result); err != nil {
		return types.Strategy{}, err
	}
	if err := d.Decode(new(interface{})); err != io.EOF {
		return types.Strategy{}, errors.New("trailing response data")
	}
	if result.Slots == nil || int64(len(*result.Slots)) > end-start+1 {
		return types.Strategy{}, errors.New("missing or excessive slots")
	}
	seen := map[int64]bool{}
	for _, s := range *result.Slots {
		slot, err := strconv.ParseInt(s.Slot, 10, 64)
		if err != nil || slot < start || slot > end || seen[slot] {
			return types.Strategy{}, errors.New("invalid, duplicate or out-of-window slot")
		}
		seen[slot] = true
		if s.Level < 0 || s.Level > 100 {
			return types.Strategy{}, errors.New("level must be 0..100")
		}
		for hook, action := range s.Actions {
			if !types.CheckActionPointExist(hook) {
				return types.Strategy{}, fmt.Errorf("unsupported hook %s", hook)
			}
			parts := strings.Split(action, ":")
			valid := false
			switch parts[0] {
			case "null", "return", "continue", "abort", "skip", "delayToNextSlot":
				valid = len(parts) == 1
			case "delayWithSecond", "delayWithMilliSecond":
				if len(parts) == 2 {
					n, e := strconv.ParseInt(parts[1], 10, 64)
					limit := 2 * seconds
					if parts[0] == "delayWithMilliSecond" {
						limit *= 1000
					}
					valid = e == nil && n >= 0 && n <= limit
				}
			case "addAttestToPool", "storeSignedAttest":
				valid = len(parts) == 1 && hook == "AttestAfterSign"
			case "packPooledAttest":
				valid = len(parts) == 1 && hook == "BlockBeforeSign"
			}
			if !valid {
				return types.Strategy{}, fmt.Errorf("unsupported action for %s", hook)
			}
		}
	}
	return types.Strategy{Uid: uuid.NewString(), Category: "ai", Slots: *result.Slots}, nil
}

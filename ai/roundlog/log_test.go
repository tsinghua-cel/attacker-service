package roundlog

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsinghua-cel/attacker-service/ai/compatible"
	"github.com/tsinghua-cel/attacker-service/types"
)

func TestAppendPreservesRoundsAndExactModelMessages(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "logs", "node-01.jsonl")
	t.Setenv("AI_ROUND_LOG_FILE", path)
	t.Setenv("AI_NODE_ID", "node-01")
	cfg := compatible.Config{Model: "test-model", APIKey: "secret-never-persist", MaxTokens: 4096, TokenLimitField: "max_completion_tokens", ReasoningEffort: "low"}
	input := json.RawMessage(`{"request_id":"round-1","recent_slots":[]}`)
	for _, output := range []string{"{\"actions\":{}}", "invalid\nmodel output"} {
		if err := Append(cfg, "system\nprompt", input, output, types.Strategy{}, types.AIStatus{State: "error", Error: "rejected"}, "ai-selfish", 0, time.Now(), 125); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), cfg.APIKey) {
		t.Fatal("credential persisted")
	}
	scanner := bufio.NewScanner(strings.NewReader(string(data)))
	count := 0
	for scanner.Scan() {
		var record Record
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatal(err)
		}
		expected, _ := cfg.RequestBody("system\nprompt", input)
		if string(record.Request) != string(expected) || record.AgentID != "node-01" || record.ElapsedMS != 125 || record.Status.Error != "rejected" {
			t.Fatalf("incorrect record: %+v", record)
		}
		count++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("got %d rounds", count)
	}
	info, _ := os.Stat(path)
	if info.Mode().Perm() != 0600 {
		t.Fatal("wrong permissions")
	}
}

package compatible

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCompatibleRequestAndFailures(t *testing.T) {
	secret := "test-token"
	for _, test := range []struct {
		name, reply string
		code        int
		wantError   bool
	}{
		{"success", `{"choices":[{"message":{"content":"{\"slots\":[]}"},"finish_reason":"stop"}]}`, 200, false},
		{"empty", `{"choices":[]}`, 200, true},
		{"truncated", `{"choices":[{"message":{"content":"partial"},"finish_reason":"length"}]}`, 200, true},
		{"unauthorized", secret, 401, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+secret {
					t.Error("wrong endpoint or authentication")
				}
				var req struct {
					Model    string
					Messages []struct{ Role, Content string }
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Model != "chosen-later" || len(req.Messages) != 2 || !json.Valid([]byte(req.Messages[1].Content)) {
					t.Error("invalid wire request")
				}
				w.WriteHeader(test.code)
				w.Write([]byte(test.reply))
			}))
			defer srv.Close()
			c := Config{BaseURL: srv.URL + "/v1", APIKey: secret, Model: "chosen-later", Timeout: time.Second, MaxTokens: 100}
			got, err := c.Complete(context.Background(), "system", json.RawMessage(`{"node_id":"01"}`))
			if (err != nil) != test.wantError {
				t.Fatalf("got %q, %v", got, err)
			}
			if err != nil && strings.Contains(err.Error(), secret) {
				t.Fatal("secret leaked")
			}
		})
	}
}
func TestEnvironmentAliases(t *testing.T) {
	for _, name := range []string{"AI_BASE_URL", "AI_API_KEY", "AI_TOKEN", "AI_MODEL", "OPENAI_BASE_URL", "OPENAI_API_KEY", "LLM_MODEL"} {
		t.Setenv(name, "")
	}
	if FromEnv().Validate() == nil {
		t.Fatal("missing configuration accepted")
	}
	t.Setenv("AI_BASE_URL", "http://localhost:1234/v1")
	t.Setenv("AI_TOKEN", "bearer")
	t.Setenv("AI_MODEL", "anything")
	c := FromEnv()
	if c.Validate() != nil || c.APIKey != "bearer" {
		t.Fatal("generic config rejected")
	}
	t.Setenv("AI_API_KEY", "preferred")
	if FromEnv().APIKey != "preferred" {
		t.Fatal("key precedence")
	}
}

func TestModernAndLegacyTokenLimits(t *testing.T) {
	for _, field := range []string{"", "max_tokens", "max_completion_tokens"} {
		t.Run(field, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload map[string]interface{}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Error(err)
				}
				expected := field
				if expected == "" {
					expected = "max_tokens"
				}
				other := "max_tokens"
				if expected == other {
					other = "max_completion_tokens"
				}
				if payload[expected] != float64(4096) || payload[other] != nil {
					t.Error("wrong token limit wire field")
				}
				if field == "max_completion_tokens" {
					if payload["reasoning_effort"] != "low" {
						t.Error("reasoning setting missing")
					}
				} else if payload["reasoning_effort"] != nil {
					t.Error("unexpected provider parameter")
				}
				w.Write([]byte(`{"choices":[{"message":{"content":"{}"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()
			cfg := Config{BaseURL: srv.URL, Model: "selected-model", Timeout: time.Second, MaxTokens: 4096, TokenLimitField: field}
			if field == "max_completion_tokens" {
				cfg.ReasoningEffort = "low"
			}
			if _, err := cfg.Complete(context.Background(), "system", json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Setenv("AI_TOKEN_LIMIT_FIELD", "max_completion_tokens")
	t.Setenv("AI_REASONING_EFFORT", "low")
	if cfg := FromEnv(); cfg.TokenLimitField != "max_completion_tokens" || cfg.ReasoningEffort != "low" {
		t.Fatal("new environment settings missing")
	}
	if (Config{BaseURL: "http://localhost", Model: "m", TokenLimitField: "messages"}).Validate() == nil {
		t.Fatal("invalid field accepted")
	}
}

func TestPromptCacheKeyAndUsage(t *testing.T) {
	for _, tc := range []struct {
		name, key, finish, usage string
		want                     *Usage
	}{
		{"legacy", "", "stop", "", nil},
		{"cache", "shared", "stop", `,"usage":{"prompt_tokens":2048,"completion_tokens":100,"total_tokens":2148,"prompt_tokens_details":{"cached_tokens":1536},"completion_tokens_details":{"reasoning_tokens":40}}`, &Usage{PromptTokens: 2048, CompletionTokens: 100, TotalTokens: 2148, CachedTokens: 1536, ReasoningTokens: 40}},
		{"truncated", "shared", "length", `,"usage":{"prompt_tokens":100,"completion_tokens":50,"total_tokens":150}`, &Usage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AI_PROMPT_CACHE_KEY", " "+tc.key+" ")
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]any
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				if key, ok := body["prompt_cache_key"]; ok != (tc.key != "") || ok && key != tc.key {
					t.Error(body)
				}
				w.Write([]byte(`{"choices":[{"message":{"content":"text"},"finish_reason":"` + tc.finish + `"}]` + tc.usage + `}`))
			}))
			defer srv.Close()
			cfg := FromEnv()
			cfg.BaseURL, cfg.Model = srv.URL, "mock"
			got, usage, err := cfg.CompleteWithUsage(context.Background(), "system", json.RawMessage(`{}`))
			if (err != nil) != (tc.finish == "length") || got != "text" || (usage == nil) != (tc.want == nil) || usage != nil && *usage != *tc.want {
				t.Fatalf("%q %+v %v", got, usage, err)
			}
		})
	}
}

func TestPromptCacheRetention(t *testing.T) {
	c := Config{BaseURL: "https://api.openai.com/v1", Model: "gpt-6.1-sol", PromptCacheKey: "k1", PromptCacheRetention: "24h"}
	if err := c.Validate(); err != nil {
		t.Fatalf("expected valid 24h retention, got %v", err)
	}
	raw, err := c.RequestBody("sys", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("RequestBody error: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if body["prompt_cache_retention"] != "24h" || body["prompt_cache_key"] != "k1" {
		t.Fatalf("unexpected cache fields: %#v", body)
	}
	bad := Config{BaseURL: "https://api.openai.com/v1", Model: "gpt-6.1-sol", PromptCacheRetention: "7d"}
	if err := bad.Validate(); err == nil {
		t.Fatalf("expected invalid retention to fail validation")
	}
}

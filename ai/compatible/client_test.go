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
			c := Config{srv.URL + "/v1", secret, "chosen-later", time.Second, 100}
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

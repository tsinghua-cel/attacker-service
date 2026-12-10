// Package compatible implements the provider-neutral OpenAI Chat Completions wire format.
package compatible

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	BaseURL         string
	APIKey          string
	Model           string
	Timeout         time.Duration
	MaxTokens       int
	TokenLimitField string
	ReasoningEffort string
}

func first(names ...string) string {
	for _, n := range names {
		if v := strings.TrimSpace(os.Getenv(n)); v != "" {
			return v
		}
	}
	return ""
}

func FromEnv() Config {
	c := Config{BaseURL: first("AI_BASE_URL", "OPENAI_BASE_URL"), APIKey: first("AI_API_KEY", "AI_TOKEN", "OPENAI_API_KEY"), Model: first("AI_MODEL", "LLM_MODEL"), Timeout: 45 * time.Second, MaxTokens: 2048, TokenLimitField: first("AI_TOKEN_LIMIT_FIELD"), ReasoningEffort: first("AI_REASONING_EFFORT")}
	if n, err := strconv.Atoi(os.Getenv("AI_REQUEST_TIMEOUT_SECONDS")); err == nil && n > 0 && n <= 300 {
		c.Timeout = time.Duration(n) * time.Second
	}
	if n, err := strconv.Atoi(os.Getenv("AI_MAX_TOKENS")); err == nil && n > 0 && n <= 32768 {
		c.MaxTokens = n
	}
	return c
}

func (c Config) Validate() error {
	if c.TokenLimitField != "" && c.TokenLimitField != "max_tokens" && c.TokenLimitField != "max_completion_tokens" {
		return errors.New("AI_TOKEN_LIMIT_FIELD must be max_tokens or max_completion_tokens")
	}
	if c.ReasoningEffort != "" {
		switch c.ReasoningEffort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		default:
			return errors.New("invalid AI_REASONING_EFFORT")
		}
	}
	if c.BaseURL == "" || c.Model == "" {
		return errors.New("AI_BASE_URL and AI_MODEL are required")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("AI_BASE_URL must be an HTTP(S) URL without credentials, query or fragment")
	}
	return nil
}

// RequestBody returns the exact JSON sent to the model, without authentication headers.
func (c Config) RequestBody(system string, input json.RawMessage) (json.RawMessage, error) {
	field := c.TokenLimitField
	if field == "" {
		field = "max_tokens"
	}
	payload := map[string]interface{}{"model": c.Model, "messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": string(input)}}, field: c.MaxTokens, "stream": false}
	if c.ReasoningEffort != "" {
		payload["reasoning_effort"] = c.ReasoningEffort
	}
	return json.Marshal(payload)
}

func (c Config) Complete(ctx context.Context, system string, input json.RawMessage) (string, error) {
	if err := c.Validate(); err != nil {
		return "", err
	}
	endpoint := strings.TrimRight(c.BaseURL, "/")
	if !strings.HasSuffix(endpoint, "/chat/completions") {
		endpoint += "/chat/completions"
	}
	body, err := c.RequestBody(system, input)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", errors.New("cannot construct AI request")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}
	client := &http.Client{Timeout: c.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errors.New("AI transport failed or timed out")
	}
	defer resp.Body.Close()
	// Do not echo provider bodies: they may contain credentials or the full prompt.
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("AI endpoint returned HTTP %d", resp.StatusCode)
	}
	var result struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&result); err != nil {
		return "", errors.New("invalid AI response JSON")
	}
	if len(result.Choices) == 0 || strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		return "", errors.New("AI response has no message content")
	}
	if result.Choices[0].FinishReason == "length" {
		return result.Choices[0].Message.Content, errors.New("AI response exceeded token limit")
	}
	return result.Choices[0].Message.Content, nil
}

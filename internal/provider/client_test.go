package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Rohan-Dora/RCode/internal/config"
)

func TestResolveCacheFormat(t *testing.T) {
	if got := ResolveCacheFormat("auto", "anthropic/claude-sonnet-4"); got != "anthropic" {
		t.Fatalf("got %q", got)
	}
	if got := ResolveCacheFormat("auto", "qwen/qwen3-coder"); got != "alibaba" {
		t.Fatalf("got %q", got)
	}
	if got := ResolveCacheFormat("auto", "deepseek/deepseek-chat"); got != "none" {
		t.Fatalf("got %q", got)
	}
	if got := ResolveCacheFormat("anthropic", "custom/model"); got != "anthropic" {
		t.Fatalf("got %q", got)
	}
	if got := ResolveCacheFormat("none", "anthropic/claude-sonnet-4"); got != "none" {
		t.Fatalf("got %q", got)
	}
}

func TestParseSSEStreamToolCallsAndCacheUsage(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"reasoning_content":"let me check"}}]}`,
		`data: {"choices":[{"delta":{"content":"Hi "}}]}`,
		`data: {"choices":[{"delta":{"content":"there"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read","arguments":"{\"path\":"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":1000,"completion_tokens":200,"total_tokens":1200,"prompt_tokens_details":{"cached_tokens":750},"completion_tokens_details":{"reasoning_tokens":80}}}`,
		`data: [DONE]`,
		``,
	}, "\n")

	var streamed strings.Builder
	res, err := parseSSEStream(strings.NewReader(sse), StreamCallbacks{
		OnText: func(d string) { streamed.WriteString(d) },
	})
	if err != nil {
		t.Fatalf("parse error: %v", err)
	}
	if res.Content != "Hi there" || streamed.String() != "Hi there" {
		t.Fatalf("unexpected content: %q / %q", res.Content, streamed.String())
	}
	if res.Reasoning != "let me check" {
		t.Fatalf("unexpected reasoning: %q", res.Reasoning)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Function.Name != "read" || res.ToolCalls[0].Function.Arguments != `{"path":"a.go"}` {
		t.Fatalf("unexpected tool calls: %+v", res.ToolCalls)
	}
	if res.Usage.InputTokens != 1000 || res.Usage.CachedTokens != 750 || res.Usage.ReasoningTokens != 80 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}

func TestAdaptiveFallbackOn400(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		if n == 1 {
			if _, ok := parsed["prompt_cache_key"]; !ok {
				t.Errorf("expected prompt_cache_key on first request")
			}
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"unknown field prompt_cache_key"}`))
			return
		}
		if _, ok := parsed["prompt_cache_key"]; ok {
			t.Errorf("expected prompt_cache_key removed on retry")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\ndata: [DONE]\n"))
	}))
	defer srv.Close()

	sendKey := true
	client := NewClient()
	res, err := client.StreamChat(context.Background(), Request{
		Provider:  config.ProviderConfig{BaseURL: srv.URL, APIKey: "test-key", SendCacheKey: &sendKey},
		Model:     config.ModelConfig{ID: "deepseek/deepseek-chat", Provider: "test"},
		SessionID: "ses-123",
		System:    "sys",
		Messages:  []WireMessage{{Role: "user", Content: "hi"}},
	}, StreamCallbacks{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Content != "ok" || calls.Load() != 2 {
		t.Fatalf("expected ok in 2 calls, got %q (%d)", res.Content, calls.Load())
	}
}

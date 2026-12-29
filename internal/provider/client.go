package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rohan-Dora/RCode/internal/config"
)

type CacheControl struct {
	Type string `json:"type"`
}

type ContentPart struct {
	Type         string        `json:"type"`
	Text         string        `json:"text"`
	CacheControl *CacheControl `json:"cache_control,omitempty"`
}

type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

type WireMessage struct {
	Role       string     `json:"role"`
	Content    any        `json:"content,omitempty"` // string or []ContentPart
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

type ToolFunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type ToolDef struct {
	Type         string          `json:"type"`
	Function     ToolFunctionDef `json:"function"`
	CacheControl *CacheControl   `json:"cache_control,omitempty"`
}

type Usage struct {
	InputTokens      int
	CachedTokens     int
	CacheWriteTokens int
	OutputTokens     int
	ReasoningTokens  int
	TotalTokens      int
	ReportedCostUSD  float64
	HasReportedCost  bool
}

type StreamResult struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
	Usage        Usage
}

type StreamCallbacks struct {
	OnText      func(delta string)
	OnReasoning func(delta string)
	OnToolStart func(index int, name string)
}

type Request struct {
	Provider    config.ProviderConfig
	Model       config.ModelConfig
	SessionID   string
	System      string
	Messages    []WireMessage
	Tools       []ToolDef
	MaxTokens   int
	Temperature *float64
}

type caps struct {
	noCacheControl         bool
	noCacheKey             bool
	noStreamUsage          bool
	noReasoningEffort      bool
	useMaxCompletionTokens bool
}

type Client struct {
	http  *http.Client
	mu    sync.Mutex
	flags map[string]*caps
}

func NewClient() *Client {
	return &Client{
		http:  newTermuxHTTPClient(),
		flags: map[string]*caps{},
	}
}

// LoadCertPool adds Termux & custom CA bundles on top of system certs so HTTPS works across Android 7-16.
func LoadCertPool() *x509.CertPool {
	pool, err := x509.SystemCertPool()
	if err != nil || pool == nil {
		pool = x509.NewCertPool()
	}
	candidates := []string{
		os.Getenv("SSL_CERT_FILE"),
		"/data/data/com.termux/files/usr/etc/tls/cert.pem",
	}
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		candidates = append(candidates, filepath.Join(prefix, "etc", "tls", "cert.pem"))
	}
	seen := map[string]bool{}
	for _, p := range candidates {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if pem, err := os.ReadFile(p); err == nil {
			pool.AppendCertsFromPEM(pem)
		}
	}
	return pool
}

func readNameservers() []string {
	paths := []string{"/etc/resolv.conf"}
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		paths = append([]string{filepath.Join(prefix, "etc", "resolv.conf")}, paths...)
	}
	paths = append(paths, "/data/data/com.termux/files/usr/etc/resolv.conf")
	var servers []string
	seen := map[string]bool{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "nameserver ") {
				addr := strings.TrimSpace(strings.TrimPrefix(line, "nameserver "))
				if addr != "" && !seen[addr] {
					seen[addr] = true
					if !strings.Contains(addr, ":") {
						addr += ":53"
					} else if !strings.HasPrefix(addr, "[") {
						addr = "[" + addr + "]:53"
					}
					servers = append(servers, addr)
				}
			}
		}
	}
	if len(servers) == 0 {
		return []string{"1.1.1.1:53", "8.8.8.8:53"}
	}
	return servers
}

func newTermuxHTTPClient() *http.Client {
	baseDialer := &net.Dialer{
		Timeout:   20 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	dialContext := func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := baseDialer.DialContext(ctx, network, addr)
		if err == nil {
			return conn, nil
		}
		// Fallback for Termux environments where bionic/etc DNS fails.
		var dnsErr *net.DNSError
		if !errors.As(err, &dnsErr) {
			return nil, err
		}
		host, port, splitErr := net.SplitHostPort(addr)
		if splitErr != nil {
			return nil, err
		}
		servers := readNameservers()
		for _, ns := range servers {
			r := &net.Resolver{
				PreferGo: true,
				Dial: func(dctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{Timeout: 4 * time.Second}).DialContext(dctx, "udp", ns)
				},
			}
			ips, lookupErr := r.LookupHost(ctx, host)
			if lookupErr != nil || len(ips) == 0 {
				continue
			}
			for _, ip := range ips {
				if c, dErr := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip, port)); dErr == nil {
					return c, nil
				}
			}
		}
		return nil, err
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          10,
			IdleConnTimeout:       60 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 90 * time.Second,
			TLSClientConfig: &tls.Config{
				RootCAs:    LoadCertPool(),
				MinVersion: tls.VersionTLS12,
			},
		},
	}
}

func (c *Client) capFor(req Request) *caps {
	key := req.Provider.BaseURL + "|" + req.Model.ID
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.flags[key]; ok {
		return f
	}
	f := &caps{}
	c.flags[key] = f
	return f
}

// ResolveCacheFormat decides whether to attach inline cache_control markers.
func ResolveCacheFormat(configured, modelID string) string {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "anthropic":
		return "anthropic"
	case "alibaba":
		return "alibaba"
	case "none":
		return "none"
	default: // auto
		id := strings.ToLower(modelID)
		id = strings.TrimPrefix(id, "~")
		if strings.Contains(id, "claude") || strings.HasPrefix(id, "anthropic/") {
			return "anthropic"
		}
		if strings.Contains(id, "qwen") || strings.HasPrefix(id, "alibaba/qwen") {
			return "alibaba"
		}
		return "none"
	}
}

func promptCacheKey(sessionID string) string {
	r := []rune(sessionID)
	if len(r) <= 64 {
		return sessionID
	}
	return string(r[:64])
}

func markLastTextContent(msg *WireMessage) bool {
	if msg.Role == "system" || msg.Role == "user" || msg.Role == "tool" {
		switch v := msg.Content.(type) {
		case string:
			if v == "" {
				return false
			}
			msg.Content = []ContentPart{{Type: "text", Text: v, CacheControl: &CacheControl{Type: "ephemeral"}}}
			return true
		case []ContentPart:
			for i := len(v) - 1; i >= 0; i-- {
				if v[i].Type == "text" {
					v[i].CacheControl = &CacheControl{Type: "ephemeral"}
					msg.Content = v
					return true
				}
			}
		}
	}
	return false
}

func buildBody(req Request, f *caps) ([]byte, string) {
	cacheFmt := ResolveCacheFormat(req.Provider.EffectiveCacheFormat(), req.Model.ID)
	if f.noCacheControl {
		cacheFmt = "none"
	}

	msgs := make([]WireMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		sys := WireMessage{Role: "system", Content: req.System}
		if cacheFmt == "anthropic" || cacheFmt == "alibaba" {
			sys.Content = []ContentPart{{Type: "text", Text: req.System, CacheControl: &CacheControl{Type: "ephemeral"}}}
		}
		msgs = append(msgs, sys)
	}
	for _, m := range req.Messages {
		cp := m
		if parts, ok := m.Content.([]ContentPart); ok {
			p := make([]ContentPart, len(parts))
			copy(p, parts)
			cp.Content = p
		}
		msgs = append(msgs, cp)
	}
	// Conversation-tail breakpoint keeps recent history reusable across tool steps.
	if (cacheFmt == "anthropic" || cacheFmt == "alibaba") && len(msgs) > 1 {
		for i := len(msgs) - 1; i >= 1; i-- {
			if markLastTextContent(&msgs[i]) {
				break
			}
		}
	}

	var tools []ToolDef
	if len(req.Tools) > 0 {
		tools = make([]ToolDef, len(req.Tools))
		copy(tools, req.Tools)
		if cacheFmt == "anthropic" {
			tools[len(tools)-1].CacheControl = &CacheControl{Type: "ephemeral"}
		}
	}

	body := map[string]any{
		"model":    req.Model.ID,
		"messages": msgs,
		"stream":   true,
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if req.Provider.ShouldIncludeUsage() && !f.noStreamUsage {
		body["stream_options"] = map[string]any{"include_usage": true}
	}
	if req.MaxTokens > 0 {
		if f.useMaxCompletionTokens {
			body["max_completion_tokens"] = req.MaxTokens
		} else {
			body["max_tokens"] = req.MaxTokens
		}
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.Model.ReasoningEffort != "" && !f.noReasoningEffort {
		body["reasoning_effort"] = req.Model.ReasoningEffort
	}
	if req.Provider.ShouldSendCacheKey() && req.SessionID != "" && !f.noCacheKey {
		body["prompt_cache_key"] = promptCacheKey(req.SessionID)
	}
	b, _ := json.Marshal(body)
	return b, cacheFmt
}

func endpointURL(baseURL, path string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	return b + path
}

func (c *Client) StreamChat(ctx context.Context, req Request, cb StreamCallbacks) (StreamResult, error) {
	apiKey := config.ResolveAPIKey(req.Provider)
	if apiKey == "" {
		envName := req.Provider.APIKeyEnv
		if envName == "" {
			envName = "VELONA_API_KEY"
		}
		return StreamResult{}, fmt.Errorf("missing API key: set %s or run /setup", envName)
	}
	f := c.capFor(req)
	url := endpointURL(req.Provider.BaseURL, "/chat/completions")

	for attempt := 0; attempt < 5; attempt++ {
		payload, cacheFmt := buildBody(req, f)
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return StreamResult{}, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		httpReq.Header.Set("User-Agent", "RCode/"+config.Version)
		if req.SessionID != "" {
			httpReq.Header.Set("X-Session-Id", req.SessionID)
			httpReq.Header.Set("x-session-affinity", req.SessionID)
		}
		for k, v := range req.Provider.Headers {
			httpReq.Header.Set(k, v)
		}

		resp, err := c.http.Do(httpReq)
		if err != nil {
			return StreamResult{}, err
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			defer resp.Body.Close()
			return parseSSEStream(resp.Body, cb)
		}

		errBodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		errBody := strings.TrimSpace(string(errBodyBytes))
		low := strings.ToLower(errBody)

		// Adaptive fallback for gateways that reject optional fields on some models.
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity {
			changed := false
			c.mu.Lock()
			if !f.noCacheControl && cacheFmt != "none" && strings.Contains(low, "cache_control") {
				f.noCacheControl = true
				changed = true
			} else if !f.noCacheKey && strings.Contains(low, "prompt_cache_key") {
				f.noCacheKey = true
				changed = true
			} else if !f.noStreamUsage && strings.Contains(low, "stream_options") {
				f.noStreamUsage = true
				changed = true
			} else if !f.noReasoningEffort && strings.Contains(low, "reasoning_effort") {
				f.noReasoningEffort = true
				changed = true
			} else if !f.useMaxCompletionTokens && strings.Contains(low, "max_tokens") && strings.Contains(low, "max_completion_tokens") {
				f.useMaxCompletionTokens = true
				changed = true
			}
			c.mu.Unlock()
			if changed {
				continue
			}
		}
		return StreamResult{}, formatHTTPError(resp.StatusCode, errBody, req.Provider.BaseURL)
	}
	return StreamResult{}, errors.New("request failed after compatibility retries")
}

func formatHTTPError(status int, body, baseURL string) error {
	short := body
	if len(short) > 300 {
		short = short[:300] + "..."
	}
	switch status {
	case 401:
		return fmt.Errorf("HTTP 401 unauthorized — check API key (/setup): %s", short)
	case 402:
		hint := ""
		if strings.Contains(strings.ToLower(baseURL), "velona") {
			hint = " (top up at velona.in)"
		}
		return fmt.Errorf("HTTP 402 insufficient balance%s: %s", hint, short)
	case 404:
		return fmt.Errorf("HTTP 404 model or endpoint not found (%s): %s", baseURL, short)
	case 429:
		return fmt.Errorf("HTTP 429 rate limited: %s", short)
	default:
		return fmt.Errorf("HTTP %d: %s", status, short)
	}
}

type sseFrame struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ReasoningText    string `json:"reasoning_text"`
			ToolCalls        []struct {
				Index    *int   `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *rawUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Code    any    `json:"code"`
	} `json:"error"`
}

type rawUsage struct {
	PromptTokens            *int     `json:"prompt_tokens"`
	CompletionTokens        *int     `json:"completion_tokens"`
	TotalTokens             *int     `json:"total_tokens"`
	PromptCacheHitTokens    *int     `json:"prompt_cache_hit_tokens"`
	CachedTokens            *int     `json:"cached_tokens"`
	CacheReadInputTokens    *int     `json:"cache_read_input_tokens"`
	CacheCreatedInputTokens *int     `json:"cache_created_input_tokens"`
	ReasoningTokens         *int     `json:"reasoning_tokens"`
	Cost                    *float64 `json:"cost"`
	PromptTokensDetails     *struct {
		CachedTokens     *int `json:"cached_tokens"`
		CacheWriteTokens *int `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func firstInt(ptrs ...*int) (int, bool) {
	for _, p := range ptrs {
		if p != nil {
			return *p, true
		}
	}
	return 0, false
}

func parseUsage(u *rawUsage) Usage {
	var out Usage
	if u == nil {
		return out
	}
	if v, ok := firstInt(u.PromptTokens); ok {
		out.InputTokens = v
	}
	if v, ok := firstInt(u.CompletionTokens); ok {
		out.OutputTokens = v
	}
	var pdCached, pdWrite *int
	if u.PromptTokensDetails != nil {
		pdCached = u.PromptTokensDetails.CachedTokens
		pdWrite = u.PromptTokensDetails.CacheWriteTokens
	}
	if v, ok := firstInt(pdCached, u.PromptCacheHitTokens, u.CachedTokens, u.CacheReadInputTokens); ok {
		out.CachedTokens = v
	}
	if v, ok := firstInt(pdWrite, u.CacheCreatedInputTokens); ok {
		out.CacheWriteTokens = v
	}
	var cdReasoning *int
	if u.CompletionTokensDetails != nil {
		cdReasoning = u.CompletionTokensDetails.ReasoningTokens
	}
	if v, ok := firstInt(cdReasoning, u.ReasoningTokens); ok {
		out.ReasoningTokens = v
	}
	if v, ok := firstInt(u.TotalTokens); ok {
		out.TotalTokens = v
		// Some gateways count reasoning beside completion_tokens rather than inside it.
		if out.ReasoningTokens > 0 && out.TotalTokens == out.InputTokens+out.OutputTokens+out.ReasoningTokens {
			out.OutputTokens += out.ReasoningTokens
		}
	} else {
		out.TotalTokens = out.InputTokens + out.OutputTokens
	}
	if u.Cost != nil && *u.Cost >= 0 {
		out.ReportedCostUSD = *u.Cost
		out.HasReportedCost = true
	}
	return out
}

func parseSSEStream(body io.Reader, cb StreamCallbacks) (StreamResult, error) {
	reader := bufio.NewReaderSize(body, 64*1024)
	var res StreamResult
	var contentBuf, reasonBuf strings.Builder
	type toolAcc struct {
		id   string
		name string
		args strings.Builder
	}
	var tools []toolAcc
	toolStarted := map[int]bool{}

	for {
		line, err := reader.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimRight(line, "\r\n")
			if strings.HasPrefix(line, "data:") {
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "[DONE]" {
					break
				}
				if data == "" {
					continue
				}
				var frame sseFrame
				if jerr := json.Unmarshal([]byte(data), &frame); jerr != nil {
					continue
				}
				if frame.Error != nil && frame.Error.Message != "" {
					return res, fmt.Errorf("stream error: %s", frame.Error.Message)
				}
				if frame.Usage != nil {
					res.Usage = parseUsage(frame.Usage)
				}
				for _, ch := range frame.Choices {
					if ch.Delta.Content != "" {
						contentBuf.WriteString(ch.Delta.Content)
						if cb.OnText != nil {
							cb.OnText(ch.Delta.Content)
						}
					}
					rDelta := ch.Delta.ReasoningContent
					if rDelta == "" {
						rDelta = ch.Delta.Reasoning
					}
					if rDelta == "" {
						rDelta = ch.Delta.ReasoningText
					}
					if rDelta != "" {
						reasonBuf.WriteString(rDelta)
						if cb.OnReasoning != nil {
							cb.OnReasoning(rDelta)
						}
					}
					for _, tc := range ch.Delta.ToolCalls {
						var idx int
						if tc.Index != nil {
							idx = *tc.Index
						} else if tc.ID != "" || len(tools) == 0 {
							idx = len(tools)
						} else {
							idx = len(tools) - 1
						}
						for len(tools) <= idx {
							tools = append(tools, toolAcc{})
						}
						if tc.ID != "" {
							tools[idx].id = tc.ID
						}
						if tc.Function.Name != "" {
							tools[idx].name += tc.Function.Name
							if !toolStarted[idx] {
								toolStarted[idx] = true
								if cb.OnToolStart != nil {
									cb.OnToolStart(idx, tools[idx].name)
								}
							}
						}
						if tc.Function.Arguments != "" {
							tools[idx].args.WriteString(tc.Function.Arguments)
						}
					}
					if ch.FinishReason != nil && *ch.FinishReason != "" {
						res.FinishReason = *ch.FinishReason
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return res, err
		}
	}

	res.Content = contentBuf.String()
	res.Reasoning = reasonBuf.String()
	for i, t := range tools {
		id := t.id
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		args := strings.TrimSpace(t.args.String())
		if args == "" {
			args = "{}"
		}
		res.ToolCalls = append(res.ToolCalls, ToolCall{
			ID:   id,
			Type: "function",
			Function: ToolCallFunction{
				Name:      t.name,
				Arguments: args,
			},
		})
	}
	return res, nil
}

// ComputeCost calculates step cost from configured rates (per 1M tokens).
func ComputeCost(m config.ModelConfig, u Usage) (float64, string) {
	cur := m.EffectiveCurrency()
	if m.InputPerM > 0 || m.OutputPerM > 0 || m.CacheReadPerM > 0 {
		nonCached := u.InputTokens - u.CachedTokens
		if nonCached < 0 {
			nonCached = 0
		}
		cacheRate := m.CacheReadPerM
		if cacheRate <= 0 {
			cacheRate = m.InputPerM * 0.1
		}
		cost := (float64(nonCached)*m.InputPerM +
			float64(u.CachedTokens)*cacheRate +
			float64(u.OutputTokens)*m.OutputPerM) / 1_000_000.0
		return cost, cur
	}
	if u.HasReportedCost {
		return u.ReportedCostUSD, "$"
	}
	return 0, cur
}

// ProbeHost tests DNS + TLS connectivity using the same Termux-aware dialer and cert pool.
func (c *Client) ProbeHost(ctx context.Context, host string) (string, error) {
	tr, ok := c.http.Transport.(*http.Transport)
	if !ok || tr.DialContext == nil {
		return "", errors.New("transport unavailable")
	}
	conn, err := tr.DialContext(ctx, "tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		return "", err
	}
	ip := conn.RemoteAddr().String()
	tlsConn := tls.Client(conn, &tls.Config{
		ServerName: host,
		RootCAs:    LoadCertPool(),
		MinVersion: tls.VersionTLS12,
	})
	defer tlsConn.Close()
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return ip, err
	}
	return ip, nil
}

// ListModels fetches model IDs from GET /models (best effort for /setup).
func (c *Client) ListModels(ctx context.Context, p config.ProviderConfig) ([]string, error) {
	url := endpointURL(p.BaseURL, "/models")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if k := config.ResolveAPIKey(p); k != "" {
		httpReq.Header.Set("Authorization", "Bearer "+k)
	}
	httpReq.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, formatHTTPError(resp.StatusCode, string(b), p.BaseURL)
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(parsed.Data))
	for _, d := range parsed.Data {
		if d.ID != "" {
			ids = append(ids, d.ID)
		}
	}
	return ids, nil
}

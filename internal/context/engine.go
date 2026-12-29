package context

import (
	"fmt"
	"strings"

	"github.com/Rohan-Dora/RCode/internal/provider"
	"github.com/Rohan-Dora/RCode/internal/session"
)

// SystemPrompt stays compact (~260 tokens) so uncached gateways stay cheap.
func SystemPrompt(cwd, mode string) string {
	var b strings.Builder
	b.WriteString("You are RCode, a fast, minimal coding agent running on Termux/Linux.\n")
	b.WriteString("Working directory: ")
	b.WriteString(cwd)
	b.WriteString("\nMode: ")
	b.WriteString(mode)
	switch mode {
	case "plan":
		b.WriteString(" (read-only: do not edit files or run shell commands)\n")
	default:
		b.WriteString("\n")
	}
	b.WriteString(`
Rules:
- Read only the lines you need (use search first, then read with offset/limit).
- Prefer edit over write for existing files. Keep edits minimal and exact.
- Run independent read/search calls in parallel.
- Do not fabricate file contents or command output. Verify edits when practical.
- Format responses cleanly for narrow mobile terminals (short lines, no wide tables).
- Be concise and direct.`)
	return b.String()
}

const CompactPrompt = `Summarize this coding session so we can continue with minimal tokens.
Include only:
1. Goal
2. Decisions & constraints
3. Files modified/created (exact paths)
4. Current state / errors left
5. Next concrete step
Keep it under 250 words. Plain Markdown bullets, no filler.`

// EstimateTokens estimates tokens conservatively for mixed English + code.
func EstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	n := len(s)
	est := (n*10 + 37) / 38 // ~3.8 bytes per token
	if est < 1 {
		return 1
	}
	return est
}

// EstimateWireTokens estimates prompt size from system prompt, tools, and messages.
func EstimateWireTokens(system string, tools []provider.ToolDef, msgs []provider.WireMessage) int {
	total := EstimateTokens(system) + 4
	for _, t := range tools {
		total += EstimateTokens(t.Function.Name) + EstimateTokens(t.Function.Description) + 60
		if t.Function.Parameters != nil {
			total += 80
		}
	}
	for _, m := range msgs {
		total += 4
		switch v := m.Content.(type) {
		case string:
			total += EstimateTokens(v)
		case []provider.ContentPart:
			for _, p := range v {
				total += EstimateTokens(p.Text)
			}
		}
		for _, tc := range m.ToolCalls {
			total += EstimateTokens(tc.Function.Name) + EstimateTokens(tc.Function.Arguments) + 8
		}
	}
	return total
}

// Truncate keeps the head and tail when text exceeds maxBytes or maxLines.
func Truncate(text string, maxBytes, maxLines int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = 10240
	}
	if maxLines <= 0 {
		maxLines = 250
	}
	lines := strings.Split(text, "\n")
	if len(text) <= maxBytes && len(lines) <= maxLines {
		return text, false
	}

	// Trim by lines first if needed.
	if len(lines) > maxLines {
		headN := (maxLines * 3) / 5
		tailN := maxLines - headN
		if headN < 1 {
			headN = 1
		}
		omitted := len(lines) - headN - tailN
		var b strings.Builder
		b.WriteString(strings.Join(lines[:headN], "\n"))
		b.WriteString(fmt.Sprintf("\n... [%d lines omitted — use read offset/limit for details] ...\n", omitted))
		if tailN > 0 {
			b.WriteString(strings.Join(lines[len(lines)-tailN:], "\n"))
		}
		text = b.String()
	}

	if len(text) <= maxBytes {
		return text, true
	}

	headB := (maxBytes * 3) / 5
	tailB := maxBytes - headB - 80
	if tailB < 120 {
		tailB = 0
		headB = maxBytes - 80
	}
	if headB < 64 {
		headB = maxBytes
	}
	omittedB := len(text) - headB - tailB
	var b strings.Builder
	b.WriteString(safePrefixUTF8(text, headB))
	b.WriteString(fmt.Sprintf("\n... [%d bytes omitted] ...\n", omittedB))
	if tailB > 0 {
		b.WriteString(safeSuffixUTF8(text, tailB))
	}
	return b.String(), true
}

func safePrefixUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && (s[max]&0xC0) == 0x80 {
		max--
	}
	return s[:max]
}

func safeSuffixUTF8(s string, max int) string {
	if len(s) <= max {
		return s
	}
	start := len(s) - max
	for start < len(s) && (s[start]&0xC0) == 0x80 {
		start++
	}
	return s[start:]
}

type PruneOptions struct {
	KeepRecent   int
	MinChars     int
	BatchSize    int
	DisablePrune bool
}

// BuildWireMessages converts session messages for the API while batch-pruning
// older oversized tool outputs so the prefix stays stable between pruning waves.
func BuildWireMessages(msgs []session.Message, opts PruneOptions) ([]provider.WireMessage, int) {
	keepRecent := opts.KeepRecent
	if keepRecent < 0 {
		keepRecent = 4
	}
	minChars := opts.MinChars
	if minChars <= 0 {
		minChars = 350
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 3
	}

	// Collect indices of oversized tool messages in chronological order.
	var oversized []int
	if !opts.DisablePrune {
		for i, m := range msgs {
			if m.Role == "tool" && len(m.Content) >= minChars {
				oversized = append(oversized, i)
			}
		}
	}

	pruneMap := map[int]bool{}
	if len(oversized) > keepRecent {
		eligible := len(oversized) - keepRecent
		// Round down to a multiple of batchSize so prompt cache prefixes don't churn every step.
		toPrune := (eligible / batchSize) * batchSize
		for i := 0; i < toPrune; i++ {
			pruneMap[oversized[i]] = true
		}
	}

	out := make([]provider.WireMessage, 0, len(msgs))
	for i, m := range msgs {
		wm := provider.WireMessage{
			Role:       m.Role,
			ToolCallID: m.ToolCallID,
		}
		if pruneMap[i] {
			label := m.ToolName
			if label == "" {
				label = "tool"
			}
			meta := m.Meta
			if meta == "" {
				meta = fmt.Sprintf("%d chars", len(m.Content))
			}
			wm.Content = fmt.Sprintf("[pruned %s: %s]", label, meta)
		} else {
			wm.Content = m.Content
		}
		if len(m.ToolCalls) > 0 {
			tcs := make([]provider.ToolCall, len(m.ToolCalls))
			for j, tc := range m.ToolCalls {
				tcs[j] = provider.ToolCall{
					ID:   tc.ID,
					Type: "function",
					Function: provider.ToolCallFunction{
						Name:      tc.Name,
						Arguments: tc.Arguments,
					},
				}
			}
			wm.ToolCalls = tcs
		}
		// Ensure assistant tool-call messages with empty content remain valid.
		if wm.Role == "assistant" && wm.Content == "" && len(wm.ToolCalls) > 0 {
			wm.Content = nil
		}
		out = append(out, wm)
	}
	return out, len(pruneMap)
}

// NeedsCompactWarning returns true when context usage reaches >= 80% of limit.
func NeedsCompactWarning(tokens, limit int) bool {
	if limit <= 0 || tokens <= 0 {
		return false
	}
	return tokens*10 >= limit*8
}

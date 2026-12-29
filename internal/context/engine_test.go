package context

import (
	"strings"
	"testing"

	"github.com/Rohan-Dora/RCode/internal/session"
)

func TestTruncateByLinesAndBytes(t *testing.T) {
	lines := make([]string, 400)
	for i := range lines {
		lines[i] = "line content here"
	}
	big := strings.Join(lines, "\n")
	out, trunc := Truncate(big, 10240, 100)
	if !trunc {
		t.Fatal("expected truncation by lines")
	}
	if !strings.Contains(out, "lines omitted") {
		t.Fatalf("missing omitted marker: %q", out)
	}

	hugeLine := strings.Repeat("a", 5000)
	out2, trunc2 := Truncate(hugeLine, 1000, 100)
	if !trunc2 {
		t.Fatal("expected truncation by bytes")
	}
	if len(out2) > 1050 {
		t.Fatalf("truncated output too large: %d", len(out2))
	}
}

func TestBatchedToolPruningStaysStable(t *testing.T) {
	makeTool := func(id string) session.Message {
		return session.Message{
			Role:       "tool",
			ToolCallID: id,
			ToolName:   "read",
			Meta:       "a.go:1-100",
			Content:    strings.Repeat("x", 500),
		}
	}
	opts := PruneOptions{KeepRecent: 2, MinChars: 300, BatchSize: 3}

	// 4 oversized tools -> 2 eligible (< batch 3) -> prune 0
	msgs := []session.Message{makeTool("1"), makeTool("2"), makeTool("3"), makeTool("4")}
	_, p := BuildWireMessages(msgs, opts)
	if p != 0 {
		t.Fatalf("expected 0 pruned, got %d", p)
	}

	// 5 oversized tools -> 3 eligible (batch 3) -> prune oldest 3
	msgs = append(msgs, makeTool("5"))
	wire, p := BuildWireMessages(msgs, opts)
	if p != 3 {
		t.Fatalf("expected 3 pruned, got %d", p)
	}
	if !strings.HasPrefix(wire[0].Content.(string), "[pruned read:") {
		t.Fatalf("expected pruned stub, got %v", wire[0].Content)
	}
	if strings.HasPrefix(wire[3].Content.(string), "[pruned") {
		t.Fatalf("expected recent tool kept, got %v", wire[3].Content)
	}

	// 6 oversized -> 4 eligible -> still prune only oldest 3 (prefix stability)
	msgs = append(msgs, makeTool("6"))
	_, p = BuildWireMessages(msgs, opts)
	if p != 3 {
		t.Fatalf("expected prefix-stable 3 pruned, got %d", p)
	}
}

func TestCompactWarning(t *testing.T) {
	if NeedsCompactWarning(40000, 64000) {
		t.Fatal("should not warn below 80%")
	}
	if !NeedsCompactWarning(52000, 64000) {
		t.Fatal("expected warning at >=80%")
	}
}

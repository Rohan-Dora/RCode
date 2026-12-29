package ui

import (
	"bytes"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFilterSelectItems(t *testing.T) {
	items := []SelectItem{
		{Label: "Fix auth login bug", Detail: "2m ago", Search: "deepseek auth"},
		{Label: "Add dark mode theme", Detail: "1h ago", Search: "claude ui"},
		{Label: "Refactor Velona caching", Detail: "3d ago", Search: "qwen cache"},
	}
	if len(filterSelectItems(items, "")) != 3 {
		t.Fatal("expected all items for empty query")
	}
	got := filterSelectItems(items, "claude dark")
	if len(got) != 1 || got[0] != 1 {
		t.Fatalf("expected index 1, got %v", got)
	}
	if len(filterSelectItems(items, "nonexistent")) != 0 {
		t.Fatal("expected empty result")
	}
}

func TestComposerFilterCommands(t *testing.T) {
	c := NewComposer(New(strings.NewReader(""), &bytes.Buffer{}), []SlashCmd{
		{Name: "/clear", Aliases: []string{"/cls"}, Desc: "Clear screen & start new chat"},
		{Name: "/resume", Aliases: []string{"/s"}, Desc: "Browse chat history"},
		{Name: "/model", Aliases: []string{"/m"}, Desc: "Search models"},
	})
	m := c.filterCommands("/cl")
	if len(m) != 1 || m[0].Name != "/clear" {
		t.Fatalf("expected /clear, got %+v", m)
	}
	m = c.filterCommands("/re")
	if len(m) == 0 || m[0].Name != "/resume" {
		t.Fatalf("expected /resume first, got %+v", m)
	}
	if len(c.filterCommands("/clear extra")) != 0 {
		t.Fatal("expected no popup when args start")
	}
}

func TestToolCardAndStreamRenderer(t *testing.T) {
	var buf bytes.Buffer
	u := New(strings.NewReader(""), &buf)
	u.Color = false
	u.IsTTY = false

	live := u.StartTool("edit", "app.go")
	live.Done("app.go  +1 -1", "- old\n+ new", false)
	out := buf.String()
	if !strings.Contains(out, "✎ edit") || !strings.Contains(out, "- old") || !strings.Contains(out, "+ new") || !strings.Contains(out, "✓") {
		t.Fatalf("unexpected tool card: %q", out)
	}

	buf.Reset()
	sr := u.NewStreamRenderer()
	sr.Write("# Title\n- item\n```go\nfmt.Println(1)\n```\n")
	sr.Finish()
	md := buf.String()
	if !strings.Contains(md, "go") || !strings.Contains(md, "• item") || strings.Contains(md, "╭") || strings.Contains(md, "╰") {
		t.Fatalf("unexpected rendered markdown: %q", md)
	}
}

func TestVisualLenAndRelativeTime(t *testing.T) {
	colored := "\033[38;2;88;209;235mhi\033[39m"
	if visualLen(colored) != 2 {
		t.Fatalf("expected visualLen 2, got %d", visualLen(colored))
	}
	if RelativeTime(time.Now().Unix()) != "now" {
		t.Fatalf("expected now, got %q", RelativeTime(time.Now().Unix()))
	}
}

func TestBoxWidthsNeverExceedTerminal(t *testing.T) {
	widths := []int{32, 36, 40, 42, 48, 60, 80}
	for _, w := range widths {
		os.Setenv("COLUMNS", strconv.Itoa(w))
		var buf bytes.Buffer
		u := New(strings.NewReader(""), &buf)
		u.Color = true
		u.TrueColor = true
		u.IsTTY = false // skip shimmer sleep

		u.PrintHeader("v0.2.1", "anthropic/claude-haiku-5.5", "/storage/emulated/0/RCode", "ask", "auto", 12)
		u.PrintUserBubble("Hi! Fix the wrapping bug in Termux composer right now please.")
		u.renderPermissionBox("Edit internal/ui/composer.go?", "internal/ui/composer.go", "- old line that is quite long for mobile\n+ new line that is quite long for mobile")
		for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
			if vl := visualLen(line); vl > w-1 {
				t.Errorf("width=%d overflowed (visualLen=%d): %q", w, vl, stripANSI(line))
			}
		}

		c := NewComposer(u, []SlashCmd{
			{Name: "/clear", Desc: "Clear screen & start new chat"},
			{Name: "/resume", Desc: "Browse & search chat history"},
		})
		for _, input := range []string{"", "Hi", "/c"} {
			lines, _ := c.formatComposer("ask", "anthropic/claude-haiku-5.5", 1, []rune(input), len([]rune(input)), 0, false, w)
			for _, line := range lines {
				if vl := visualLen(line); vl > w-1 {
					t.Errorf("composer width=%d input=%q overflowed (visualLen=%d): %q", w, input, vl, stripANSI(line))
				}
			}
			// Top, input, and bottom box borders must align to exact same column width.
			if visualLen(lines[0]) != visualLen(lines[1]) || visualLen(lines[1]) != visualLen(lines[2]) {
				t.Errorf("composer width=%d border mismatch: top=%d mid=%d bot=%d", w, visualLen(lines[0]), visualLen(lines[1]), visualLen(lines[2]))
			}
		}
	}
	os.Unsetenv("COLUMNS")
}

func TestStreamRendererWordWrap(t *testing.T) {
	os.Setenv("COLUMNS", "42")
	defer os.Unsetenv("COLUMNS")
	var buf bytes.Buffer
	u := New(strings.NewReader(""), &buf)
	u.Color = false
	sr := u.NewStreamRenderer()
	sr.Write("Hi! What would you like to work on? I can search, read, edit, or run commands in your home directory.\n")
	sr.Finish()
	out := buf.String()
	if !strings.Contains(out, "read,") {
		t.Fatalf("expected 'read,' unbroken on one line, got:\n%s", out)
	}
}

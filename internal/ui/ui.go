package ui

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

type UI struct {
	In        io.Reader
	Out       io.Writer
	Reader    *bufio.Reader
	Color     bool
	TrueColor bool
	IsTTY     bool
	IsInTTY   bool
	mu        sync.Mutex
}

func New(in io.Reader, out io.Writer) *UI {
	isTTY := false
	if f, ok := out.(*os.File); ok {
		isTTY = isTerminal(f.Fd())
	}
	isInTTY := false
	if f, ok := in.(*os.File); ok {
		isInTTY = isTerminal(f.Fd())
	}
	color := isTTY && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	tc := color && detectTrueColor()
	return &UI{
		In:        in,
		Out:       out,
		Reader:    bufio.NewReader(in),
		Color:     color,
		TrueColor: tc,
		IsTTY:     isTTY,
		IsInTTY:   isInTTY,
	}
}

func isTerminal(fd uintptr) bool {
	var ws winsize
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
	return errno == 0
}

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

// Width returns current terminal columns, defaulting safely to 48 for mobile.
func (u *UI) Width() int {
	if f, ok := u.Out.(*os.File); ok {
		var ws winsize
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&ws)))
		if errno == 0 && ws.Col > 0 {
			return int(ws.Col)
		}
	}
	if cols, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && cols > 15 {
		return cols
	}
	return 48
}

func (u *UI) style(code, s string) string {
	if !u.Color || s == "" {
		return s
	}
	return "\033[" + code + "m" + s + "\033[0m"
}

func (u *UI) Bold(s string) string   { return u.style("1", s) }
func (u *UI) Dim(s string) string    { return u.fgRGB(ColMuted, s) }
func (u *UI) Accent(s string) string { return u.fgRGB(ColAccent, s) }
func (u *UI) Indigo(s string) string { return u.fgRGB(ColIndigo, s) }
func (u *UI) Green(s string) string  { return u.fgRGB(ColMint, s) }
func (u *UI) Red(s string) string    { return u.fgRGB(ColCoral, s) }
func (u *UI) Amber(s string) string  { return u.fgRGB(ColAmber, s) }

func ShortPath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			return "~" + p[len(home):]
		}
	}
	return p
}

func TruncRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 2 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}

func FormatTokens(n int) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000.0)
	}
	if n >= 1000 {
		return fmt.Sprintf("%.1fk", float64(n)/1000.0)
	}
	return strconv.Itoa(n)
}

func FormatCost(cost float64, cur string) string {
	if cost <= 0 {
		return ""
	}
	if cost < 0.01 {
		return fmt.Sprintf("%s%.4f", cur, cost)
	}
	return fmt.Sprintf("%s%.2f", cur, cost)
}

// ClearScreen clears viewport and scrollback cleanly (for /clear).
func (u *UI) ClearScreen() {
	if u.IsTTY {
		fmt.Fprint(u.Out, "\033[2J\033[3J\033[H")
	}
}

// Rule draws a crisp hairline rule clamped to terminal width.
func (u *UI) Rule(label string) string {
	w := u.Width()
	if w < 20 {
		w = 20
	}
	if label == "" {
		return u.fgRGB(ColSubtle, strings.Repeat("─", w))
	}
	prefix := "── " + label + " "
	rem := w - len([]rune(prefix))
	if rem < 2 {
		rem = 2
	}
	return u.fgRGB(ColSubtle, "── ") + u.boldRGB(ColText, label) + u.fgRGB(ColSubtle, " "+strings.Repeat("─", rem))
}

var logoLines = []string{
	"█▀▀█ █▀▀▀ █▀▀█ █▀▀▄ █▀▀▀",
	"█▄▄▀ █    █  █ █  █ █▀▀ ",
	"▀  ▀ ▀▀▀▀ ▀▀▀▀ ▀▀▀  ▀▀▀▀",
}

func (u *UI) renderShimmerLogo(phase float64) string {
	var b strings.Builder
	for li, line := range logoLines {
		if li > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("  ")
		rs := []rune(line)
		for ci, ch := range rs {
			if ch == ' ' {
				b.WriteRune(' ')
				continue
			}
			pos := float64(ci) / float64(len(rs))
			base := lerpRGB(ColAccent, ColIndigo, pos)
			// Shimmer highlight band traveling left -> right.
			dist := pos - phase
			if dist < 0 {
				dist = -dist
			}
			if dist < 0.22 {
				glow := 1.0 - (dist / 0.22)
				base = lerpRGB(base, RGB{240, 248, 255}, glow*0.72)
			}
			b.WriteString(u.fgRGB(base, string(ch)))
		}
	}
	return b.String()
}

// boxInner guarantees " " + "│ " + inner + " │" == inner+5 <= w-1 so borders never wrap on mobile.
func boxInner(w, maxInner int) int {
	inner := w - 6
	if inner > maxInner {
		inner = maxInner
	}
	if inner < 16 {
		inner = 16
	}
	return inner
}

// PrintHeader renders an animated OpenCode-style geometric banner + compact session card.
func (u *UI) PrintHeader(version, model, cwd, mode, cacheFmt string, ctxPct int) {
	w := u.Width()
	if w < 24 {
		w = 24
	}
	shortCwd := ShortPath(cwd)

	fmt.Fprintln(u.Out)
	if w >= 30 {
		if u.IsTTY && u.TrueColor {
			fmt.Fprint(u.Out, "\033[?25l")
			frames := 11
			for f := 0; f < frames; f++ {
				phase := float64(f) / float64(frames-1)
				if f > 0 {
					fmt.Fprint(u.Out, "\033[2A\r")
				}
				fmt.Fprint(u.Out, u.renderShimmerLogo(phase))
				time.Sleep(24 * time.Millisecond)
			}
			// Final settled gradient without bright white hotspot.
			fmt.Fprint(u.Out, "\033[2A\r")
			fmt.Fprint(u.Out, u.renderShimmerLogo(2.0))
			fmt.Fprintln(u.Out, "\033[?25h")
		} else {
			fmt.Fprintln(u.Out, u.renderShimmerLogo(2.0))
		}
	} else {
		fmt.Fprintln(u.Out, "  "+u.boldRGB(ColAccent, "◆ RCode"))
	}

	// Clean rounded metadata card strictly <= w-1 columns wide.
	inner := boxInner(w, 64)
	line1Left := u.boldRGB(ColText, version) + " " + u.fgRGB(ColSubtle, "·") + " " + u.modeBadge(mode)
	line1Right := u.fgRGB(ColMuted, "cache:"+cacheFmt)
	gap1 := inner - visualLen(line1Left) - visualLen(line1Right)
	if gap1 < 1 {
		line1Left = u.boldRGB(ColText, TruncRunes(stripANSI(line1Left), inner))
		line1Right = ""
		gap1 = max(0, inner-visualLen(line1Left))
	}
	row1 := line1Left + strings.Repeat(" ", gap1) + line1Right

	bar := u.ProgressBar(ctxPct, 6)
	right2 := bar + " " + u.fgRGB(ColMuted, fmt.Sprintf("%d%%", ctxPct))
	left2Max := inner - visualLen(right2) - 1
	if left2Max < 8 {
		left2Max = inner
		right2 = ""
	}
	left2 := u.fgRGB(ColAccent, "●") + " " + u.fgRGB(ColText, TruncRunes(model, left2Max-2))
	gap2 := max(0, inner-visualLen(left2)-visualLen(right2))
	row2 := left2 + strings.Repeat(" ", gap2) + right2
	row3 := padRightVisual(u.fgRGB(ColMuted, TruncRunes(shortCwd, inner)), inner)

	fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "╭"+strings.Repeat("─", inner+2)+"╮"))
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "│ ")+row1+u.fgRGB(ColSubtle, " │"))
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "│ ")+row2+u.fgRGB(ColSubtle, " │"))
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "│ ")+row3+u.fgRGB(ColSubtle, " │"))
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "╰"+strings.Repeat("─", inner+2)+"╯"))
	fmt.Fprintln(u.Out, "  "+u.fgRGB(ColMuted, TruncRunes("type / for cmds · /resume · /clear", max(16, w-3))))
}

func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for _, r := range s {
		if inEsc {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEsc = false
			}
			continue
		}
		if r == '\033' {
			inEsc = true
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func (u *UI) modeBadge(mode string) string {
	switch mode {
	case "auto":
		return u.boldRGB(ColAmber, "auto")
	case "plan":
		return u.boldRGB(ColIndigo, "plan")
	default:
		return u.boldRGB(ColMint, "ask")
	}
}

// PrintUserBubble prints a clean left-accented user message strictly within w-1 cols.
func (u *UI) PrintUserBubble(text string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	w := u.Width()
	maxW := max(12, w-4)
	fmt.Fprintln(u.Out)
	bar := u.boldRGB(ColAccent, "┃")
	for _, raw := range strings.Split(text, "\n") {
		for _, line := range wrapLine(raw, maxW) {
			if u.TrueColor {
				fmt.Fprintln(u.Out, bar+u.fgBgRGB(ColText, ColSurface, " "+padRightVisual(line, maxW)+" "))
			} else {
				fmt.Fprintln(u.Out, bar+" "+line)
			}
		}
	}
}

func (u *UI) PrintThoughtSummary(dur time.Duration, chars int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if chars <= 0 {
		return
	}
	toks := (chars + 3) / 4
	fmt.Fprintf(u.Out, "\n  %s %s\n", u.fgRGB(ColIndigo, "┆"), u.fgRGB(ColMuted, fmt.Sprintf("thought · %.1fs · ~%s tok", dur.Seconds(), FormatTokens(toks))))
}

func (u *UI) PrintInfo(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s\n", u.fgRGB(ColMuted, msg))
}

func (u *UI) PrintWarn(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.fgRGB(ColAmber, "▲"), u.fgRGB(ColAmber, msg))
}

func (u *UI) PrintError(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.fgRGB(ColCoral, "✗"), msg)
}

func (u *UI) PrintOK(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.fgRGB(ColMint, "✓"), msg)
}

// SelectItem represents a row in a searchable interactive mobile picker.
type SelectItem struct {
	Label  string
	Detail string // right/sub metadata (e.g. "2m ago · 4 msg")
	Search string // extra searchable text (id, model, cwd)
}

// ToolLive displays an animated running card that morphs into a sleek framed tool card.
type ToolLive struct {
	ui      *UI
	name    string
	detail  string
	started time.Time
	stopCh  chan struct{}
	doneCh  chan struct{}
	active  bool
}

var brailleFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func toolIcon(name string) string {
	switch name {
	case "read":
		return "◇"
	case "edit":
		return "✎"
	case "write":
		return "＋"
	case "search":
		return "⌕"
	case "files":
		return "▤"
	case "shell":
		return "$"
	default:
		return "▸"
	}
}

func (u *UI) StartTool(name, detail string) *ToolLive {
	t := &ToolLive{
		ui:      u,
		name:    name,
		detail:  detail,
		started: time.Now(),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	if !u.IsTTY {
		return t
	}
	t.active = true
	go func() {
		defer close(t.doneCh)
		tick := time.NewTicker(70 * time.Millisecond)
		defer tick.Stop()
		i := 0
		for {
			select {
			case <-t.stopCh:
				fmt.Fprint(u.Out, "\r\033[2K")
				return
			case <-tick.C:
				w := u.Width()
				lbl := TruncRunes(t.detail, max(10, w-len(t.name)-18))
				elapsed := fmt.Sprintf("%.1fs", time.Since(t.started).Seconds())
				bar := u.boldRGB(ColAccent, "┃ ")
				spin := u.fgRGB(ColAccent, brailleFrames[i%len(brailleFrames)])
				line := fmt.Sprintf(" %s%s %s %s %s", bar, spin, u.boldRGB(ColText, t.name), u.fgRGB(ColMuted, lbl), u.fgRGB(ColSubtle, elapsed))
				fmt.Fprint(u.Out, "\r\033[2K"+line)
				i++
			}
		}
	}()
	return t
}

func (t *ToolLive) Done(meta string, preview string, isErr bool) {
	if t != nil && t.active {
		t.active = false
		close(t.stopCh)
		<-t.doneCh
	}
	t.ui.mu.Lock()
	defer t.ui.mu.Unlock()
	ms := time.Since(t.started).Milliseconds()
	dur := fmt.Sprintf("%dms", ms)
	if ms >= 1000 {
		dur = fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	w := t.ui.Width()
	icon := toolIcon(t.name)
	accent := ColAccent
	badgeCol := ColMint
	badge := "✓"
	if isErr {
		accent = ColCoral
		badgeCol = ColCoral
		badge = "✗"
	} else if t.name == "edit" || t.name == "write" {
		accent = ColIndigo
	} else if t.name == "shell" {
		accent = ColAmber
	}
	gutter := t.ui.fgRGB(accent, "┃ ")
	metaMax := max(8, w-len(t.name)-len(dur)-12)
	metaTxt := TruncRunes(meta, metaMax)
	header := fmt.Sprintf(" %s%s %s  %s  %s %s",
		gutter,
		t.ui.fgRGB(accent, icon),
		t.ui.boldRGB(ColText, t.name),
		t.ui.fgRGB(ColMuted, metaTxt),
		t.ui.fgRGB(ColSubtle, dur),
		t.ui.boldRGB(badgeCol, badge),
	)
	fmt.Fprintln(t.ui.Out, header)
	if preview == "" {
		return
	}
	lines := strings.Split(strings.TrimRight(preview, "\n"), "\n")
	maxPrev := 6
	if isErr {
		maxPrev = 5
	}
	if len(lines) > maxPrev {
		lines = append(lines[:maxPrev], fmt.Sprintf("… (+%d lines)", len(lines)-maxPrev))
	}
	subGutter := " " + t.ui.fgRGB(ColSubtle, "┃   ")
	for _, l := range lines {
		l = TruncRunes(l, max(12, w-8))
		col := ColMuted
		switch {
		case strings.HasPrefix(l, "+ ") || strings.HasPrefix(l, "+"):
			if strings.HasPrefix(l, "+ ") {
				col = ColMint
			}
		case strings.HasPrefix(l, "- "):
			col = ColCoral
		case isErr:
			col = ColCoral
		}
		fmt.Fprintln(t.ui.Out, subGutter+t.ui.fgRGB(col, l))
	}
}

func (u *UI) PrintTool(name, meta string, isErr bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	w := u.Width()
	icon := u.fgRGB(ColMint, "✓")
	if isErr {
		icon = u.fgRGB(ColCoral, "✗")
	}
	text := name
	if meta != "" {
		text += " " + meta
	}
	text = TruncRunes(text, max(16, w-4))
	if isErr {
		fmt.Fprintf(u.Out, "  %s %s\n", icon, u.fgRGB(ColCoral, text))
		return
	}
	fmt.Fprintf(u.Out, "  %s %s\n", icon, u.fgRGB(ColMuted, text))
}

func (u *UI) PrintStatusLine(input, cached, output, reasoning, steps int, elapsed time.Duration, cost float64, cur string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	parts := []string{FormatTokens(input) + " in"}
	if cached > 0 {
		parts[0] += " " + u.fgRGB(ColMint, "⚡"+FormatTokens(cached))
	}
	outPart := FormatTokens(output) + " out"
	if reasoning > 0 {
		outPart += " (" + FormatTokens(reasoning) + "t)"
	}
	parts = append(parts, outPart)
	if steps > 1 {
		parts = append(parts, fmt.Sprintf("%d steps", steps))
	}
	if elapsed >= 100*time.Millisecond {
		parts = append(parts, fmt.Sprintf("%.1fs", elapsed.Seconds()))
	}
	if cs := FormatCost(cost, cur); cs != "" {
		parts = append(parts, u.fgRGB(ColAmber, cs))
	}
	fmt.Fprintln(u.Out, "  "+u.fgRGB(ColSubtle, "╶ ")+u.fgRGB(ColMuted, strings.Join(parts, " · ")))
}

func (u *UI) PrintDiffPreview(preview string) {
	if preview == "" {
		return
	}
	w := u.Width()
	lines := strings.Split(preview, "\n")
	if len(lines) > 12 {
		lines = append(lines[:12], fmt.Sprintf("  … (%d more lines)", len(lines)-12))
	}
	gutter := u.fgRGB(ColSubtle, "┃ ")
	for _, l := range lines {
		l = TruncRunes(l, max(16, w-8))
		switch {
		case strings.HasPrefix(l, "+ "):
			fmt.Fprintf(u.Out, "  %s%s\n", gutter, u.fgRGB(ColMint, l))
		case strings.HasPrefix(l, "- "):
			fmt.Fprintf(u.Out, "  %s%s\n", gutter, u.fgRGB(ColCoral, l))
		default:
			fmt.Fprintf(u.Out, "  %s%s\n", gutter, u.fgRGB(ColMuted, l))
		}
	}
}

// PrintPermissionCard renders a sleek mobile-friendly approval box strictly <= w-1 cols.
func (u *UI) PrintPermissionCard(title, detail, preview string) string {
	u.renderPermissionBox(title, detail, preview)
	btn := fmt.Sprintf("  %s Yes  %s Always  %s No : ", u.boldRGB(ColMint, "[y]"), u.boldRGB(ColAmber, "[a]"), u.boldRGB(ColCoral, "[n]"))
	return u.ReadChoice(btn)
}

func (u *UI) renderPermissionBox(title, detail, preview string) {
	w := u.Width()
	inner := boxInner(w, 64)
	tTitle := TruncRunes(title, max(8, inner-1))
	dashN := max(1, inner+2-visualLen(" "+tTitle+" "))
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColAmber, "╭")+" "+u.boldRGB(ColAmber, tTitle)+" "+u.fgRGB(ColAmber, strings.Repeat("─", dashN)+"╮"))
	if preview != "" {
		lines := strings.Split(preview, "\n")
		if len(lines) > 10 {
			lines = append(lines[:10], fmt.Sprintf("… (+%d lines)", len(lines)-10))
		}
		for _, l := range lines {
			t := TruncRunes(l, inner)
			col := ColMuted
			if strings.HasPrefix(t, "+ ") {
				col = ColMint
			} else if strings.HasPrefix(t, "- ") {
				col = ColCoral
			}
			fmt.Fprintln(u.Out, " "+u.fgRGB(ColAmber, "│ ")+padRightVisual(u.fgRGB(col, t), inner)+u.fgRGB(ColAmber, " │"))
		}
	} else if detail != "" {
		for _, line := range wrapLine(detail, inner) {
			fmt.Fprintln(u.Out, " "+u.fgRGB(ColAmber, "│ ")+padRightVisual(u.fgRGB(ColAccent, line), inner)+u.fgRGB(ColAmber, " │"))
		}
	}
	fmt.Fprintln(u.Out, " "+u.fgRGB(ColAmber, "╰"+strings.Repeat("─", inner+2)+"╯"))
}

// ReadPaste reads multi-line input until a line containing only ".".
func (u *UI) ReadPaste() (string, error) {
	fmt.Fprintln(u.Out, "  "+u.fgRGB(ColMuted, "Paste text, finish with a line containing only ."))
	var lines []string
	for {
		fmt.Fprint(u.Out, u.fgRGB(ColSubtle, "│ "))
		line, err := u.Reader.ReadString('\n')
		if err != nil {
			if len(line) > 0 {
				t := strings.TrimRight(line, "\r\n")
				if t != "." {
					lines = append(lines, t)
				}
			}
			break
		}
		t := strings.TrimRight(line, "\r\n")
		if t == "." {
			break
		}
		lines = append(lines, t)
	}
	return strings.Join(lines, "\n"), nil
}

// AskLine reads a single prompted line (trimmed).
func (u *UI) AskLine(prompt string) (string, error) {
	fmt.Fprint(u.Out, prompt)
	line, err := u.Reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// ReadChoice reads a single tap key on TTY or falls back to Enter line mode.
func (u *UI) ReadChoice(prompt string) string {
	fmt.Fprint(u.Out, prompt)
	if f, ok := u.In.(*os.File); ok && u.IsInTTY {
		if ch, ok := readSingleKey(f); ok {
			fmt.Fprintf(u.Out, "%s\n", ch)
			return strings.ToLower(strings.TrimSpace(ch))
		}
	}
	line, err := u.Reader.ReadString('\n')
	if err != nil && len(line) == 0 {
		return "n"
	}
	return strings.ToLower(strings.TrimSpace(line))
}

func readSingleKey(f *os.File) (string, bool) {
	restore, ok := enterRaw(f)
	if !ok {
		return "", false
	}
	defer restore()
	var buf [1]byte
	n, err := f.Read(buf[:])
	if err != nil || n == 0 {
		return "", false
	}
	if buf[0] == 3 {
		return "n", true
	}
	if buf[0] == '\r' || buf[0] == '\n' {
		return "y", true
	}
	return string(buf[0]), true
}

func enterRaw(f *os.File) (func(), bool) {
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = f
	saved, err := saveCmd.Output()
	if err != nil {
		return nil, false
	}
	state := strings.TrimSpace(string(saved))
	// Keep opost enabled (-icanon -echo -isig) so \n renders cleanly on Termux.
	rawCmd := exec.Command("stty", "-icanon", "-echo", "-isig", "min", "1", "time", "0")
	rawCmd.Stdin = f
	if err := rawCmd.Run(); err != nil {
		return nil, false
	}
	return func() {
		restore := exec.Command("stty", state)
		restore.Stdin = f
		_ = restore.Run()
	}, true
}

// Select wraps SelectSearch for simple string lists.
func (u *UI) Select(title string, items []string) (int, bool) {
	si := make([]SelectItem, len(items))
	for i, s := range items {
		si[i] = SelectItem{Label: s}
	}
	return u.SelectSearch(title, si, "")
}

func filterSelectItems(items []SelectItem, query string) []int {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		idx := make([]int, len(items))
		for i := range items {
			idx[i] = i
		}
		return idx
	}
	tokens := strings.Fields(q)
	var out []int
	for i, it := range items {
		hay := strings.ToLower(it.Label + " " + it.Detail + " " + it.Search)
		ok := true
		for _, tok := range tokens {
			if !strings.Contains(hay, tok) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, i)
		}
	}
	return out
}

// SelectSearch shows a live-searchable picker controlled by typing + ↑/↓ + Enter/Esc.
func (u *UI) SelectSearch(title string, items []SelectItem, placeholder string) (int, bool) {
	if len(items) == 0 {
		return -1, false
	}
	f, isFile := u.In.(*os.File)
	if isFile && u.IsInTTY && u.IsTTY {
		return u.selectSearchInteractive(f, title, items, placeholder)
	}
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, "  "+u.boldRGB(ColText, title))
	w := u.Width()
	for i, item := range items {
		line := item.Label
		if item.Detail != "" {
			line += " · " + item.Detail
		}
		fmt.Fprintf(u.Out, "  %s %s\n", u.fgRGB(ColAccent, fmt.Sprintf("[%d]", i+1)), TruncRunes(line, max(16, w-8)))
	}
	ans, err := u.AskLine(u.fgRGB(ColMuted, "  Number or search (blank to cancel): "))
	if err != nil || ans == "" {
		return -1, false
	}
	if idx, err := strconv.Atoi(ans); err == nil && idx >= 1 && idx <= len(items) {
		return idx - 1, true
	}
	matches := filterSelectItems(items, ans)
	if len(matches) > 0 {
		return matches[0], true
	}
	u.PrintWarn("no match")
	return -1, false
}

func (u *UI) selectSearchInteractive(f *os.File, title string, items []SelectItem, placeholder string) (int, bool) {
	restore, ok := enterRaw(f)
	if !ok {
		return -1, false
	}
	defer restore()

	if placeholder == "" {
		placeholder = "type to filter…"
	}
	var query []rune
	sel := 0
	offset := 0
	rendered := 0
	reader := bufio.NewReader(f)
	fmt.Fprint(u.Out, "\033[?25l")
	defer fmt.Fprint(u.Out, "\033[?25h")

	clear := func() {
		if rendered > 0 {
			fmt.Fprintf(u.Out, "\033[%dA\r\033[J", rendered)
			rendered = 0
		}
	}

	draw := func() {
		clear()
		w := u.Width()
		inner := boxInner(w, 72)
		matches := filterSelectItems(items, string(query))
		if sel >= len(matches) {
			sel = 0
		}
		if sel < 0 {
			sel = max(0, len(matches)-1)
		}
		maxShow := 8
		if sel < offset {
			offset = sel
		}
		if sel >= offset+maxShow {
			offset = sel - maxShow + 1
		}
		if offset > max(0, len(matches)-maxShow) {
			offset = max(0, len(matches)-maxShow)
		}

		countTag := fmt.Sprintf(" %d/%d ", len(matches), len(items))
		titleTrim := TruncRunes(title, max(8, inner-visualLen(countTag)-1))
		topLeft := " " + titleTrim + " "
		dashN := max(1, (inner+2)-visualLen(topLeft)-visualLen(countTag))
		fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "╭")+" "+u.boldRGB(ColText, titleTrim)+" "+u.fgRGB(ColAccent, strings.Repeat("─", dashN))+u.fgRGB(ColMuted, countTag)+u.fgRGB(ColAccent, "╮"))
		lines := 1

		// Search input row (use unambiguous 1-col '▸' glyph).
		var qView string
		if len(query) == 0 {
			qView = padRightVisual(u.fgRGB(ColSubtle, TruncRunes(placeholder, inner-2)), inner-2)
		} else {
			qView = padRightVisual(u.fgRGB(ColText, TruncRunes(string(query), inner-2)), inner-2)
		}
		fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+u.fgRGB(ColAccent, "▸ ")+qView+u.fgRGB(ColAccent, " │"))
		lines++
		fmt.Fprintln(u.Out, " "+u.fgRGB(ColSubtle, "├"+strings.Repeat("─", inner+2)+"┤"))
		lines++

		if len(matches) == 0 {
			msg := padRightVisual(u.fgRGB(ColMuted, "no matches — Backspace to clear"), inner)
			fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+msg+u.fgRGB(ColAccent, " │"))
			lines++
		} else {
			if offset > 0 {
				more := padRightVisual(u.fgRGB(ColSubtle, fmt.Sprintf("▲ %d more above", offset)), inner)
				fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+more+u.fgRGB(ColAccent, " │"))
				lines++
			}
			end := offset + maxShow
			if end > len(matches) {
				end = len(matches)
			}
			for vi := offset; vi < end; vi++ {
				it := items[matches[vi]]
				rowText := TruncRunes(it.Label, inner-3)
				if it.Detail != "" {
					detMax := inner / 2
					if detMax > 22 {
						detMax = 22
					}
					det := TruncRunes(it.Detail, detMax)
					lblMax := inner - 3 - len([]rune(det)) - 2
					if lblMax >= 8 {
						rowText = padRightVisual(TruncRunes(it.Label, lblMax), lblMax) + "  " + u.fgRGB(ColSubtle, det)
					}
				}
				if vi == sel {
					cell := "▸ " + rowText
					if u.TrueColor {
						fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│")+u.fgBgRGB(ColAccent, ColSelBg, " "+padRightVisual(stripANSI(cell), inner)+" ")+u.fgRGB(ColAccent, "│"))
					} else {
						fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+padRightVisual(u.boldRGB(ColAccent, "▸ ")+u.boldRGB(ColText, TruncRunes(it.Label, inner-2)), inner)+u.fgRGB(ColAccent, " │"))
					}
				} else {
					fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+padRightVisual("  "+rowText, inner)+u.fgRGB(ColAccent, " │"))
				}
				lines++
			}
			if end < len(matches) {
				more := padRightVisual(u.fgRGB(ColSubtle, fmt.Sprintf("▼ %d more below", len(matches)-end)), inner)
				fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "│ ")+more+u.fgRGB(ColAccent, " │"))
				lines++
			}
		}

		fmt.Fprintln(u.Out, " "+u.fgRGB(ColAccent, "╰"+strings.Repeat("─", inner+2)+"╯"))
		lines++
		fmt.Fprintln(u.Out, "  "+u.fgRGB(ColSubtle, "↑↓ move · Enter pick · type search · Esc back"))
		lines++
		rendered = lines
	}

	fmt.Fprintln(u.Out)
	draw()
	for {
		r, _, err := reader.ReadRune()
		if err != nil {
			clear()
			return -1, false
		}
		switch r {
		case 3, 4: // Ctrl+C / Ctrl+D
			clear()
			return -1, false
		case '\r', '\n':
			matches := filterSelectItems(items, string(query))
			clear()
			if len(matches) == 0 {
				return -1, false
			}
			return matches[sel], true
		case 127, 8: // Backspace
			if len(query) > 0 {
				query = query[:len(query)-1]
				sel = 0
				offset = 0
				draw()
			}
		case 21: // Ctrl+U
			if len(query) > 0 {
				query = nil
				sel = 0
				offset = 0
				draw()
			}
		case 27: // Arrow or Esc
			seq := readEscSeq(f, reader)
			switch seq {
			case "[A", "OA": // Up
				matches := filterSelectItems(items, string(query))
				if len(matches) > 0 {
					sel = (sel - 1 + len(matches)) % len(matches)
					draw()
				}
			case "[B", "OB": // Down
				matches := filterSelectItems(items, string(query))
				if len(matches) > 0 {
					sel = (sel + 1) % len(matches)
					draw()
				}
			case "":
				if len(query) > 0 {
					query = nil
					sel = 0
					offset = 0
					draw()
				} else {
					clear()
					return -1, false
				}
			}
		default:
			if r >= 32 {
				query = append(query, r)
				sel = 0
				offset = 0
				draw()
			}
		}
	}
}

// readEscSeq reads terminal escape sequences reliably even when bytes split across reads on Termux/SSH.
func readEscSeq(f *os.File, reader *bufio.Reader) string {
	var b strings.Builder
	for b.Len() < 12 {
		if reader.Buffered() == 0 {
			fd := int(f.Fd())
			tv := syscall.Timeval{Usec: 45_000}
			var rfds syscall.FdSet
			rfds.Bits[fd/64] |= 1 << (uint(fd) % 64)
			n, err := syscall.Select(fd+1, &rfds, nil, nil, &tv)
			if err != nil || n <= 0 {
				break
			}
		}
		ch, err := reader.ReadByte()
		if err != nil {
			break
		}
		b.WriteByte(ch)
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || ch == '~' {
			break
		}
	}
	return b.String()
}

// Spinner renders OpenCode's iconic bidirectional Knight-Rider gradient block wave!
type Spinner struct {
	ui      *UI
	mu      sync.Mutex
	label   string
	preview string
	started time.Time
	stopCh  chan struct{}
	doneCh  chan struct{}
	active  bool
	lines   int
}

func (u *UI) StartSpinner(label string) *Spinner {
	s := &Spinner{
		ui:      u,
		label:   label,
		started: time.Now(),
		stopCh:  make(chan struct{}),
		doneCh:  make(chan struct{}),
	}
	if !u.IsTTY {
		return s
	}
	s.active = true
	fmt.Fprint(u.Out, "\033[?25l")
	go func() {
		defer close(s.doneCh)
		tick := time.NewTicker(55 * time.Millisecond)
		defer tick.Stop()
		frame := 0
		const barWidth = 8
		const cycle = (barWidth - 1) * 2
		for {
			select {
			case <-s.stopCh:
				s.clear()
				fmt.Fprint(u.Out, "\033[?25h")
				return
			case <-tick.C:
				s.mu.Lock()
				lbl := s.label
				prev := s.preview
				s.mu.Unlock()

				pos := frame % cycle
				forward := true
				if pos >= barWidth {
					pos = cycle - pos
					forward = false
				}
				var bar strings.Builder
				for i := 0; i < barWidth; i++ {
					dist := pos - i
					if !forward {
						dist = i - pos
					}
					if dist >= 0 && dist <= 3 {
						t := float64(dist) / 3.0
						c := lerpRGB(ColAccent, ColIndigo, t)
						ch := "■"
						if dist == 3 {
							ch = "▪"
						}
						bar.WriteString(u.fgRGB(c, ch))
					} else {
						bar.WriteString(u.fgRGB(ColDimBlock, "⬝"))
					}
				}
				elapsed := fmt.Sprintf("%.1fs", time.Since(s.started).Seconds())
				w := u.Width()
				avail := max(10, w-barWidth-len(elapsed)-6)
				line := "  " + bar.String() + " " + u.fgRGB(ColText, TruncRunes(lbl, avail)) + " " + u.fgRGB(ColMuted, elapsed)

				s.clear()
				fmt.Fprint(u.Out, line)
				s.lines = 1
				if prev != "" {
					fmt.Fprint(u.Out, "\n  "+u.fgRGB(ColIndigo, "┆ ")+u.fgRGB(ColMuted, TruncRunes(prev, max(12, w-6))))
					s.lines = 2
				}
				frame++
			}
		}
	}()
	return s
}

func (s *Spinner) clear() {
	if s.lines <= 0 {
		return
	}
	if s.lines > 1 {
		fmt.Fprintf(s.ui.Out, "\033[%dA", s.lines-1)
	}
	fmt.Fprint(s.ui.Out, "\r\033[J")
	s.lines = 0
}

func (s *Spinner) SetLabel(label string) {
	s.mu.Lock()
	s.label = label
	s.mu.Unlock()
}

func (s *Spinner) SetPreview(text string) {
	s.mu.Lock()
	t := strings.ReplaceAll(text, "\n", " ")
	t = strings.Join(strings.Fields(t), " ")
	if len([]rune(t)) > 48 {
		rs := []rune(t)
		t = "…" + string(rs[len(rs)-47:])
	}
	s.preview = t
	s.mu.Unlock()
}

func (s *Spinner) Stop() {
	if s == nil || !s.active {
		return
	}
	s.active = false
	close(s.stopCh)
	<-s.doneCh
}

// StreamRenderer streams styled Markdown with rounded code blocks, bold, inline code, and bullets.
type StreamRenderer struct {
	ui      *UI
	lineBuf strings.Builder
	inCode  bool
	started bool
}

func (u *UI) NewStreamRenderer() *StreamRenderer {
	return &StreamRenderer{ui: u}
}

func (r *StreamRenderer) Write(delta string) {
	if delta == "" {
		return
	}
	if !r.started {
		r.started = true
		fmt.Fprintln(r.ui.Out)
	}
	for _, ch := range delta {
		if ch == '\n' {
			r.flushLine(true)
			continue
		}
		r.lineBuf.WriteRune(ch)
	}
}

func (r *StreamRenderer) flushLine(withNL bool) {
	line := r.lineBuf.String()
	r.lineBuf.Reset()
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "```") {
		r.inCode = !r.inCode
		w := min(56, max(18, r.ui.Width()-4))
		if r.inCode {
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			if lang == "" {
				lang = "code"
			}
			dashes := max(2, w-visualLen(lang)-5)
			fmt.Fprint(r.ui.Out, r.ui.fgRGB(ColSubtle, "  ╭─ ")+r.ui.fgRGB(ColAccent, lang)+r.ui.fgRGB(ColSubtle, " "+strings.Repeat("─", dashes)))
		} else {
			fmt.Fprint(r.ui.Out, r.ui.fgRGB(ColSubtle, "  ╰"+strings.Repeat("─", max(2, w-2))))
		}
	} else if r.inCode {
		fmt.Fprint(r.ui.Out, r.ui.fgRGB(ColSubtle, "  │ ")+r.styleCodeLine(line))
	} else if strings.HasPrefix(line, "#") {
		heading := strings.TrimLeft(line, "# ")
		maxW := max(16, r.ui.Width()-3)
		wrapped := wrapLine(heading, maxW)
		for i, wl := range wrapped {
			if i > 0 {
				fmt.Fprintln(r.ui.Out)
			}
			fmt.Fprint(r.ui.Out, "  "+r.ui.boldRGB(ColAccent, wl))
		}
	} else if strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		indent := line[:len(line)-len(strings.TrimLeft(line, " "))]
		body := strings.TrimSpace(trimmed[2:])
		maxW := max(14, r.ui.Width()-5-len(indent))
		wrapped := wrapLine(body, maxW)
		for i, wl := range wrapped {
			if i > 0 {
				fmt.Fprint(r.ui.Out, "\n    "+indent+r.ui.styleInline(wl))
			} else {
				fmt.Fprint(r.ui.Out, "  "+indent+r.ui.fgRGB(ColAccent, "• ")+r.ui.styleInline(wl))
			}
		}
	} else {
		maxW := max(16, r.ui.Width()-3)
		wrapped := wrapLine(line, maxW)
		for i, wl := range wrapped {
			if i > 0 {
				fmt.Fprintln(r.ui.Out)
			}
			fmt.Fprint(r.ui.Out, "  "+r.styleInline(wl))
		}
	}
	if withNL {
		fmt.Fprintln(r.ui.Out)
	}
}

func (r *StreamRenderer) styleCodeLine(line string) string {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "#") {
		return r.ui.fgRGB(ColMuted, line)
	}
	return r.ui.fgRGB(ColText, line)
}

func (r *StreamRenderer) styleInline(s string) string {
	if !r.ui.Color {
		return s
	}
	var out strings.Builder
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		if rs[i] == '`' {
			end := -1
			for j := i + 1; j < len(rs); j++ {
				if rs[j] == '`' {
					end = j
					break
				}
			}
			if end > i {
				code := string(rs[i+1 : end])
				if r.ui.TrueColor {
					out.WriteString(r.ui.fgBgRGB(ColAccent, ColCodeBg, " "+code+" "))
				} else {
					out.WriteString(r.ui.fgRGB(ColAccent, code))
				}
				i = end
				continue
			}
		}
		if i+1 < len(rs) && rs[i] == '*' && rs[i+1] == '*' {
			end := -1
			for j := i + 2; j+1 < len(rs); j++ {
				if rs[j] == '*' && rs[j+1] == '*' {
					end = j
					break
				}
			}
			if end > i+2 {
				out.WriteString(r.ui.Bold(string(rs[i+2 : end])))
				i = end + 1
				continue
			}
		}
		out.WriteRune(rs[i])
	}
	return out.String()
}

func (r *StreamRenderer) Finish() {
	if r.lineBuf.Len() > 0 {
		r.flushLine(false)
	}
	if r.inCode {
		w := min(48, max(20, r.ui.Width()-4))
		fmt.Fprint(r.ui.Out, "\n"+r.ui.fgRGB(ColSubtle, "  ╰"+strings.Repeat("─", w-1)))
		r.inCode = false
	}
	if r.started {
		fmt.Fprintln(r.ui.Out)
	}
}

func wrapLine(s string, width int) []string {
	if width <= 4 || len([]rune(s)) <= width {
		return []string{s}
	}
	var out []string
	rs := []rune(s)
	for len(rs) > width {
		cut := width
		for i := width; i > width/2; i-- {
			if rs[i] == ' ' {
				cut = i
				break
			}
		}
		out = append(out, string(rs[:cut]))
		rs = []rune(strings.TrimLeft(string(rs[cut:]), " "))
	}
	if len(rs) > 0 {
		out = append(out, string(rs))
	}
	return out
}

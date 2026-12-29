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
	In     io.Reader
	Out    io.Writer
	Reader *bufio.Reader
	Color  bool
	IsTTY  bool
	mu     sync.Mutex
}

func New(in io.Reader, out io.Writer) *UI {
	isTTY := false
	if f, ok := out.(*os.File); ok {
		isTTY = isTerminal(f.Fd())
	}
	color := isTTY && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
	return &UI{
		In:     in,
		Out:    out,
		Reader: bufio.NewReader(in),
		Color:  color,
		IsTTY:  isTTY,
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

// Width returns the current terminal column count, tuned safely for mobile Termux.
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
func (u *UI) Dim(s string) string    { return u.style("90", s) }
func (u *UI) Accent(s string) string { return u.style("36", s) }
func (u *UI) Green(s string) string  { return u.style("32", s) }
func (u *UI) Red(s string) string    { return u.style("31", s) }
func (u *UI) Amber(s string) string  { return u.style("33", s) }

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
	if max <= 3 {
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

// Rule draws a single hairline rule clamped to terminal width.
func (u *UI) Rule(label string) string {
	w := u.Width()
	if w < 20 {
		w = 20
	}
	if label == "" {
		return u.Dim(strings.Repeat("─", w))
	}
	prefix := "── " + label + " "
	rem := w - len([]rune(prefix))
	if rem < 2 {
		rem = 2
	}
	return u.Dim(prefix + strings.Repeat("─", rem))
}

// PrintHeader renders a compact mobile-first banner (no wide ASCII art).
func (u *UI) PrintHeader(version, model, cwd, mode, cacheFmt string) {
	w := u.Width()
	shortCwd := ShortPath(cwd)
	badge := u.Accent("◆") + " " + u.Bold("RCode") + " " + u.Dim(version)
	modeTag := u.modeBadge(mode)
	if w >= 60 {
		fmt.Fprintf(u.Out, "\n%s  %s  %s\n", badge, modeTag, u.Dim("cache:"+cacheFmt))
		fmt.Fprintf(u.Out, "  %s  %s\n", u.Dim(TruncRunes(model, w/2)), u.Dim(TruncRunes(shortCwd, w/2)))
	} else {
		fmt.Fprintf(u.Out, "\n%s · %s\n", badge, modeTag)
		fmt.Fprintf(u.Out, "  %s\n", u.Dim(TruncRunes(model, w-4)))
		fmt.Fprintf(u.Out, "  %s · %s\n", u.Dim(TruncRunes(shortCwd, max(12, w-16))), u.Dim("c:"+cacheFmt))
	}
	fmt.Fprintf(u.Out, "  %s\n", u.Dim("/help cmds · /m model · /c compact"))
	fmt.Fprintln(u.Out, u.Rule(""))
}

func (u *UI) modeBadge(mode string) string {
	switch mode {
	case "auto":
		return u.Amber("auto")
	case "plan":
		return u.Accent("plan")
	default:
		return u.Green("ask")
	}
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func (u *UI) PrintInfo(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s\n", u.Dim(msg))
}

func (u *UI) PrintWarn(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.Amber("▲"), u.Amber(msg))
}

func (u *UI) PrintError(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.Red("✗"), msg)
}

func (u *UI) PrintOK(msg string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	fmt.Fprintf(u.Out, "  %s %s\n", u.Green("✓"), msg)
}

func (u *UI) PrintTool(name, meta string, isErr bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	w := u.Width()
	icon := u.Accent("▸")
	if isErr {
		icon = u.Red("▸")
	}
	text := name
	if meta != "" {
		text += " " + meta
	}
	text = TruncRunes(text, max(18, w-4))
	if isErr {
		fmt.Fprintf(u.Out, "  %s %s\n", icon, u.Red(text))
		return
	}
	fmt.Fprintf(u.Out, "  %s %s\n", icon, u.Dim(text))
}

func (u *UI) PrintStatusLine(input, cached, output, reasoning, steps int, cost float64, cur string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	parts := []string{FormatTokens(input) + " in"}
	if cached > 0 {
		parts[0] += " (" + FormatTokens(cached) + "⚡)"
	}
	outPart := FormatTokens(output) + " out"
	if reasoning > 0 {
		outPart += " (" + FormatTokens(reasoning) + "t)"
	}
	parts = append(parts, outPart)
	if steps > 1 {
		parts = append(parts, fmt.Sprintf("%d steps", steps))
	}
	if cs := FormatCost(cost, cur); cs != "" {
		parts = append(parts, cs)
	}
	fmt.Fprintf(u.Out, "  %s\n", u.Dim(strings.Join(parts, " · ")))
}

func (u *UI) PrintDiffPreview(preview string) {
	if preview == "" {
		return
	}
	w := u.Width()
	lines := strings.Split(preview, "\n")
	if len(lines) > 12 {
		lines = append(lines[:12], fmt.Sprintf("  ... (%d more lines)", len(lines)-12))
	}
	for _, l := range lines {
		l = TruncRunes(l, max(18, w-4))
		switch {
		case strings.HasPrefix(l, "+ "):
			fmt.Fprintf(u.Out, "  %s\n", u.Green(l))
		case strings.HasPrefix(l, "- "):
			fmt.Fprintf(u.Out, "  %s\n", u.Red(l))
		default:
			fmt.Fprintf(u.Out, "  %s\n", u.Dim(l))
		}
	}
}

// Prompt displays the thumb-friendly prompt marker.
func (u *UI) PrintPrompt(mode string, ctxPct int) {
	label := "› "
	if mode == "plan" {
		label = u.Accent("plan› ")
	} else if mode == "auto" {
		label = u.Amber("auto› ")
	} else {
		label = u.Accent("› ")
	}
	if ctxPct >= 65 {
		tag := u.Dim(fmt.Sprintf("%d%% ", ctxPct))
		if ctxPct >= 80 {
			tag = u.Amber(fmt.Sprintf("%d%% ", ctxPct))
		}
		fmt.Fprint(u.Out, "\n"+tag+label)
		return
	}
	fmt.Fprint(u.Out, "\n"+label)
}

// ReadInput reads one logical user message. Trailing '\' continues onto the next line.
func (u *UI) ReadInput(mode string, ctxPct int) (string, error) {
	u.PrintPrompt(mode, ctxPct)
	var lines []string
	for {
		line, err := u.Reader.ReadString('\n')
		if err != nil {
			if len(lines) > 0 || len(line) > 0 {
				lines = append(lines, strings.TrimRight(line, "\r\n"))
				return strings.Join(lines, "\n"), nil
			}
			return "", err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasSuffix(trimmed, "\\") {
			lines = append(lines, strings.TrimSuffix(trimmed, "\\"))
			fmt.Fprint(u.Out, u.Dim("… "))
			continue
		}
		lines = append(lines, trimmed)
		return strings.Join(lines, "\n"), nil
	}
}

// ReadPaste reads multi-line input until a single "." line (no Shift+Enter needed on mobile).
func (u *UI) ReadPaste() (string, error) {
	fmt.Fprintln(u.Out, u.Dim("  Paste text, end with a line containing only ."))
	var lines []string
	for {
		fmt.Fprint(u.Out, u.Dim("│ "))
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

// ReadChoice tries single-key tap on TTY (via stty) and falls back cleanly to Enter line mode.
func (u *UI) ReadChoice(prompt string) string {
	fmt.Fprint(u.Out, prompt)
	if f, ok := u.In.(*os.File); ok && isTerminal(f.Fd()) {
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
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = f
	saved, err := saveCmd.Output()
	if err != nil {
		return "", false
	}
	state := strings.TrimSpace(string(saved))
	rawCmd := exec.Command("stty", "-icanon", "-echo", "min", "1", "time", "0")
	rawCmd.Stdin = f
	if err := rawCmd.Run(); err != nil {
		return "", false
	}
	defer func() {
		restore := exec.Command("stty", state)
		restore.Stdin = f
		_ = restore.Run()
	}()
	var buf [1]byte
	n, err := f.Read(buf[:])
	if err != nil || n == 0 {
		return "", false
	}
	if buf[0] == 3 { // Ctrl+C
		return "n", true
	}
	if buf[0] == '\r' || buf[0] == '\n' {
		return "y", true
	}
	return string(buf[0]), true
}

// Select shows a compact numbered menu ideal for phone keyboards.
func (u *UI) Select(title string, items []string) (int, bool) {
	fmt.Fprintln(u.Out, "")
	fmt.Fprintln(u.Out, u.Bold("  "+title))
	w := u.Width()
	for i, item := range items {
		line := fmt.Sprintf("  %s %s", u.Accent(fmt.Sprintf("[%d]", i+1)), TruncRunes(item, max(16, w-8)))
		fmt.Fprintln(u.Out, line)
	}
	ans, err := u.AskLine(u.Dim("  Number (blank to cancel): "))
	if err != nil || ans == "" {
		return -1, false
	}
	idx, err := strconv.Atoi(ans)
	if err != nil || idx < 1 || idx > len(items) {
		u.PrintWarn("invalid selection")
		return -1, false
	}
	return idx - 1, true
}

// Spinner draws a single-line non-wrapping progress indicator.
type Spinner struct {
	ui      *UI
	mu      sync.Mutex
	label   string
	started time.Time
	stopCh  chan struct{}
	doneCh  chan struct{}
	active  bool
}

var brailleFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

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
	go func() {
		defer close(s.doneCh)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		i := 0
		for {
			select {
			case <-s.stopCh:
				fmt.Fprint(u.Out, "\r\033[2K")
				return
			case <-tick.C:
				s.mu.Lock()
				lbl := s.label
				s.mu.Unlock()
				elapsed := time.Since(s.started).Seconds()
				w := u.Width()
				line := fmt.Sprintf(" %s %s %.1fs", brailleFrames[i%len(brailleFrames)], lbl, elapsed)
				line = TruncRunes(line, max(16, w-1))
				fmt.Fprint(u.Out, "\r\033[2K"+u.Dim(line))
				i++
			}
		}
	}()
	return s
}

func (s *Spinner) SetLabel(label string) {
	s.mu.Lock()
	s.label = label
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

// StreamRenderer formats streamed markdown lightly while preserving mobile scroll-native UX.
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
	// Stream partial non-code prose immediately for responsiveness while holding back fence/heading prefixes.
	if !r.inCode && r.lineBuf.Len() > 0 {
		trimmed := strings.TrimLeft(r.lineBuf.String(), " ")
		if !strings.HasPrefix(trimmed, "`") && !strings.HasPrefix(r.lineBuf.String(), "#") {
			fmt.Fprint(r.ui.Out, r.lineBuf.String())
			r.lineBuf.Reset()
		}
	}
}

func (r *StreamRenderer) flushLine(withNL bool) {
	line := r.lineBuf.String()
	r.lineBuf.Reset()
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "```") {
		r.inCode = !r.inCode
		if r.inCode {
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			if lang != "" {
				fmt.Fprint(r.ui.Out, r.ui.Dim("┌─ "+lang))
			} else {
				fmt.Fprint(r.ui.Out, r.ui.Dim("┌─ code"))
			}
		} else {
			fmt.Fprint(r.ui.Out, r.ui.Dim("└─"))
		}
	} else if r.inCode {
		fmt.Fprint(r.ui.Out, r.ui.Dim("│ ")+line)
	} else if strings.HasPrefix(line, "#") {
		fmt.Fprint(r.ui.Out, r.ui.Bold(r.ui.Accent(line)))
	} else {
		fmt.Fprint(r.ui.Out, line)
	}
	if withNL {
		fmt.Fprintln(r.ui.Out)
	}
}

func (r *StreamRenderer) Finish() {
	if r.lineBuf.Len() > 0 {
		r.flushLine(false)
	}
	if r.started {
		fmt.Fprintln(r.ui.Out)
	}
}

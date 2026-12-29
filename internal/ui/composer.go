package ui

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"syscall"
)

type SlashCmd struct {
	Name    string
	Aliases []string
	Desc    string
}

type ReadResult struct {
	Text   string
	Quit   bool
	Cancel bool
}

// Composer provides an inline rounded OpenCode-style input box with live `/`
// slash-command autocomplete, history, cursor editing, and bracketed paste.
type Composer struct {
	UI       *UI
	Commands []SlashCmd
	History  []string
}

func NewComposer(u *UI, cmds []SlashCmd) *Composer {
	return &Composer{UI: u, Commands: cmds}
}

func (c *Composer) filterCommands(prefix string) []SlashCmd {
	q := strings.ToLower(strings.TrimPrefix(prefix, "/"))
	if strings.Contains(q, " ") {
		return nil
	}
	var exact, rest []SlashCmd
	for _, cmd := range c.Commands {
		name := strings.TrimPrefix(cmd.Name, "/")
		if q == "" || strings.HasPrefix(name, q) {
			exact = append(exact, cmd)
			continue
		}
		matched := false
		for _, a := range cmd.Aliases {
			if strings.HasPrefix(strings.TrimPrefix(a, "/"), q) {
				matched = true
				break
			}
		}
		if matched || strings.Contains(name, q) || strings.Contains(strings.ToLower(cmd.Desc), q) {
			rest = append(rest, cmd)
		}
	}
	return append(exact, rest...)
}

func (c *Composer) Read(mode, model string, ctxPct int) ReadResult {
	f, isFile := c.UI.In.(*os.File)
	if !isFile || !c.UI.IsInTTY || !c.UI.IsTTY {
		return c.readFallback(mode, ctxPct)
	}
	return c.readInteractive(f, mode, model, ctxPct)
}

func (c *Composer) readFallback(mode string, ctxPct int) ReadResult {
	label := "› "
	if mode == "plan" {
		label = "plan› "
	} else if mode == "auto" {
		label = "auto› "
	}
	if ctxPct >= 65 {
		label = fmt.Sprintf("%d%% %s", ctxPct, label)
	}
	fmt.Fprint(c.UI.Out, "\n"+label)
	var lines []string
	for {
		line, err := c.UI.Reader.ReadString('\n')
		if err != nil {
			if len(lines) > 0 || len(line) > 0 {
				lines = append(lines, strings.TrimRight(line, "\r\n"))
				return ReadResult{Text: strings.Join(lines, "\n")}
			}
			return ReadResult{Quit: true}
		}
		t := strings.TrimRight(line, "\r\n")
		if strings.HasSuffix(t, "\\") {
			lines = append(lines, strings.TrimSuffix(t, "\\"))
			fmt.Fprint(c.UI.Out, "… ")
			continue
		}
		lines = append(lines, t)
		text := strings.Join(lines, "\n")
		if strings.TrimSpace(text) != "" {
			c.History = append(c.History, text)
		}
		return ReadResult{Text: text}
	}
}

func (c *Composer) readInteractive(f *os.File, mode, model string, ctxPct int) ReadResult {
	restore, ok := enterRaw(f)
	if !ok {
		return c.readFallback(mode, ctxPct)
	}
	defer restore()

	// Enable bracketed paste so multi-line mobile pastes stay in one message.
	fmt.Fprint(c.UI.Out, "\033[?2004h")
	defer fmt.Fprint(c.UI.Out, "\033[?2004l")

	var buf []rune
	cursor := 0
	histIdx := len(c.History)
	var savedBuf []rune
	acSel := 0
	inPaste := false
	var pasteBuf strings.Builder
	ctrlCPending := false
	renderedLines := 0
	cursorLineOffset := 0

	clearRendered := func() {
		if renderedLines == 0 {
			return
		}
		if cursorLineOffset > 0 {
			fmt.Fprintf(c.UI.Out, "\033[%dA", cursorLineOffset)
		}
		fmt.Fprint(c.UI.Out, "\r\033[J")
		renderedLines = 0
		cursorLineOffset = 0
	}

	// renderBox builds the composer frame strictly <= w-1 cols so Termux never wraps borders.
	draw := func() {
		clearRendered()
		w := c.UI.Width()
		boxLines, inputCol := c.formatComposer(mode, model, ctxPct, buf, cursor, acSel, ctrlCPending, w)
		for i, l := range boxLines {
			if i > 0 {
				fmt.Fprintln(c.UI.Out)
			}
			fmt.Fprint(c.UI.Out, l)
		}
		renderedLines = len(boxLines)
		// Move cursor back up from last line (index len-1) to input line (index 1).
		up := len(boxLines) - 2
		if up > 0 {
			fmt.Fprintf(c.UI.Out, "\033[%dA", up)
		}
		fmt.Fprintf(c.UI.Out, "\r\033[%dC", inputCol)
		cursorLineOffset = 1
	}

	fmt.Fprintln(c.UI.Out)
	draw()

	reader := bufio.NewReader(f)
	for {
		r, _, err := reader.ReadRune()
		if err != nil {
			clearRendered()
			return ReadResult{Quit: true}
		}

		if inPaste {
			if r == 27 {
				// Check for bracketed paste end \x1b[201~
				seq := readEscSeq(f, reader)
				if seq == "[201~" {
					inPaste = false
					pasted := strings.ReplaceAll(pasteBuf.String(), "\r\n", "\n")
					pasted = strings.ReplaceAll(pasted, "\r", "\n")
					pasteBuf.Reset()
					ins := []rune(pasted)
					buf = append(buf[:cursor], append(ins, buf[cursor:]...)...)
					cursor += len(ins)
					draw()
					continue
				}
				pasteBuf.WriteRune(r)
				pasteBuf.WriteString(seq)
				continue
			}
			pasteBuf.WriteRune(r)
			continue
		}

		ctrlCPendingPrev := ctrlCPending
		ctrlCPending = false

		switch r {
		case 3: // Ctrl+C
			if len(buf) > 0 {
				buf = nil
				cursor = 0
				acSel = 0
				draw()
				continue
			}
			if ctrlCPendingPrev {
				clearRendered()
				return ReadResult{Quit: true}
			}
			ctrlCPending = true
			draw()

		case 4: // Ctrl+D
			if len(buf) == 0 {
				clearRendered()
				return ReadResult{Quit: true}
			}

		case '\r', '\n':
			text := string(buf)
			// If typing a partial slash command with an active match, execute the selected command!
			if strings.HasPrefix(text, "/") && !strings.Contains(text, " ") && !strings.Contains(text, "\n") {
				matches := c.filterCommands(text)
				if len(matches) > 0 && acSel >= 0 && acSel < len(matches) {
					exact := false
					for _, m := range matches {
						if m.Name == text {
							exact = true
							break
						}
						for _, a := range m.Aliases {
							if a == text {
								exact = true
								break
							}
						}
					}
					if !exact {
						text = matches[acSel].Name
					}
				}
			}
			// Trailing backslash = mobile multi-line continuation.
			if strings.HasSuffix(text, "\\") && !strings.HasPrefix(text, "/") {
				buf = append(buf[:len(buf)-1], '\n')
				cursor = len(buf)
				draw()
				continue
			}
			clearRendered()
			trimmed := strings.TrimSpace(text)
			if trimmed != "" {
				c.History = append(c.History, trimmed)
			}
			return ReadResult{Text: trimmed}

		case '\t': // Tab autocomplete
			text := string(buf)
			if strings.HasPrefix(text, "/") && !strings.Contains(text, " ") {
				matches := c.filterCommands(text)
				if len(matches) > 0 && acSel < len(matches) {
					buf = []rune(matches[acSel].Name)
					cursor = len(buf)
					draw()
				}
			}

		case 127, 8: // Backspace
			if cursor > 0 {
				buf = append(buf[:cursor-1], buf[cursor:]...)
				cursor--
				acSel = 0
				draw()
			}

		case 1: // Ctrl+A
			cursor = 0
			draw()
		case 5: // Ctrl+E
			cursor = len(buf)
			draw()
		case 21: // Ctrl+U
			buf = buf[cursor:]
			cursor = 0
			acSel = 0
			draw()
		case 23: // Ctrl+W
			if cursor > 0 {
				i := cursor
				for i > 0 && buf[i-1] == ' ' {
					i--
				}
				for i > 0 && buf[i-1] != ' ' {
					i--
				}
				buf = append(buf[:i], buf[cursor:]...)
				cursor = i
				acSel = 0
				draw()
			}

		case 27: // Escape / arrow / bracketed paste
			seq := readEscSeq(f, reader)
			text := string(buf)
			inAC := strings.HasPrefix(text, "/") && !strings.Contains(text, " ") && !strings.Contains(text, "\n") && len(c.filterCommands(text)) > 0
			switch seq {
			case "[A", "OA": // Up
				if inAC {
					matches := c.filterCommands(text)
					acSel = (acSel - 1 + len(matches)) % len(matches)
					draw()
				} else if histIdx > 0 {
					if histIdx == len(c.History) {
						savedBuf = append([]rune(nil), buf...)
					}
					histIdx--
					buf = []rune(c.History[histIdx])
					cursor = len(buf)
					draw()
				}
			case "[B", "OB": // Down
				if inAC {
					matches := c.filterCommands(text)
					acSel = (acSel + 1) % len(matches)
					draw()
				} else if histIdx < len(c.History) {
					histIdx++
					if histIdx == len(c.History) {
						buf = append([]rune(nil), savedBuf...)
					} else {
						buf = []rune(c.History[histIdx])
					}
					cursor = len(buf)
					draw()
				}
			case "[C", "OC": // Right
				if cursor < len(buf) {
					cursor++
					draw()
				}
			case "[D", "OD": // Left
				if cursor > 0 {
					cursor--
					draw()
				}
			case "[200~":
				inPaste = true
				pasteBuf.Reset()
			case "[H", "[1~":
				cursor = 0
				draw()
			case "[F", "[4~":
				cursor = len(buf)
				draw()
			case "[3~": // Delete
				if cursor < len(buf) {
					buf = append(buf[:cursor], buf[cursor+1:]...)
					draw()
				}
			}

		default:
			if r >= 32 {
				buf = append(buf[:cursor], append([]rune{r}, buf[cursor:]...)...)
				cursor++
				acSel = 0
				draw()
			}
		}
	}
}

// formatComposer builds the exact visual lines of the composer box and returns the
// 0-based cursor column offset inside the input line.
func (c *Composer) formatComposer(mode, model string, ctxPct int, buf []rune, cursor, acSel int, ctrlCPending bool, w int) ([]string, int) {
	inner := boxInner(w, 76)
	borderCol := ColSubtle
	if mode == "auto" {
		borderCol = ColAmber
	} else if mode == "plan" {
		borderCol = ColIndigo
	}

	// Top border: " ╭ <mode> · <model> ── <pct>% ╮" == exactly inner+5 <= w-1 cols.
	topRight := c.UI.fgRGB(ColMuted, fmt.Sprintf(" %d%% ", ctxPct))
	badge := c.UI.modeBadge(mode)
	modelMax := (inner + 2) - visualLen(" "+mode+" ·  ") - visualLen(topRight) - 1
	var topLeft string
	if modelMax >= 6 {
		topLeft = " " + badge + c.UI.fgRGB(ColMuted, " · "+TruncRunes(model, modelMax)+" ")
	} else {
		topLeft = " " + badge + " "
	}
	dashLen := (inner + 2) - visualLen(topLeft) - visualLen(topRight)
	if dashLen < 1 {
		dashLen = 1
	}
	top := " " + c.UI.fgRGB(borderCol, "╭") + topLeft + c.UI.fgRGB(borderCol, strings.Repeat("─", dashLen)) + topRight + c.UI.fgRGB(borderCol, "╮")

	// Input row: " │ › <inputCell> │" == exactly inner+5 <= w-1 cols.
	textStr := string(buf)
	displayRunes := buf
	isMulti := strings.Contains(textStr, "\n")
	if isMulti {
		lines := strings.Split(textStr, "\n")
		first := lines[0]
		displayRunes = []rune(fmt.Sprintf("%s [+%dL]", TruncRunes(first, max(6, inner-11)), len(lines)-1))
	}
	inputW := max(8, inner-2)
	viewStart := 0
	if !isMulti && len(displayRunes) > inputW {
		if cursor > inputW-1 {
			viewStart = cursor - (inputW - 1)
		}
		if viewStart > len(displayRunes)-inputW {
			viewStart = len(displayRunes) - inputW
		}
	}
	viewEnd := viewStart + inputW
	if viewEnd > len(displayRunes) {
		viewEnd = len(displayRunes)
	}
	visible := string(displayRunes[viewStart:viewEnd])
	var inputCell string
	if len(buf) == 0 {
		inputCell = padRightVisual(c.UI.fgRGB(ColSubtle, TruncRunes("Ask anything, or / …", inputW)), inputW)
	} else {
		inputCell = padRightVisual(c.UI.fgRGB(ColText, visible), inputW)
	}
	inputLine := " " + c.UI.fgRGB(borderCol, "│ ") + c.UI.fgRGB(ColAccent, "› ") + inputCell + c.UI.fgRGB(borderCol, " │")
	botLine := " " + c.UI.fgRGB(borderCol, "╰"+strings.Repeat("─", inner+2)+"╯")

	out := []string{top, inputLine, botLine}

	// Live slash-command autocomplete drawer.
	var matches []SlashCmd
	if strings.HasPrefix(textStr, "/") && !isMulti {
		matches = c.filterCommands(textStr)
	}
	if len(matches) > 0 {
		if acSel >= len(matches) {
			acSel = 0
		}
		if acSel < 0 {
			acSel = len(matches) - 1
		}
		maxRows := 6
		if len(matches) < maxRows {
			maxRows = len(matches)
		}
		start := 0
		if acSel >= maxRows {
			start = acSel - maxRows + 1
		}
		for i := start; i < start+maxRows && i < len(matches); i++ {
			m := matches[i]
			namePad := padRightVisual(m.Name, 9)
			desc := TruncRunes(m.Desc, max(6, inner-11))
			rowInner := padRightVisual("▸ "+namePad+desc, inner)
			if i == acSel {
				if c.UI.TrueColor {
					out = append(out, " "+c.UI.fgBgRGB(ColAccent, ColSelBg, " "+rowInner+" "))
				} else {
					out = append(out, "  "+c.UI.boldRGB(ColAccent, rowInner))
				}
			} else {
				out = append(out, "  "+c.UI.fgRGB(ColMuted, "  "+namePad)+c.UI.fgRGB(ColSubtle, desc))
			}
		}
	} else if ctrlCPending {
		out = append(out, "  "+c.UI.fgRGB(ColMuted, TruncRunes("press Ctrl+C again or /quit", inner)))
	}

	colOffset := 5 // " │ › " is 5 columns wide (0-based C shift lands right after '› ').
	if !isMulti {
		colOffset += cursor - viewStart
	} else {
		colOffset += len(displayRunes) - viewStart
	}
	return out, colOffset
}

// suppress unused warning guard
var _ = syscall.TIOCGWINSZ

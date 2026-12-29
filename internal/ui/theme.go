package ui

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// RGB represents a 24-bit color for OpenCode-style gradients and accents.
type RGB struct {
	R, G, B int
}

var (
	ColAccent   = RGB{255, 37, 65}   // #ff2541 brand red
	ColIndigo   = RGB{139, 125, 255} // soft indigo
	ColMint     = RGB{63, 185, 80}   // emerald green
	ColAmber    = RGB{227, 179, 65}  // warm amber
	ColCoral    = RGB{248, 81, 73}   // soft red
	ColText     = RGB{230, 237, 243} // crisp light slate
	ColMuted    = RGB{125, 133, 144} // secondary metadata
	ColSubtle   = RGB{72, 79, 88}    // hairline border
	ColDimBlock = RGB{48, 54, 61}    // idle spinner cell
	ColSurface  = RGB{24, 30, 38}    // subtle elevated card bg
	ColCodeBg   = RGB{20, 25, 32}    // inline code pill bg
	ColSelBg    = RGB{32, 46, 62}    // selected autocomplete row bg
)

func lerpRGB(a, b RGB, t float64) RGB {
	if t <= 0 {
		return a
	}
	if t >= 1 {
		return b
	}
	return RGB{
		R: a.R + int(float64(b.R-a.R)*t+0.5),
		G: a.G + int(float64(b.G-a.G)*t+0.5),
		B: a.B + int(float64(b.B-a.B)*t+0.5),
	}
}

func detectTrueColor() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	ct := strings.ToLower(os.Getenv("COLORTERM"))
	if strings.Contains(ct, "truecolor") || strings.Contains(ct, "24bit") {
		return true
	}
	// Termux and modern terminals support 24-bit ANSI even when COLORTERM is unset.
	if os.Getenv("TERMUX_VERSION") != "" || strings.Contains(strings.ToLower(os.Getenv("TERM")), "256color") {
		return true
	}
	return false
}

func (u *UI) fgRGB(c RGB, s string) string {
	if !u.Color || s == "" {
		return s
	}
	if u.TrueColor {
		return fmt.Sprintf("\033[38;2;%d;%d;%dm%s\033[39m", c.R, c.G, c.B, s)
	}
	return u.style(fallbackANSI(c), s)
}

func (u *UI) fgBgRGB(fg, bg RGB, s string) string {
	if !u.Color || s == "" {
		return s
	}
	if u.TrueColor {
		return fmt.Sprintf("\033[38;2;%d;%d;%d;48;2;%d;%d;%dm%s\033[0m", fg.R, fg.G, fg.B, bg.R, bg.G, bg.B, s)
	}
	return u.style(fallbackANSI(fg), s)
}

func (u *UI) boldRGB(c RGB, s string) string {
	if !u.Color || s == "" {
		return s
	}
	if u.TrueColor {
		return fmt.Sprintf("\033[1;38;2;%d;%d;%dm%s\033[0m", c.R, c.G, c.B, s)
	}
	return u.style("1;"+fallbackANSI(c), s)
}

func fallbackANSI(c RGB) string {
	switch {
	case c == ColCoral:
		return "31"
	case c == ColMint:
		return "32"
	case c == ColAmber:
		return "33"
	case c == ColAccent:
		return "36"
	case c == ColIndigo:
		return "35"
	case c == ColMuted || c == ColSubtle || c == ColDimBlock:
		return "90"
	default:
		return "37"
	}
}

// ProgressBar renders a sleek compact context gauge bar (e.g. ━━──────).
func (u *UI) ProgressBar(pct, width int) string {
	if width < 4 {
		width = 6
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	filled := (pct*width + 50) / 100
	if filled > width {
		filled = width
	}
	col := ColAccent
	if pct >= 85 {
		col = ColCoral
	} else if pct >= 65 {
		col = ColAmber
	}
	return u.fgRGB(col, strings.Repeat("━", filled)) + u.fgRGB(ColDimBlock, strings.Repeat("─", width-filled))
}

// RelativeTime formats unix timestamps compactly for mobile /resume lists.
func RelativeTime(unix int64) string {
	if unix <= 0 {
		return ""
	}
	d := time.Since(time.Unix(unix, 0))
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// visualLen counts runes excluding ANSI escape sequences.
func visualLen(s string) int {
	inEsc := false
	n := 0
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
		n++
	}
	return n
}

func padRightVisual(s string, width int) string {
	vl := visualLen(s)
	if vl >= width {
		return s
	}
	return s + strings.Repeat(" ", width-vl)
}

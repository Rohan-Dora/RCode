package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	rctx "github.com/Rohan-Dora/RCode/internal/context"
	"github.com/Rohan-Dora/RCode/internal/provider"
	"github.com/Rohan-Dora/RCode/internal/session"
)

type ActionDecision int

const (
	DecisionAllow ActionDecision = iota
	DecisionAllowAlways
	DecisionDeny
)

type PermissionRequest struct {
	Tool    string
	Title   string
	Detail  string
	Preview string // optional diff/snippet preview
}

type Result struct {
	Output  string
	Meta    string
	Preview string // optional compact card preview (diff / shell tail / top hits)
	IsError bool
}

// SummarizeCall extracts a short mobile-friendly label for the live running tool card.
func SummarizeCall(name, rawArgs string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(rawArgs), &m); err != nil {
		return ""
	}
	get := func(k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	}
	switch name {
	case "read", "edit", "write":
		return get("path")
	case "search":
		return get("pattern")
	case "files":
		if p := get("pattern"); p != "" {
			return p
		}
		return get("path")
	case "shell":
		c := strings.TrimSpace(get("cmd"))
		if len(c) > 40 {
			return c[:37] + "..."
		}
		return c
	default:
		return ""
	}
}

type Runner struct {
	Cwd        string
	Mode       string // ask | auto | plan
	MaxBytes   int
	MaxLines   int
	ShellSec   int
	Session    *session.Session
	Ask        func(PermissionRequest) ActionDecision
	allowEdits bool
	allowCmds  map[string]bool
}

func NewRunner(cwd, mode string, maxBytes, maxLines, shellSec int, sess *session.Session, ask func(PermissionRequest) ActionDecision) *Runner {
	if maxBytes <= 0 {
		maxBytes = 10240
	}
	if maxLines <= 0 {
		maxLines = 250
	}
	if shellSec <= 0 {
		shellSec = 30
	}
	return &Runner{
		Cwd:       cwd,
		Mode:      mode,
		MaxBytes:  maxBytes,
		MaxLines:  maxLines,
		ShellSec:  shellSec,
		Session:   sess,
		Ask:       ask,
		allowCmds: map[string]bool{},
	}
}

// Definitions returns 6 compact tool schemas (~750 tokens total).
func Definitions() []provider.ToolDef {
	return []provider.ToolDef{
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "read",
				Description: "Read UTF-8 file lines with numbers. Default max 200 lines.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":   map[string]any{"type": "string", "description": "File path"},
						"offset": map[string]any{"type": "integer", "description": "1-based start line"},
						"limit":  map[string]any{"type": "integer", "description": "Max lines to read"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "edit",
				Description: "Replace exact text in a file (must match once unless all=true).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
						"old":  map[string]any{"type": "string"},
						"new":  map[string]any{"type": "string"},
						"all":  map[string]any{"type": "boolean"},
					},
					"required": []string{"path", "old", "new"},
				},
			},
		},
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "write",
				Description: "Create or overwrite a file completely.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string"},
						"content": map[string]any{"type": "string"},
					},
					"required": []string{"path", "content"},
				},
			},
		},
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "search",
				Description: "Search text/regex in files under path (skips .git/node_modules/build).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"pattern": map[string]any{"type": "string"},
						"path":    map[string]any{"type": "string"},
						"regex":   map[string]any{"type": "boolean"},
					},
					"required": []string{"pattern"},
				},
			},
		},
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "files",
				Description: "List file paths under path with optional substring/glob pattern.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":    map[string]any{"type": "string"},
						"pattern": map[string]any{"type": "string"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: provider.ToolFunctionDef{
				Name:        "shell",
				Description: "Run a shell command in working directory (timeout default 30s).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"cmd":     map[string]any{"type": "string"},
						"timeout": map[string]any{"type": "integer"},
					},
					"required": []string{"cmd"},
				},
			},
		},
	}
}

func (r *Runner) Execute(ctx context.Context, name, rawArgs string) Result {
	switch name {
	case "read":
		return r.toolRead(rawArgs)
	case "edit":
		return r.toolEdit(rawArgs)
	case "write":
		return r.toolWrite(rawArgs)
	case "search":
		return r.toolSearch(ctx, rawArgs)
	case "files":
		return r.toolFiles(ctx, rawArgs)
	case "shell":
		return r.toolShell(ctx, rawArgs)
	default:
		return Result{Output: fmt.Sprintf("error: unknown tool %q", name), Meta: "unknown", IsError: true}
	}
}

func (r *Runner) resolvePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return r.Cwd
	}
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Clean(filepath.Join(r.Cwd, p))
}

func (r *Runner) relPath(abs string) string {
	if rel, err := filepath.Rel(r.Cwd, abs); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return abs
}

func (r *Runner) capOutput(out, meta string, isErr bool) Result {
	capped, truncated := rctx.Truncate(out, r.MaxBytes, r.MaxLines)
	if truncated && meta != "" {
		meta += " (truncated)"
	}
	return Result{Output: capped, Meta: meta, IsError: isErr}
}

func isBinary(b []byte) bool {
	check := b
	if len(check) > 4096 {
		check = check[:4096]
	}
	return bytes.IndexByte(check, 0) >= 0
}

func capFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func (r *Runner) checkEditPermission(tool, rel, preview string) bool {
	if r.Mode == "auto" || r.allowEdits || r.Ask == nil {
		return true
	}
	switch r.Ask(PermissionRequest{
		Tool:    tool,
		Title:   fmt.Sprintf("%s %s?", capFirst(tool), rel),
		Detail:  rel,
		Preview: preview,
	}) {
	case DecisionAllowAlways:
		r.allowEdits = true
		return true
	case DecisionAllow:
		return true
	default:
		return false
	}
}

func cmdPrefix(cmd string) string {
	fields := strings.Fields(strings.TrimSpace(cmd))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func (r *Runner) checkShellPermission(cmd string) bool {
	prefix := cmdPrefix(cmd)
	if prefix != "" && r.allowCmds[prefix] {
		return true
	}
	if r.Ask == nil {
		return true
	}
	switch r.Ask(PermissionRequest{
		Tool:   "shell",
		Title:  "Run shell?",
		Detail: cmd,
	}) {
	case DecisionAllowAlways:
		if prefix != "" {
			r.allowCmds[prefix] = true
		}
		return true
	case DecisionAllow:
		return true
	default:
		return false
	}
}

func (r *Runner) toolRead(raw string) Result {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
	}
	abs := r.resolvePath(args.Path)
	info, err := os.Stat(abs)
	if err != nil {
		return Result{Output: "error: " + err.Error(), Meta: r.relPath(abs), IsError: true}
	}
	if info.IsDir() {
		return Result{Output: "error: path is a directory; use files tool", Meta: r.relPath(abs), IsError: true}
	}
	if info.Size() > 5*1024*1024 {
		return Result{Output: fmt.Sprintf("error: file too large (%d bytes); use shell/search", info.Size()), Meta: r.relPath(abs), IsError: true}
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return Result{Output: "error: " + err.Error(), Meta: r.relPath(abs), IsError: true}
	}
	if isBinary(data) {
		return Result{Output: "error: binary file cannot be read as text", Meta: r.relPath(abs), IsError: true}
	}
	lines := strings.Split(string(data), "\n")
	total := len(lines)
	offset := args.Offset
	if offset <= 0 {
		offset = 1
	}
	if offset > total {
		return Result{Output: fmt.Sprintf("(empty: offset %d past end, file has %d lines)", offset, total), Meta: r.relPath(abs)}
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 200
	}
	end := offset - 1 + limit
	if end > total {
		end = total
	}
	var b strings.Builder
	rel := r.relPath(abs)
	b.WriteString(fmt.Sprintf("%s (lines %d-%d of %d)\n", rel, offset, end, total))
	for i := offset - 1; i < end; i++ {
		line := lines[i]
		if len(line) > 500 {
			line = line[:500] + "..."
		}
		b.WriteString(fmt.Sprintf("%4d│%s\n", i+1, line))
	}
	if end < total {
		b.WriteString(fmt.Sprintf("... (%d more lines; pass offset=%d)", total-end, end+1))
	}
	meta := fmt.Sprintf("%s:%d-%d/%d", rel, offset, end, total)
	return r.capOutput(strings.TrimRight(b.String(), "\n"), meta, false)
}

func makeMiniDiff(oldText, newText string) string {
	var b strings.Builder
	oldLines := strings.Split(oldText, "\n")
	newLines := strings.Split(newText, "\n")
	limit := 6
	for i, l := range oldLines {
		if i >= limit {
			b.WriteString(fmt.Sprintf("  ... (-%d more)\n", len(oldLines)-limit))
			break
		}
		b.WriteString("- " + l + "\n")
	}
	for i, l := range newLines {
		if i >= limit {
			b.WriteString(fmt.Sprintf("  ... (+%d more)\n", len(newLines)-limit))
			break
		}
		b.WriteString("+ " + l + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func (r *Runner) toolEdit(raw string) Result {
	if r.Mode == "plan" {
		return Result{Output: "error: edit blocked in plan mode (switch mode with /p)", Meta: "plan-blocked", IsError: true}
	}
	var args struct {
		Path string `json:"path"`
		Old  string `json:"old"`
		New  string `json:"new"`
		All  bool   `json:"all"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
	}
	if args.Old == "" {
		return Result{Output: "error: 'old' must not be empty", IsError: true}
	}
	if args.Old == args.New {
		return Result{Output: "error: 'old' and 'new' are identical", IsError: true}
	}
	abs := r.resolvePath(args.Path)
	rel := r.relPath(abs)
	data, err := os.ReadFile(abs)
	if err != nil {
		return Result{Output: "error: " + err.Error(), Meta: rel, IsError: true}
	}
	if isBinary(data) {
		return Result{Output: "error: refusing to edit binary file", Meta: rel, IsError: true}
	}
	src := string(data)
	count := strings.Count(src, args.Old)
	if count == 0 {
		return Result{Output: fmt.Sprintf("error: 'old' text not found in %s", rel), Meta: rel, IsError: true}
	}
	if count > 1 && !args.All {
		return Result{Output: fmt.Sprintf("error: 'old' matched %d places in %s (add context or set all=true)", count, rel), Meta: rel, IsError: true}
	}
	preview := makeMiniDiff(args.Old, args.New)
	if !r.checkEditPermission("edit", rel, preview) {
		return Result{Output: "user denied edit to " + rel, Meta: "denied " + rel, IsError: true}
	}
	if r.Session != nil {
		_ = r.Session.RecordBackup(abs, "edit")
	}
	var updated string
	if args.All {
		updated = strings.ReplaceAll(src, args.Old, args.New)
	} else {
		updated = strings.Replace(src, args.Old, args.New, 1)
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(abs); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.WriteFile(abs, []byte(updated), mode); err != nil {
		return Result{Output: "error: " + err.Error(), Meta: rel, IsError: true}
	}
	oldN := strings.Count(args.Old, "\n") + 1
	newN := strings.Count(args.New, "\n") + 1
	meta := fmt.Sprintf("%s  +%d -%d", rel, newN*count, oldN*count)
	return Result{Output: fmt.Sprintf("edited %s (%d replacement(s))", rel, count), Meta: meta, Preview: preview}
}

func (r *Runner) toolWrite(raw string) Result {
	if r.Mode == "plan" {
		return Result{Output: "error: write blocked in plan mode (switch mode with /p)", Meta: "plan-blocked", IsError: true}
	}
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
	}
	abs := r.resolvePath(args.Path)
	rel := r.relPath(abs)
	_, statErr := os.Stat(abs)
	action := "create"
	if statErr == nil {
		action = "overwrite"
	}
	preview := fmt.Sprintf("%s %s (%d bytes, %d lines)", action, rel, len(args.Content), strings.Count(args.Content, "\n")+1)
	if !r.checkEditPermission("write", rel, preview) {
		return Result{Output: "user denied write to " + rel, Meta: "denied " + rel, IsError: true}
	}
	if r.Session != nil {
		_ = r.Session.RecordBackup(abs, "write")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return Result{Output: "error: " + err.Error(), Meta: rel, IsError: true}
	}
	if err := os.WriteFile(abs, []byte(args.Content), 0o644); err != nil {
		return Result{Output: "error: " + err.Error(), Meta: rel, IsError: true}
	}
	lineCount := strings.Count(args.Content, "\n") + 1
	return Result{Output: fmt.Sprintf("wrote %s (%d bytes)", rel, len(args.Content)), Meta: fmt.Sprintf("%s  %d lines", rel, lineCount)}
}

var skipDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	".gradle":      true,
	".cache":       true,
	"__pycache__":  true,
	".venv":        true,
	"venv":         true,
}

func (r *Runner) toolSearch(ctx context.Context, raw string) Result {
	var args struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Regex   bool   `json:"regex"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
	}
	if args.Pattern == "" {
		return Result{Output: "error: pattern required", IsError: true}
	}
	var re *regexp.Regexp
	if args.Regex {
		var err error
		re, err = regexp.Compile(args.Pattern)
		if err != nil {
			return Result{Output: "error: invalid regex: " + err.Error(), IsError: true}
		}
	}
	root := r.resolvePath(args.Path)
	const maxMatches = 50
	var matches []string

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > 1024*1024 {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil || isBinary(data) {
			return nil
		}
		rel := r.relPath(p)
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			hit := false
			if re != nil {
				hit = re.MatchString(line)
			} else {
				hit = strings.Contains(strings.ToLower(line), strings.ToLower(args.Pattern))
			}
			if hit {
				trimmed := strings.TrimSpace(line)
				if len(trimmed) > 160 {
					trimmed = trimmed[:160] + "..."
				}
				matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, i+1, trimmed))
				if len(matches) >= maxMatches {
					return errors.New("limit")
				}
			}
		}
		return nil
	})
	if ctx.Err() != nil {
		return Result{Output: "search cancelled", IsError: true}
	}
	_ = err
	if len(matches) == 0 {
		return Result{Output: "no matches for " + args.Pattern, Meta: "search 0 hits"}
	}
	out := strings.Join(matches, "\n")
	if len(matches) >= maxMatches {
		out += fmt.Sprintf("\n... (capped at %d matches; narrow path or pattern)", maxMatches)
	}
	meta := fmt.Sprintf("%q (%d hits)", args.Pattern, len(matches))
	prevLines := matches
	if len(prevLines) > 3 {
		prevLines = prevLines[:3]
	}
	res := r.capOutput(out, meta, false)
	res.Preview = strings.Join(prevLines, "\n")
	return res
}

func (r *Runner) toolFiles(ctx context.Context, raw string) Result {
	var args struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
	}
	if strings.TrimSpace(raw) != "" && strings.TrimSpace(raw) != "{}" {
		if err := json.Unmarshal([]byte(raw), &args); err != nil {
			return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
		}
	}
	root := r.resolvePath(args.Path)
	pat := strings.ToLower(strings.TrimSpace(args.Pattern))
	const maxFiles = 150
	var out []string
	truncated := false

	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if p != root && skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel := r.relPath(p)
		if pat != "" {
			matched, _ := filepath.Match(pat, strings.ToLower(d.Name()))
			if !matched && !strings.Contains(strings.ToLower(rel), pat) {
				return nil
			}
		}
		out = append(out, rel)
		if len(out) >= maxFiles {
			truncated = true
			return errors.New("limit")
		}
		return nil
	})
	sort.Strings(out)
	if len(out) == 0 {
		return Result{Output: "no files found", Meta: "files 0"}
	}
	text := strings.Join(out, "\n")
	if truncated {
		text += fmt.Sprintf("\n... (capped at %d files; narrow path or pattern)", maxFiles)
	}
	return r.capOutput(text, fmt.Sprintf("files (%d)", len(out)), false)
}

func (r *Runner) toolShell(ctx context.Context, raw string) Result {
	if r.Mode == "plan" {
		return Result{Output: "error: shell blocked in plan mode (switch mode with /p)", Meta: "plan-blocked", IsError: true}
	}
	var args struct {
		Cmd     string `json:"cmd"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return Result{Output: "error: invalid arguments: " + err.Error(), IsError: true}
	}
	cmdStr := strings.TrimSpace(args.Cmd)
	if cmdStr == "" {
		return Result{Output: "error: empty cmd", IsError: true}
	}
	if !r.checkShellPermission(cmdStr) {
		return Result{Output: "user denied command: " + cmdStr, Meta: "denied shell", IsError: true}
	}
	timeoutSec := args.Timeout
	if timeoutSec <= 0 {
		timeoutSec = r.ShellSec
	}
	if timeoutSec > 300 {
		timeoutSec = 300
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	shellBin := "sh"
	if _, err := exec.LookPath("bash"); err == nil {
		shellBin = "bash"
	}
	cmd := exec.CommandContext(cctx, shellBin, "-c", cmdStr)
	cmd.Dir = r.Cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()

	shortCmd := cmdStr
	if len(shortCmd) > 36 {
		shortCmd = shortCmd[:33] + "..."
	}
	output := strings.TrimRight(buf.String(), "\n")
	if cctx.Err() == context.DeadlineExceeded {
		res := r.capOutput(output+"\n[timed out after "+fmt.Sprint(timeoutSec)+"s]", "timeout: "+shortCmd, true)
		res.Preview = tailLines(output, 4)
		return res
	}
	if err != nil {
		code := 1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
		msg := fmt.Sprintf("[exit %d]", code)
		if output != "" {
			msg = output + "\n" + msg
		}
		res := r.capOutput(msg, "exit "+fmt.Sprint(code)+": "+shortCmd, true)
		res.Preview = tailLines(output, 5)
		return res
	}
	if output == "" {
		return Result{Output: "(no output, exit 0)", Meta: shortCmd}
	}
	res := r.capOutput(output, shortCmd, false)
	res.Preview = tailLines(output, 4)
	return res
}

func tailLines(s string, max int) string {
	s = strings.TrimSpace(s)
	if s == "" || max <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	if len(lines) > max {
		lines = lines[len(lines)-max:]
	}
	return strings.Join(lines, "\n")
}

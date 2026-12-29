package app

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Rohan-Dora/RCode/internal/agent"
	"github.com/Rohan-Dora/RCode/internal/config"
	"github.com/Rohan-Dora/RCode/internal/provider"
	"github.com/Rohan-Dora/RCode/internal/session"
	"github.com/Rohan-Dora/RCode/internal/tools"
	"github.com/Rohan-Dora/RCode/internal/ui"
)

var slashCommands = []ui.SlashCmd{
	{Name: "/clear", Aliases: []string{"/cls", "/new", "/n"}, Desc: "Clear screen & start new chat"},
	{Name: "/resume", Aliases: []string{"/s", "/sessions"}, Desc: "Browse & search chat history"},
	{Name: "/model", Aliases: []string{"/m"}, Desc: "Search & switch model (live)"},
	{Name: "/compact", Aliases: []string{"/c"}, Desc: "Compact conversation history"},
	{Name: "/usage", Aliases: []string{"/u", "/cost"}, Desc: "Tokens, cache-hit & cost"},
	{Name: "/mode", Aliases: []string{"/p"}, Desc: "Cycle ask / auto / plan"},
	{Name: "/diff", Aliases: []string{"/d"}, Desc: "Show git diff summary"},
	{Name: "/undo", Aliases: []string{"/r"}, Desc: "Undo last file edit"},
	{Name: "/cache", Aliases: []string{"/k"}, Desc: "Toggle prompt cache mode"},
	{Name: "/budget", Aliases: []string{"/b"}, Desc: "Set session token budget"},
	{Name: "/paste", Desc: "Multi-line paste input"},
	{Name: "/copy", Desc: "Copy last reply (Termux)"},
	{Name: "/setup", Desc: "API & Velona setup wizard"},
	{Name: "/help", Aliases: []string{"/?", "/h"}, Desc: "Show commands"},
	{Name: "/quit", Aliases: []string{"/q", "/exit"}, Desc: "Exit RCode"},
}

type modelCache struct {
	mu    sync.Mutex
	lists map[string][]string
}

func newModelCache() *modelCache {
	return &modelCache{lists: map[string][]string{}}
}

func (mc *modelCache) get(provName string, p config.ProviderConfig, client *provider.Client, u *ui.UI) []string {
	key := provName + "|" + p.BaseURL
	mc.mu.Lock()
	if cached, ok := mc.lists[key]; ok {
		mc.mu.Unlock()
		return cached
	}
	mc.mu.Unlock()
	if config.ResolveAPIKey(p) == "" {
		return nil
	}
	spin := u.StartSpinner("fetching models from " + provName + "…")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	ids, err := client.ListModels(ctx, p)
	cancel()
	spin.Stop()
	if err != nil || len(ids) == 0 {
		return nil
	}
	sort.Strings(ids)
	mc.mu.Lock()
	mc.lists[key] = ids
	mc.mu.Unlock()
	return ids
}

func Run(args []string) int {
	u := ui.New(os.Stdin, os.Stdout)

	if len(args) > 0 {
		switch args[0] {
		case "version", "--version", "-v":
			fmt.Printf("rcode %s (%s/%s)\n", config.Version, runtime.GOOS, runtime.GOARCH)
			return 0
		case "help", "--help", "-h":
			printCLIHelp(u)
			return 0
		case "doctor":
			return runDoctor(u)
		case "setup":
			return runSetup(u)
		case "run":
			args = args[1:]
		}
	}

	fs := flag.NewFlagSet("rcode", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	promptFlag := fs.String("p", "", "One-shot prompt (non-interactive)")
	modelFlag := fs.String("m", "", "Model ID or alias override")
	modeFlag := fs.String("mode", "", "Permission mode: ask | auto | plan")
	resumeFlag := fs.String("resume", "", "Resume session ID")
	noSave := fs.Bool("no-save", false, "Do not persist session to disk")
	autoYes := fs.Bool("y", false, "Auto-approve edits & shell (for scripts)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, exists, err := config.Load()
	if err != nil {
		u.PrintError(err.Error())
		return 1
	}
	if *modeFlag != "" {
		switch *modeFlag {
		case "ask", "auto", "plan":
			cfg.Mode = *modeFlag
		default:
			u.PrintError("invalid -mode (use ask, auto, or plan)")
			return 2
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}
	modelRef := cfg.DefaultModel
	if *modelFlag != "" {
		modelRef = *modelFlag
	}
	model, prov, err := cfg.FindModel(modelRef)
	if err != nil {
		u.PrintError(err.Error())
		return 1
	}

	var sess *session.Session
	dataDir := config.DataDir()
	if *noSave {
		sess = session.NewInMemory(cwd, model.ID)
	} else if *resumeFlag != "" {
		sess, err = session.Load(dataDir, *resumeFlag)
		if err != nil {
			u.PrintError("cannot load session: " + err.Error())
			return 1
		}
		if *modelFlag == "" && sess.Meta.Model != "" {
			if m, p, ferr := cfg.FindModel(sess.Meta.Model); ferr == nil {
				model, prov = m, p
			}
		}
	} else {
		sess, err = session.Create(dataDir, cwd, model.ID)
		if err != nil {
			u.PrintError("cannot create session: " + err.Error())
			return 1
		}
	}

	askFn := func(req tools.PermissionRequest) tools.ActionDecision {
		if *autoYes {
			return tools.DecisionAllow
		}
		choice := u.PrintPermissionCard(req.Title, req.Detail, req.Preview)
		switch choice {
		case "y", "yes":
			return tools.DecisionAllow
		case "a", "always":
			return tools.DecisionAllowAlways
		default:
			return tools.DecisionDeny
		}
	}

	client := provider.NewClient()
	runner := tools.NewRunner(cwd, cfg.Mode, cfg.ToolMaxBytes, cfg.ToolMaxLines, cfg.ShellTimeoutSec, sess, askFn)
	ag := agent.New(&cfg, client, sess, runner, u, model, prov)
	mc := newModelCache()

	// One-shot mode (-p or trailing positional prompt).
	oneShot := strings.TrimSpace(*promptFlag)
	if oneShot == "" && fs.NArg() > 0 {
		oneShot = strings.TrimSpace(strings.Join(fs.Args(), " "))
	}
	if oneShot != "" {
		if config.ResolveAPIKey(prov) == "" {
			u.PrintError("missing API key — run `rcode setup` or export " + envLabel(prov))
			return 1
		}
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if err := ag.RunTurn(ctx, oneShot); err != nil {
			return 1
		}
		return 0
	}

	// Interactive animated mobile-first REPL.
	if !exists {
		u.PrintInfo("first run? type /setup to configure velona.in or any OpenAI-compatible API")
	}
	u.PrintHeader(config.Version, ag.Model.DisplayName(), cwd, ag.Tools.Mode, ag.Provider.EffectiveCacheFormat(), ag.ContextPercent())
	if config.ResolveAPIKey(ag.Provider) == "" {
		u.PrintWarn("no API key set (" + envLabel(ag.Provider) + ") — run /setup")
	}

	// Replay preview when launched directly with -resume <id>.
	if *resumeFlag != "" && len(sess.Messages) > 0 {
		replayRecent(u, sess)
	}

	composer := ui.NewComposer(u, slashCommands)
	var mu sync.Mutex
	var activeCancel context.CancelFunc
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		for range sigCh {
			mu.Lock()
			c := activeCancel
			mu.Unlock()
			if c != nil {
				c()
				continue
			}
			fmt.Fprint(u.Out, "\033[?25h\n")
			os.Exit(0)
		}
	}()

	for {
		res := composer.Read(ag.Tools.Mode, ag.Model.DisplayName(), ag.ContextPercent())
		if res.Quit {
			u.PrintInfo("bye")
			return 0
		}
		trimmed := strings.TrimSpace(res.Text)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "/") || trimmed == "exit" || trimmed == "quit" {
			quit := handleCommand(trimmed, u, ag, &cfg, dataDir, mc, &mu, &activeCancel)
			if quit {
				return 0
			}
			continue
		}
		if config.ResolveAPIKey(ag.Provider) == "" {
			u.PrintWarn("missing API key — run /setup or export " + envLabel(ag.Provider))
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		mu.Lock()
		activeCancel = cancel
		mu.Unlock()
		_ = ag.RunTurn(ctx, trimmed)
		cancel()
		mu.Lock()
		activeCancel = nil
		mu.Unlock()
	}
}

func envLabel(p config.ProviderConfig) string {
	if p.APIKeyEnv != "" {
		return p.APIKeyEnv
	}
	return "VELONA_API_KEY"
}

func handleCommand(raw string, u *ui.UI, ag *agent.Agent, cfg *config.Config, dataDir string, mc *modelCache, mu *sync.Mutex, activeCancel *context.CancelFunc) bool {
	parts := strings.Fields(raw)
	cmd := strings.ToLower(parts[0])
	arg := ""
	if len(parts) > 1 {
		arg = strings.TrimSpace(strings.TrimPrefix(raw, parts[0]))
	}

	switch cmd {
	case "/q", "/quit", "exit", "quit":
		u.PrintInfo("bye")
		return true

	case "/help", "/?", "/h":
		printMobileHelp(u)

	case "/clear", "/cls", "/n", "/new":
		s, err := session.Create(dataDir, ag.Tools.Cwd, ag.Model.ID)
		if err != nil {
			u.PrintError(err.Error())
			return false
		}
		ag.Session = s
		ag.Tools.Session = s
		ag.LastReply = ""
		ag.ResetWarnings()
		u.ClearScreen()
		u.PrintHeader(config.Version, ag.Model.DisplayName(), ag.Tools.Cwd, ag.Tools.Mode, ag.Provider.EffectiveCacheFormat(), 0)
		u.PrintOK("started a fresh chat")

	case "/resume", "/s", "/sessions":
		switchSession(u, ag, cfg, dataDir, arg)

	case "/m", "/model":
		switchModel(u, ag, cfg, mc, arg)

	case "/p", "/mode":
		switchMode(u, ag, cfg, arg)

	case "/u", "/usage", "/cost":
		printUsage(u, ag)

	case "/c", "/compact":
		ctx, cancel := context.WithCancel(context.Background())
		mu.Lock()
		*activeCancel = cancel
		mu.Unlock()
		if err := ag.Compact(ctx); err != nil {
			u.PrintError(err.Error())
		}
		cancel()
		mu.Lock()
		*activeCancel = nil
		mu.Unlock()

	case "/r", "/undo":
		msg, err := ag.Session.UndoLast()
		if err != nil {
			u.PrintWarn(err.Error())
		} else {
			u.PrintOK(msg)
		}

	case "/d", "/diff":
		showGitDiff(u, ag.Tools.Cwd)

	case "/k", "/cache":
		toggleCache(u, ag, cfg, arg)

	case "/b", "/budget":
		handleBudget(u, cfg, arg)

	case "/copy":
		copyLastReply(u, ag.LastReply)

	case "/paste":
		text, err := u.ReadPaste()
		if err != nil {
			u.PrintError(err.Error())
			return false
		}
		if strings.TrimSpace(text) == "" {
			u.PrintInfo("nothing pasted")
			return false
		}
		if config.ResolveAPIKey(ag.Provider) == "" {
			u.PrintWarn("missing API key — run /setup or export " + envLabel(ag.Provider))
			return false
		}
		ctx, cancel := context.WithCancel(context.Background())
		mu.Lock()
		*activeCancel = cancel
		mu.Unlock()
		_ = ag.RunTurn(ctx, text)
		cancel()
		mu.Lock()
		*activeCancel = nil
		mu.Unlock()

	case "/setup":
		if runSetup(u) == 0 {
			if next, _, err := config.Load(); err == nil {
				*cfg = next
				if m, p, ferr := cfg.FindModel(cfg.DefaultModel); ferr == nil {
					ag.Model, ag.Provider = m, p
					u.PrintOK("reloaded config · model: " + m.DisplayName())
				}
			}
		}

	default:
		u.PrintWarn("unknown command: " + cmd + " (type / for menu)")
	}
	return false
}

func printMobileHelp(u *ui.UI) {
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("commands"))
	for _, c := range slashCommands {
		name := c.Name
		if len(c.Aliases) > 0 {
			name += " " + u.Dim("("+c.Aliases[0]+")")
		}
		fmt.Fprintf(u.Out, "  %s  %s\n", u.Accent(name), u.Dim(c.Desc))
	}
	fmt.Fprintln(u.Out, "  "+u.Dim("Tips: type / for live menu · ↑↓ move · \\ newline"))
}

func printCLIHelp(u *ui.UI) {
	fmt.Fprintf(u.Out, `RCode %s — lightweight mobile-first agentic CLI for Termux

Usage:
  rcode                    Start interactive session
  rcode -p "task"          Run one-shot prompt
  rcode setup              Configure Velona / OpenAI-compatible API
  rcode doctor             Check Termux TLS, DNS, config, tools
  rcode version            Print version

Flags:
  -m <id>       Override model
  -mode <m>     ask | auto | plan
  -resume <id>  Resume saved session
  -no-save      Do not write session to disk
  -y            Auto-approve edits and shell
`, config.Version)
}

func switchModel(u *ui.UI, ag *agent.Agent, cfg *config.Config, mc *modelCache, arg string) {
	if arg != "" {
		m, p, err := cfg.FindModel(arg)
		if err != nil {
			u.PrintError(err.Error())
			return
		}
		ag.Model, ag.Provider = m, p
		ag.Session.Meta.Model = m.ID
		u.PrintOK("model → " + m.DisplayName())
		return
	}

	seen := map[string]bool{}
	var items []ui.SelectItem
	var refs []config.ModelConfig

	// Configured models first.
	for _, m := range cfg.Models {
		key := m.Provider + "/" + m.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		mark := ""
		if m.ID == ag.Model.ID && m.Provider == ag.Model.Provider {
			mark = " ★"
		}
		items = append(items, ui.SelectItem{
			Label:  m.DisplayName() + mark,
			Detail: fmt.Sprintf("%s · %dk", m.Provider, m.EffectiveContextLimit()/1000),
			Search: m.ID + " " + m.Alias + " " + m.Provider,
		})
		refs = append(refs, m)
	}

	// Merge live models from active provider (e.g. all 300+ Velona models) for instant fuzzy search!
	live := mc.get(ag.Model.Provider, ag.Provider, ag.Client, u)
	for _, id := range live {
		key := ag.Model.Provider + "/" + id
		if seen[key] {
			continue
		}
		seen[key] = true
		items = append(items, ui.SelectItem{
			Label:  id,
			Detail: ag.Model.Provider,
			Search: id + " " + ag.Model.Provider,
		})
		refs = append(refs, config.ModelConfig{
			ID:           id,
			Provider:     ag.Model.Provider,
			ContextLimit: config.DefaultContextLimit,
			MaxOutput:    config.DefaultMaxOutput,
			Currency:     ag.Model.EffectiveCurrency(),
		})
	}

	items = append(items, ui.SelectItem{Label: "Custom model ID…", Detail: "manual"})
	idx, ok := u.SelectSearch("Models (type to search)", items, "search e.g. claude, deepseek, qwen…")
	if !ok {
		return
	}
	if idx == len(refs) {
		id, err := u.AskLine(u.Dim("  Model ID: "))
		if err != nil || id == "" {
			return
		}
		m, p, err := cfg.FindModel(id)
		if err != nil {
			u.PrintError(err.Error())
			return
		}
		ag.Model, ag.Provider = m, p
		ag.Session.Meta.Model = m.ID
		u.PrintOK("model → " + m.ID)
		return
	}
	chosen := refs[idx]
	p, okProv := cfg.Providers[chosen.Provider]
	if !okProv {
		p = ag.Provider
	}
	ag.Model, ag.Provider = chosen, p
	ag.Session.Meta.Model = chosen.ID
	u.PrintOK("model → " + chosen.DisplayName())
}

func switchMode(u *ui.UI, ag *agent.Agent, cfg *config.Config, arg string) {
	order := []string{"ask", "auto", "plan"}
	next := arg
	if next == "" {
		for i, m := range order {
			if m == ag.Tools.Mode {
				next = order[(i+1)%len(order)]
				break
			}
		}
	}
	if next != "ask" && next != "auto" && next != "plan" {
		u.PrintWarn("use /mode ask | auto | plan")
		return
	}
	ag.Tools.Mode = next
	cfg.Mode = next
	u.PrintOK("mode → " + next)
}

func printUsage(u *ui.UI, ag *agent.Agent) {
	t := ag.Session.Totals
	hitRate := 0
	if t.InputTokens > 0 {
		hitRate = (t.CachedTokens * 100) / t.InputTokens
	}
	pct := ag.ContextPercent()
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("usage"))
	fmt.Fprintf(u.Out, "  model   : %s\n", ag.Model.DisplayName())
	fmt.Fprintf(u.Out, "  context : %s %d%% (%s / %s)\n", u.ProgressBar(pct, 10), pct, ui.FormatTokens(ag.Session.LastInput), ui.FormatTokens(ag.Model.EffectiveContextLimit()))
	fmt.Fprintf(u.Out, "  input   : %s (cached %s · %d%%)\n", ui.FormatTokens(t.InputTokens), ui.FormatTokens(t.CachedTokens), hitRate)
	fmt.Fprintf(u.Out, "  output  : %s (thinking %s)\n", ui.FormatTokens(t.OutputTokens), ui.FormatTokens(t.ReasoningTokens))
	fmt.Fprintf(u.Out, "  steps   : %d · pruned tools: %d\n", t.Steps, ag.PrunedLast)
	if cs := ui.FormatCost(t.Cost, ag.Model.EffectiveCurrency()); cs != "" {
		fmt.Fprintf(u.Out, "  cost    : %s\n", cs)
	}
	fmt.Fprintf(u.Out, "  cache   : %s (key:%v)\n", provider.ResolveCacheFormat(ag.Provider.EffectiveCacheFormat(), ag.Model.ID), ag.Provider.ShouldSendCacheKey())
}

func showGitDiff(u *ui.UI, cwd string) {
	cmd := exec.Command("git", "diff", "--stat")
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	if err != nil {
		u.PrintWarn("not a git repo or git unavailable")
		return
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		u.PrintInfo("working tree clean")
		return
	}
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("git diff"))
	for _, l := range strings.Split(s, "\n") {
		fmt.Fprintln(u.Out, "  "+ui.TruncRunes(l, max(20, u.Width()-4)))
	}
}

func switchSession(u *ui.UI, ag *agent.Agent, cfg *config.Config, dataDir, arg string) {
	if arg != "" {
		loaded, err := session.Load(dataDir, arg)
		if err != nil {
			u.PrintError("cannot load session: " + err.Error())
			return
		}
		applySession(u, ag, cfg, loaded)
		return
	}
	list, err := session.List(dataDir, 100)
	if err != nil || len(list) == 0 {
		u.PrintInfo("no saved sessions yet")
		return
	}
	items := make([]ui.SelectItem, 0, len(list))
	for _, s := range list {
		title := s.Meta.Title
		if s.Meta.ID == ag.Session.Meta.ID {
			title += " ★"
		}
		detail := fmt.Sprintf("%s · %s", ui.RelativeTime(s.Meta.UpdatedAt), ui.FormatTokens(s.Totals.TotalTokens()))
		if s.Totals.TotalTokens() == 0 {
			detail = fmt.Sprintf("%s · %dm", ui.RelativeTime(s.Meta.UpdatedAt), s.MsgCount)
		}
		items = append(items, ui.SelectItem{
			Label:  title,
			Detail: detail,
			Search: s.Meta.ID + " " + s.Meta.Model + " " + s.Meta.Cwd,
		})
	}
	idx, ok := u.SelectSearch("Resume chat (↑↓ · type search)", items, "search chat title or model…")
	if !ok {
		return
	}
	loaded, err := session.Load(dataDir, list[idx].Meta.ID)
	if err != nil {
		u.PrintError(err.Error())
		return
	}
	applySession(u, ag, cfg, loaded)
}

func applySession(u *ui.UI, ag *agent.Agent, cfg *config.Config, loaded *session.Session) {
	ag.Session = loaded
	ag.Tools.Session = loaded
	ag.ResetWarnings()
	if m, p, ferr := cfg.FindModel(loaded.Meta.Model); ferr == nil {
		ag.Model, ag.Provider = m, p
	}
	u.ClearScreen()
	u.PrintHeader(config.Version, ag.Model.DisplayName(), ag.Tools.Cwd, ag.Tools.Mode, ag.Provider.EffectiveCacheFormat(), ag.ContextPercent())
	u.PrintOK("resumed: " + loaded.Meta.Title)
	replayRecent(u, loaded)
}

func replayRecent(u *ui.UI, s *session.Session) {
	var shown []session.Message
	for i := len(s.Messages) - 1; i >= 0 && len(shown) < 4; i-- {
		m := s.Messages[i]
		if (m.Role == "user" || m.Role == "assistant") && strings.TrimSpace(m.Content) != "" {
			shown = append([]session.Message{m}, shown...)
		}
	}
	if len(shown) == 0 {
		return
	}
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("recent"))
	for _, m := range shown {
		if m.Role == "user" {
			u.PrintUserBubble(ui.TruncRunes(strings.ReplaceAll(m.Content, "\n", " "), 120))
			continue
		}
		text := strings.TrimSpace(m.Content)
		if len([]rune(text)) > 240 {
			text = ui.TruncRunes(text, 240)
		}
		fmt.Fprintln(u.Out, "  "+u.Dim(text))
	}
}

func toggleCache(u *ui.UI, ag *agent.Agent, cfg *config.Config, arg string) {
	modes := []string{"auto", "anthropic", "alibaba", "none"}
	next := strings.ToLower(strings.TrimSpace(arg))
	if next == "" {
		cur := ag.Provider.EffectiveCacheFormat()
		for i, m := range modes {
			if m == cur {
				next = modes[(i+1)%len(modes)]
				break
			}
		}
	}
	if next != "auto" && next != "anthropic" && next != "alibaba" && next != "none" {
		u.PrintWarn("use /cache auto | anthropic | alibaba | none")
		return
	}
	ag.Provider.CacheFormat = next
	cfg.Providers[ag.Model.Provider] = ag.Provider
	u.PrintOK("cache_format → " + next + " (effective: " + provider.ResolveCacheFormat(next, ag.Model.ID) + ")")
}

func handleBudget(u *ui.UI, cfg *config.Config, arg string) {
	if arg == "" {
		u.PrintInfo(fmt.Sprintf("budget: tokens=%d cost=%.2f (use /budget 50000 or /budget 0)", cfg.SessionBudgetTokens, cfg.SessionBudgetCost))
		return
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 0 {
		u.PrintWarn("use /budget <max_tokens> (0 = unlimited)")
		return
	}
	cfg.SessionBudgetTokens = n
	_ = config.Save(*cfg)
	if n == 0 {
		u.PrintOK("token budget disabled")
	} else {
		u.PrintOK("token budget → " + ui.FormatTokens(n))
	}
}

func copyLastReply(u *ui.UI, reply string) {
	if strings.TrimSpace(reply) == "" {
		u.PrintInfo("no reply to copy yet")
		return
	}
	bin, err := exec.LookPath("termux-clipboard-set")
	if err != nil {
		u.PrintWarn("termux-clipboard-set not found (pkg install termux-api)")
		return
	}
	cmd := exec.Command(bin)
	cmd.Stdin = strings.NewReader(reply)
	if err := cmd.Run(); err != nil {
		u.PrintError("clipboard failed: " + err.Error())
		return
	}
	u.PrintOK("copied last reply")
}

func runSetup(u *ui.UI) int {
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("RCode setup"))
	cfg, _, _ := config.Load()

	presets := []string{
		"Velona (velona.in/v1 · INR prepaid)",
		"OpenRouter (openrouter.ai/api/v1)",
		"OpenAI (api.openai.com/v1)",
		"Custom OpenAI-compatible URL",
	}
	idx, ok := u.Select("Choose provider", presets)
	if !ok {
		return 1
	}

	pName := "velona"
	baseURL := config.DefaultBaseURL
	envName := "VELONA_API_KEY"
	cur := "₹"
	switch idx {
	case 1:
		pName, baseURL, envName, cur = "openrouter", "https://openrouter.ai/api/v1", "OPENROUTER_API_KEY", "$"
	case 2:
		pName, baseURL, envName, cur = "openai", "https://api.openai.com/v1", "OPENAI_API_KEY", "$"
	case 3:
		n, _ := u.AskLine(u.Dim("  Provider name [custom]: "))
		if n != "" {
			pName = strings.ToLower(n)
		} else {
			pName = "custom"
		}
		b, _ := u.AskLine(u.Dim("  Base URL (with /v1): "))
		if b == "" {
			u.PrintError("base URL required")
			return 1
		}
		baseURL = strings.TrimRight(b, "/")
		envName = strings.ToUpper(strings.ReplaceAll(pName, "-", "_")) + "_API_KEY"
		cur = "$"
	}

	existingKey := os.Getenv(envName)
	prompt := fmt.Sprintf("  API key (blank = read $%s): ", envName)
	if existingKey != "" {
		prompt = fmt.Sprintf("  API key (blank = keep $%s): ", envName)
	}
	apiKey, _ := u.AskLine(u.Dim(prompt))

	sendKey := true
	includeUsage := true
	pCfg := config.ProviderConfig{
		BaseURL:      baseURL,
		APIKey:       apiKey,
		APIKeyEnv:    envName,
		CacheFormat:  "auto",
		SendCacheKey: &sendKey,
		IncludeUsage: &includeUsage,
	}

	modelID := "deepseek/deepseek-chat"
	if apiKey != "" || existingKey != "" {
		spin := u.StartSpinner("fetching models…")
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		models, err := provider.NewClient().ListModels(ctx, pCfg)
		cancel()
		spin.Stop()
		if err == nil && len(models) > 0 {
			sort.Strings(models)
			items := make([]ui.SelectItem, 0, len(models)+1)
			for _, id := range models {
				items = append(items, ui.SelectItem{Label: id, Search: id})
			}
			items = append(items, ui.SelectItem{Label: "Enter model ID manually…"})
			mi, mok := u.SelectSearch("Pick default model", items, "type to search models…")
			if mok && mi < len(models) {
				modelID = models[mi]
			} else {
				m, _ := u.AskLine(u.Dim("  Model ID: "))
				if m != "" {
					modelID = m
				}
			}
		} else {
			m, _ := u.AskLine(u.Dim("  Model ID [deepseek/deepseek-chat]: "))
			if m != "" {
				modelID = m
			}
		}
	} else {
		m, _ := u.AskLine(u.Dim("  Model ID [deepseek/deepseek-chat]: "))
		if m != "" {
			modelID = m
		}
	}

	ctxStr, _ := u.AskLine(u.Dim("  Context limit tokens [64000]: "))
	ctxLimit := config.DefaultContextLimit
	if v, err := strconv.Atoi(ctxStr); err == nil && v >= 4096 {
		ctxLimit = v
	}

	cfg.Providers[pName] = pCfg
	mc := config.ModelConfig{
		ID:           modelID,
		Provider:     pName,
		ContextLimit: ctxLimit,
		MaxOutput:    config.DefaultMaxOutput,
		Currency:     cur,
	}
	replaced := false
	for i, m := range cfg.Models {
		if m.ID == mc.ID && m.Provider == mc.Provider {
			cfg.Models[i] = mc
			replaced = true
		}
	}
	if !replaced {
		cfg.Models = append([]config.ModelConfig{mc}, cfg.Models...)
	}
	cfg.DefaultModel = mc.ID

	if err := config.Save(cfg); err != nil {
		u.PrintError(err.Error())
		return 1
	}
	u.PrintOK("saved " + config.ConfigPath() + " (chmod 0600)")
	return 0
}

func runDoctor(u *ui.UI) int {
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("RCode doctor"))
	u.PrintOK(fmt.Sprintf("version: %s (%s/%s)", config.Version, runtime.GOOS, runtime.GOARCH))
	if prefix := os.Getenv("PREFIX"); prefix != "" {
		u.PrintOK("Termux PREFIX: " + prefix)
		if _, err := os.Stat(prefix + "/etc/tls/cert.pem"); err == nil {
			u.PrintOK("TLS bundle: " + prefix + "/etc/tls/cert.pem")
		} else {
			u.PrintWarn("TLS bundle missing at $PREFIX/etc/tls/cert.pem")
		}
	}
	cfg, exists, err := config.Load()
	if err != nil {
		u.PrintError("config error: " + err.Error())
		return 1
	}
	if exists {
		u.PrintOK("config: " + config.ConfigPath())
	} else {
		u.PrintWarn("config not created yet (run `rcode setup`)")
	}

	model, prov, mErr := cfg.FindModel(cfg.DefaultModel)
	if mErr != nil {
		u.PrintWarn(mErr.Error())
	} else {
		u.PrintOK(fmt.Sprintf("default model: %s (%s)", model.ID, prov.BaseURL))
		if config.ResolveAPIKey(prov) != "" {
			u.PrintOK("API key: configured")
		} else {
			u.PrintWarn("API key: missing (" + envLabel(prov) + ")")
		}
		if parsed, err := url.Parse(prov.BaseURL); err == nil && parsed.Hostname() != "" {
			host := parsed.Hostname()
			pctx, pcancel := context.WithTimeout(context.Background(), 8*time.Second)
			ip, perr := provider.NewClient().ProbeHost(pctx, host)
			pcancel()
			if perr == nil {
				u.PrintOK("DNS + TLS " + host + " (" + ip + ") OK")
			} else if ip != "" {
				u.PrintWarn("TLS probe " + host + " (" + ip + "): " + perr.Error())
			} else {
				u.PrintWarn("DNS/connect failed for " + host + ": " + perr.Error())
			}
		}
	}
	for _, tool := range []string{"git", "bash", "termux-clipboard-set"} {
		if p, err := exec.LookPath(tool); err == nil {
			u.PrintOK(tool + ": " + p)
		} else {
			u.PrintInfo(tool + ": not installed (optional)")
		}
	}
	return 0
}

package app

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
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
		fmt.Fprintln(u.Out)
		fmt.Fprintf(u.Out, "  %s %s\n", u.Amber("?"), u.Bold(req.Title))
		if req.Tool == "shell" {
			fmt.Fprintf(u.Out, "    %s\n", u.Accent(ui.TruncRunes(req.Detail, max(20, u.Width()-6))))
		} else if req.Preview != "" {
			u.PrintDiffPreview(req.Preview)
		}
		choice := u.ReadChoice(u.Dim("  [y] Yes  [a] Always  [n] No : "))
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

	// Interactive mobile-first REPL.
	if !exists {
		u.PrintInfo("first run? type /setup to configure velona.in or any OpenAI-compatible API")
	}
	u.PrintHeader(config.Version, model.DisplayName(), cwd, cfg.Mode, prov.EffectiveCacheFormat())
	if config.ResolveAPIKey(prov) == "" {
		u.PrintWarn("no API key set (" + envLabel(prov) + ") — run /setup")
	}

	var mu sync.Mutex
	var activeCancel context.CancelFunc
	var lastCtrlC time.Time
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		for range sigCh {
			mu.Lock()
			c := activeCancel
			mu.Unlock()
			if c != nil {
				lastCtrlC = time.Time{}
				c()
				continue
			}
			now := time.Now()
			if now.Sub(lastCtrlC) < 1500*time.Millisecond {
				fmt.Fprintln(u.Out)
				os.Exit(0)
			}
			lastCtrlC = now
			fmt.Fprintln(u.Out, u.Dim("\n  press Ctrl+C again or /q to exit"))
		}
	}()

	for {
		line, err := u.ReadInput(ag.Tools.Mode, ag.ContextPercent())
		if err != nil {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(u.Out)
				return 0
			}
			u.PrintError(err.Error())
			return 1
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "/") || trimmed == "exit" || trimmed == "quit" {
			quit := handleCommand(trimmed, u, ag, &cfg, dataDir, &mu, &activeCancel)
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

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func handleCommand(raw string, u *ui.UI, ag *agent.Agent, cfg *config.Config, dataDir string, mu *sync.Mutex, activeCancel *context.CancelFunc) bool {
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

	case "/m", "/model":
		switchModel(u, ag, cfg, arg)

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

	case "/n", "/new":
		s, err := session.Create(dataDir, ag.Tools.Cwd, ag.Model.ID)
		if err != nil {
			u.PrintError(err.Error())
		} else {
			ag.Session = s
			ag.Tools.Session = s
			ag.LastReply = ""
			u.PrintOK("new session started")
		}

	case "/s", "/sessions":
		switchSession(u, ag, cfg, dataDir)

	case "/k", "/cache":
		toggleCache(u, ag, cfg, arg)

	case "/b", "/budget":
		handleBudget(u, cfg, ag, arg)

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
		u.PrintWarn("unknown command: " + cmd + " (try /help)")
	}
	return false
}

func printMobileHelp(u *ui.UI) {
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("commands"))
	if u.Width() >= 54 {
		lines := []string{
			"/m  model picker        /p  mode (ask/auto/plan)",
			"/c  compact history     /u  tokens & cost",
			"/d  git diff            /r  undo last edit",
			"/n  new session         /s  resume session",
			"/k  cache mode          /b  token budget",
			"/paste  multi-line      /copy  clipboard",
			"/setup  API wizard      /q  quit",
			"Tip: end a line with \\ for next line.",
		}
		for _, l := range lines {
			fmt.Fprintln(u.Out, "  "+u.Dim(l))
		}
		return
	}
	narrow := []string{
		"/m  model picker",
		"/p  mode (ask/auto/plan)",
		"/c  compact history",
		"/u  tokens & cost",
		"/d  git diff",
		"/r  undo last edit",
		"/n  new session",
		"/s  resume session",
		"/k  cache mode",
		"/b  token budget",
		"/paste  multi-line input",
		"/copy   copy last reply",
		"/setup  API wizard",
		"/q  quit",
		"Tip: end line with \\ for newline",
	}
	for _, l := range narrow {
		fmt.Fprintln(u.Out, "  "+u.Dim(l))
	}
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

func switchModel(u *ui.UI, ag *agent.Agent, cfg *config.Config, arg string) {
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
	items := make([]string, 0, len(cfg.Models)+1)
	for _, m := range cfg.Models {
		mark := ""
		if m.ID == ag.Model.ID {
			mark = " *"
		}
		items = append(items, fmt.Sprintf("%s (%s, %dk)%s", m.DisplayName(), m.Provider, m.EffectiveContextLimit()/1000, mark))
	}
	items = append(items, "Enter custom model ID…")
	idx, ok := u.Select("Select model", items)
	if !ok {
		return
	}
	if idx == len(cfg.Models) {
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
	m := cfg.Models[idx]
	p := cfg.Providers[m.Provider]
	ag.Model, ag.Provider = m, p
	ag.Session.Meta.Model = m.ID
	u.PrintOK("model → " + m.DisplayName())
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
		u.PrintWarn("use /p ask | auto | plan")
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
	fmt.Fprintln(u.Out)
	fmt.Fprintln(u.Out, u.Rule("usage"))
	fmt.Fprintf(u.Out, "  model   : %s (%s)\n", ag.Model.DisplayName(), ag.Provider.BaseURL)
	fmt.Fprintf(u.Out, "  context : %d%% (%s / %s)\n", ag.ContextPercent(), ui.FormatTokens(ag.Session.LastInput), ui.FormatTokens(ag.Model.EffectiveContextLimit()))
	fmt.Fprintf(u.Out, "  input   : %s (cached %s · %d%%)\n", ui.FormatTokens(t.InputTokens), ui.FormatTokens(t.CachedTokens), hitRate)
	fmt.Fprintf(u.Out, "  output  : %s (reasoning %s)\n", ui.FormatTokens(t.OutputTokens), ui.FormatTokens(t.ReasoningTokens))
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

func switchSession(u *ui.UI, ag *agent.Agent, cfg *config.Config, dataDir string) {
	list, err := session.List(dataDir, 15)
	if err != nil || len(list) == 0 {
		u.PrintInfo("no saved sessions yet")
		return
	}
	items := make([]string, 0, len(list))
	for _, s := range list {
		mark := ""
		if s.Meta.ID == ag.Session.Meta.ID {
			mark = " *"
		}
		items = append(items, fmt.Sprintf("%s (%d msg, %s tok)%s", s.Meta.Title, s.MsgCount, ui.FormatTokens(s.Totals.TotalTokens()), mark))
	}
	idx, ok := u.Select("Resume session", items)
	if !ok {
		return
	}
	loaded, err := session.Load(dataDir, list[idx].Meta.ID)
	if err != nil {
		u.PrintError(err.Error())
		return
	}
	ag.Session = loaded
	ag.Tools.Session = loaded
	if m, p, ferr := cfg.FindModel(loaded.Meta.Model); ferr == nil {
		ag.Model, ag.Provider = m, p
	}
	u.PrintOK("resumed: " + loaded.Meta.Title)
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
		u.PrintWarn("use /k auto | anthropic | alibaba | none")
		return
	}
	ag.Provider.CacheFormat = next
	cfg.Providers[ag.Model.Provider] = ag.Provider
	u.PrintOK("cache_format → " + next + " (effective: " + provider.ResolveCacheFormat(next, ag.Model.ID) + ")")
}

func handleBudget(u *ui.UI, cfg *config.Config, ag *agent.Agent, arg string) {
	if arg == "" {
		u.PrintInfo(fmt.Sprintf("budget: tokens=%d cost=%.2f (use /b 50000 or /b 0)", cfg.SessionBudgetTokens, cfg.SessionBudgetCost))
		return
	}
	n, err := strconv.Atoi(arg)
	if err != nil || n < 0 {
		u.PrintWarn("use /b <max_tokens> (0 = unlimited)")
		return
	}
	cfg.SessionBudgetTokens = n
	_ = config.Save(*cfg)
	if n == 0 {
		u.PrintOK("token budget disabled")
	} else {
		u.PrintOK("token budget → " + ui.FormatTokens(n))
	}
	_ = ag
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
			show := models
			if len(show) > 12 {
				show = show[:12]
			}
			show = append(show, "Enter model ID manually…")
			mi, mok := u.Select("Pick default model", show)
			if mok && mi < len(show)-1 {
				modelID = show[mi]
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

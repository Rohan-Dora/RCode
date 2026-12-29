package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Rohan-Dora/RCode/internal/config"
	rctx "github.com/Rohan-Dora/RCode/internal/context"
	"github.com/Rohan-Dora/RCode/internal/provider"
	"github.com/Rohan-Dora/RCode/internal/session"
	"github.com/Rohan-Dora/RCode/internal/tools"
	"github.com/Rohan-Dora/RCode/internal/ui"
)

type Agent struct {
	Config   *config.Config
	Client   *provider.Client
	Session  *session.Session
	Tools    *tools.Runner
	UI       *ui.UI
	Model    config.ModelConfig
	Provider config.ProviderConfig

	warned80   bool
	LastReply  string
	PrunedLast int
}

func New(cfg *config.Config, client *provider.Client, sess *session.Session, runner *tools.Runner, u *ui.UI, model config.ModelConfig, prov config.ProviderConfig) *Agent {
	return &Agent{
		Config:   cfg,
		Client:   client,
		Session:  sess,
		Tools:    runner,
		UI:       u,
		Model:    model,
		Provider: prov,
	}
}

func (a *Agent) ContextPercent() int {
	limit := a.Model.EffectiveContextLimit()
	if limit <= 0 {
		return 0
	}
	est := a.Session.LastInput
	if est == 0 {
		wire, _ := rctx.BuildWireMessages(a.Session.Messages, rctx.PruneOptions{
			KeepRecent: a.Config.KeepRecentTools,
			MinChars:   a.Config.PruneThresholdChars,
			BatchSize:  a.Config.PruneBatchSize,
		})
		est = rctx.EstimateWireTokens(rctx.SystemPrompt(a.Tools.Cwd, a.Tools.Mode), tools.Definitions(), wire)
	}
	pct := (est * 100) / limit
	if pct > 100 {
		pct = 100
	}
	return pct
}

func (a *Agent) checkBudget() error {
	if a.Config.SessionBudgetTokens > 0 && a.Session.Totals.TotalTokens() >= a.Config.SessionBudgetTokens {
		return fmt.Errorf("token budget reached (%s / %s) — adjust with /b or start /n",
			ui.FormatTokens(a.Session.Totals.TotalTokens()), ui.FormatTokens(a.Config.SessionBudgetTokens))
	}
	if a.Config.SessionBudgetCost > 0 && a.Session.Totals.Cost >= a.Config.SessionBudgetCost {
		cur := a.Model.EffectiveCurrency()
		return fmt.Errorf("cost budget reached (%s / %s) — adjust with /b or start /n",
			ui.FormatCost(a.Session.Totals.Cost, cur), ui.FormatCost(a.Config.SessionBudgetCost, cur))
	}
	return nil
}

// RunTurn executes one user message and its tool steps (zero hidden LLM calls).
func (a *Agent) RunTurn(ctx context.Context, userText string) error {
	if strings.TrimSpace(userText) == "" {
		return nil
	}
	if err := a.Session.AddMessage(session.Message{Role: "user", Content: userText}); err != nil {
		return err
	}

	toolDefs := tools.Definitions()
	system := rctx.SystemPrompt(a.Tools.Cwd, a.Tools.Mode)
	var turnUsage session.UsageTotals
	stepsRun := 0

	for step := 1; step <= a.Config.MaxSteps; step++ {
		if ctx.Err() != nil {
			a.UI.PrintWarn("cancelled")
			return nil
		}
		if err := a.checkBudget(); err != nil {
			a.UI.PrintWarn(err.Error())
			return nil
		}

		wire, pruned := rctx.BuildWireMessages(a.Session.Messages, rctx.PruneOptions{
			KeepRecent: a.Config.KeepRecentTools,
			MinChars:   a.Config.PruneThresholdChars,
			BatchSize:  a.Config.PruneBatchSize,
		})
		a.PrunedLast = pruned

		spin := a.UI.StartSpinner(fmt.Sprintf("%s…", a.Model.DisplayName()))
		sr := a.UI.NewStreamRenderer()
		gotFirst := false
		sawReason := false

		res, err := a.Client.StreamChat(ctx, provider.Request{
			Provider:  a.Provider,
			Model:     a.Model,
			SessionID: a.Session.Meta.ID,
			System:    system,
			Messages:  wire,
			Tools:     toolDefs,
			MaxTokens: a.Model.EffectiveMaxOutput(),
		}, provider.StreamCallbacks{
			OnReasoning: func(_ string) {
				if !sawReason && !gotFirst {
					sawReason = true
					spin.SetLabel("thinking…")
				}
			},
			OnText: func(delta string) {
				if !gotFirst {
					gotFirst = true
					spin.Stop()
				}
				sr.Write(delta)
			},
			OnToolStart: func(_ int, name string) {
				if !gotFirst {
					spin.SetLabel("preparing " + name + "…")
				}
			},
		})
		spin.Stop()
		sr.Finish()

		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				a.UI.PrintWarn("stopped")
				return nil
			}
			a.UI.PrintError(err.Error())
			return err
		}

		stepsRun++
		cost, cur := provider.ComputeCost(a.Model, res.Usage)
		stepUsage := session.UsageTotals{
			InputTokens:      res.Usage.InputTokens,
			CachedTokens:     res.Usage.CachedTokens,
			CacheWriteTokens: res.Usage.CacheWriteTokens,
			OutputTokens:     res.Usage.OutputTokens,
			ReasoningTokens:  res.Usage.ReasoningTokens,
			Steps:            1,
			Cost:             cost,
			Currency:         cur,
		}
		if stepUsage.InputTokens == 0 {
			// Fallback estimate when a gateway omits usage on stream.
			stepUsage.InputTokens = rctx.EstimateWireTokens(system, toolDefs, wire)
		}
		turnUsage.Add(stepUsage)
		_ = a.Session.AddUsage(stepUsage)

		if res.Content != "" {
			a.LastReply = res.Content
		}

		assistantMsg := session.Message{
			Role:      "assistant",
			Content:   res.Content,
			Reasoning: res.Reasoning,
		}
		if len(res.ToolCalls) > 0 {
			tcs := make([]session.ToolCall, len(res.ToolCalls))
			for i, tc := range res.ToolCalls {
				tcs[i] = session.ToolCall{
					ID:        tc.ID,
					Name:      tc.Function.Name,
					Arguments: tc.Function.Arguments,
				}
			}
			assistantMsg.ToolCalls = tcs
		}
		_ = a.Session.AddMessage(assistantMsg)

		if len(res.ToolCalls) == 0 {
			if res.FinishReason == "length" {
				a.UI.PrintWarn("reply hit max_output limit — send 'continue' if needed")
			}
			break
		}

		for _, tc := range res.ToolCalls {
			if ctx.Err() != nil {
				a.UI.PrintWarn("cancelled before tool " + tc.Function.Name)
				break
			}
			tr := a.Tools.Execute(ctx, tc.Function.Name, tc.Function.Arguments)
			a.UI.PrintTool(tc.Function.Name, tr.Meta, tr.IsError)
			_ = a.Session.AddMessage(session.Message{
				Role:       "tool",
				ToolCallID: tc.ID,
				ToolName:   tc.Function.Name,
				Content:    tr.Output,
				Meta:       tr.Meta,
			})
		}

		if step == a.Config.MaxSteps {
			a.UI.PrintWarn(fmt.Sprintf("reached max_steps (%d) — send a follow-up to continue", a.Config.MaxSteps))
		}
	}

	a.UI.PrintStatusLine(turnUsage.InputTokens, turnUsage.CachedTokens, turnUsage.OutputTokens, turnUsage.ReasoningTokens, stepsRun, turnUsage.Cost, turnUsage.Currency)
	if !a.warned80 && rctx.NeedsCompactWarning(a.Session.LastInput, a.Model.EffectiveContextLimit()) {
		a.warned80 = true
		a.UI.PrintWarn(fmt.Sprintf("context at %d%% — run /c to compact", a.ContextPercent()))
	}
	return nil
}

// Compact summarizes current history manually (optionally using cfg.CompactModel).
func (a *Agent) Compact(ctx context.Context) error {
	if len(a.Session.Messages) < 2 {
		a.UI.PrintInfo("nothing to compact yet")
		return nil
	}
	model, prov := a.Config.CompactTarget(a.Model)
	wire, _ := rctx.BuildWireMessages(a.Session.Messages, rctx.PruneOptions{
		KeepRecent: 2,
		MinChars:   200,
		BatchSize:  1,
	})
	wire = append(wire, provider.WireMessage{Role: "user", Content: rctx.CompactPrompt})

	spin := a.UI.StartSpinner("compacting with " + model.DisplayName() + "…")
	res, err := a.Client.StreamChat(ctx, provider.Request{
		Provider:  prov,
		Model:     model,
		SessionID: a.Session.Meta.ID + "-compact",
		System:    "You write ultra-concise coding session summaries.",
		Messages:  wire,
		MaxTokens: 1024,
	}, provider.StreamCallbacks{})
	spin.Stop()
	if err != nil {
		return err
	}
	summary := strings.TrimSpace(res.Content)
	if summary == "" {
		return errors.New("compaction returned empty summary")
	}
	cost, cur := provider.ComputeCost(model, res.Usage)
	_ = a.Session.AddUsage(session.UsageTotals{
		InputTokens:      res.Usage.InputTokens,
		CachedTokens:     res.Usage.CachedTokens,
		CacheWriteTokens: res.Usage.CacheWriteTokens,
		OutputTokens:     res.Usage.OutputTokens,
		ReasoningTokens:  res.Usage.ReasoningTokens,
		Steps:            1,
		Cost:             cost,
		Currency:         cur,
	})
	if err := a.Session.ReplaceWithSummary(summary); err != nil {
		return err
	}
	a.warned80 = false
	a.UI.PrintOK("compacted (" + ui.FormatTokens(rctx.EstimateTokens(summary)) + " est tok)")
	a.UI.PrintStatusLine(res.Usage.InputTokens, res.Usage.CachedTokens, res.Usage.OutputTokens, res.Usage.ReasoningTokens, 1, cost, cur)
	return nil
}

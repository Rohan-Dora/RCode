package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Version is injected at build time with -ldflags.
var Version = "v0.1.0-dev"

const (
	DefaultBaseURL         = "https://velona.in/v1"
	DefaultContextLimit    = 64000
	DefaultMaxOutput       = 4096
	DefaultMaxSteps        = 15
	DefaultToolMaxBytes    = 10240 // 10 KiB (5x tighter than OpenCode's 50 KiB)
	DefaultToolMaxLines    = 250   // 8x tighter than OpenCode's 2,000 lines
	DefaultKeepRecentTools = 4
	DefaultPruneChars      = 350
	DefaultPruneBatch      = 3
	DefaultShellTimeoutSec = 30
)

type ProviderConfig struct {
	BaseURL      string            `json:"base_url"`
	APIKey       string            `json:"api_key,omitempty"`
	APIKeyEnv    string            `json:"api_key_env,omitempty"`
	CacheFormat  string            `json:"cache_format,omitempty"` // auto | anthropic | alibaba | none
	SendCacheKey *bool             `json:"send_cache_key,omitempty"`
	IncludeUsage *bool             `json:"include_usage,omitempty"`
	Headers      map[string]string `json:"headers,omitempty"`
}

func (p ProviderConfig) ShouldSendCacheKey() bool {
	if p.SendCacheKey == nil {
		return true
	}
	return *p.SendCacheKey
}

func (p ProviderConfig) ShouldIncludeUsage() bool {
	if p.IncludeUsage == nil {
		return true
	}
	return *p.IncludeUsage
}

func (p ProviderConfig) EffectiveCacheFormat() string {
	switch strings.ToLower(strings.TrimSpace(p.CacheFormat)) {
	case "anthropic", "alibaba", "none":
		return strings.ToLower(strings.TrimSpace(p.CacheFormat))
	default:
		return "auto"
	}
}

type ModelConfig struct {
	ID              string  `json:"id"`
	Alias           string  `json:"alias,omitempty"`
	Provider        string  `json:"provider"`
	ContextLimit    int     `json:"context_limit,omitempty"`
	MaxOutput       int     `json:"max_output,omitempty"`
	ReasoningEffort string  `json:"reasoning_effort,omitempty"` // "", low, medium, high
	InputPerM       float64 `json:"input_per_m,omitempty"`
	OutputPerM      float64 `json:"output_per_m,omitempty"`
	CacheReadPerM   float64 `json:"cache_read_per_m,omitempty"`
	Currency        string  `json:"currency,omitempty"` // e.g. "₹" or "$"
}

func (m ModelConfig) DisplayName() string {
	if m.Alias != "" {
		return m.Alias
	}
	return m.ID
}

func (m ModelConfig) EffectiveContextLimit() int {
	if m.ContextLimit > 0 {
		return m.ContextLimit
	}
	return DefaultContextLimit
}

func (m ModelConfig) EffectiveMaxOutput() int {
	if m.MaxOutput > 0 {
		return m.MaxOutput
	}
	return DefaultMaxOutput
}

func (m ModelConfig) EffectiveCurrency() string {
	if m.Currency != "" {
		return m.Currency
	}
	return "₹"
}

type Config struct {
	DefaultModel        string                    `json:"default_model"`
	CompactModel        string                    `json:"compact_model,omitempty"`
	Mode                string                    `json:"mode,omitempty"` // ask | auto | plan
	MaxSteps            int                       `json:"max_steps,omitempty"`
	ToolMaxBytes        int                       `json:"tool_max_bytes,omitempty"`
	ToolMaxLines        int                       `json:"tool_max_lines,omitempty"`
	KeepRecentTools     int                       `json:"keep_recent_tools,omitempty"`
	PruneThresholdChars int                       `json:"prune_threshold_chars,omitempty"`
	PruneBatchSize      int                       `json:"prune_batch_size,omitempty"`
	ShellTimeoutSec     int                       `json:"shell_timeout_sec,omitempty"`
	SessionBudgetTokens int                       `json:"session_budget_tokens,omitempty"`
	SessionBudgetCost   float64                   `json:"session_budget_cost,omitempty"`
	Providers           map[string]ProviderConfig `json:"providers"`
	Models              []ModelConfig             `json:"models"`
}

func boolPtr(v bool) *bool { return &v }

func Default() Config {
	return Config{
		DefaultModel:        "deepseek/deepseek-chat",
		Mode:                "ask",
		MaxSteps:            DefaultMaxSteps,
		ToolMaxBytes:        DefaultToolMaxBytes,
		ToolMaxLines:        DefaultToolMaxLines,
		KeepRecentTools:     DefaultKeepRecentTools,
		PruneThresholdChars: DefaultPruneChars,
		PruneBatchSize:      DefaultPruneBatch,
		ShellTimeoutSec:     DefaultShellTimeoutSec,
		Providers: map[string]ProviderConfig{
			"velona": {
				BaseURL:      DefaultBaseURL,
				APIKeyEnv:    "VELONA_API_KEY",
				CacheFormat:  "auto",
				SendCacheKey: boolPtr(true),
				IncludeUsage: boolPtr(true),
			},
		},
		Models: []ModelConfig{
			{
				ID:           "deepseek/deepseek-chat",
				Alias:        "deepseek-chat",
				Provider:     "velona",
				ContextLimit: DefaultContextLimit,
				MaxOutput:    DefaultMaxOutput,
				Currency:     "₹",
			},
		},
	}
}

func (c *Config) ApplyDefaults() {
	if c.Providers == nil {
		c.Providers = map[string]ProviderConfig{}
	}
	switch c.Mode {
	case "ask", "auto", "plan":
	default:
		c.Mode = "ask"
	}
	if c.MaxSteps <= 0 {
		c.MaxSteps = DefaultMaxSteps
	}
	if c.ToolMaxBytes <= 0 {
		c.ToolMaxBytes = DefaultToolMaxBytes
	}
	if c.ToolMaxLines <= 0 {
		c.ToolMaxLines = DefaultToolMaxLines
	}
	if c.KeepRecentTools <= 0 {
		c.KeepRecentTools = DefaultKeepRecentTools
	}
	if c.PruneThresholdChars <= 0 {
		c.PruneThresholdChars = DefaultPruneChars
	}
	if c.PruneBatchSize <= 0 {
		c.PruneBatchSize = DefaultPruneBatch
	}
	if c.ShellTimeoutSec <= 0 {
		c.ShellTimeoutSec = DefaultShellTimeoutSec
	}
	if c.DefaultModel == "" && len(c.Models) > 0 {
		c.DefaultModel = c.Models[0].ID
	}
}

func ConfigPath() string {
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "rcode", "config.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".rcode", "config.json")
	}
	return filepath.Join(home, ".config", "rcode", "config.json")
}

func DataDir() string {
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "rcode")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".rcode"
	}
	return filepath.Join(home, ".local", "share", "rcode")
}

// Load reads config from disk. Returns Default() and exists=false when missing.
func Load() (Config, bool, error) {
	return LoadFrom(ConfigPath())
}

func LoadFrom(path string) (Config, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cfg := Default()
			cfg.ApplyDefaults()
			return cfg, false, nil
		}
		return Config{}, false, fmt.Errorf("read config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, true, fmt.Errorf("parse config %s: %w", path, err)
	}
	cfg.ApplyDefaults()
	return cfg, true, nil
}

// Save writes config atomically with 0600 permissions so API keys stay private.
func Save(cfg Config) error {
	return SaveTo(ConfigPath(), cfg)
}

func SaveTo(path string, cfg Config) error {
	cfg.ApplyDefaults()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}

func (c Config) FindModel(ref string) (ModelConfig, ProviderConfig, error) {
	if ref == "" {
		ref = c.DefaultModel
	}
	for _, m := range c.Models {
		if m.ID == ref || (m.Alias != "" && m.Alias == ref) {
			p, ok := c.Providers[m.Provider]
			if !ok {
				return ModelConfig{}, ProviderConfig{}, fmt.Errorf("provider %q for model %q not found", m.Provider, m.ID)
			}
			return m, p, nil
		}
	}
	// Allow provider/model override even if not listed explicitly in Models.
	if idx := strings.Index(ref, "/"); idx > 0 {
		pName := ref[:idx]
		if p, ok := c.Providers[pName]; ok {
			return ModelConfig{
				ID:           ref[idx+1:],
				Provider:     pName,
				ContextLimit: DefaultContextLimit,
				MaxOutput:    DefaultMaxOutput,
				Currency:     "₹",
			}, p, nil
		}
	}
	if len(c.Providers) == 1 {
		for _, p := range c.Providers {
			return ModelConfig{
				ID:           ref,
				Provider:     firstProviderName(c.Providers),
				ContextLimit: DefaultContextLimit,
				MaxOutput:    DefaultMaxOutput,
				Currency:     "₹",
			}, p, nil
		}
	}
	return ModelConfig{}, ProviderConfig{}, fmt.Errorf("model %q not configured (run /setup or /m)", ref)
}

func firstProviderName(m map[string]ProviderConfig) string {
	for k := range m {
		return k
	}
	return "velona"
}

func (c Config) CompactTarget(primary ModelConfig) (ModelConfig, ProviderConfig) {
	if c.CompactModel != "" {
		if m, p, err := c.FindModel(c.CompactModel); err == nil {
			return m, p
		}
	}
	return primary, c.Providers[primary.Provider]
}

// ResolveAPIKey returns the key from config, configured env var, or common fallbacks.
func ResolveAPIKey(p ProviderConfig) string {
	if k := strings.TrimSpace(p.APIKey); k != "" {
		return k
	}
	if p.APIKeyEnv != "" {
		if k := strings.TrimSpace(os.Getenv(p.APIKeyEnv)); k != "" {
			return k
		}
	}
	for _, name := range []string{"RCODE_API_KEY", "VELONA_API_KEY", "OPENAI_API_KEY"} {
		if k := strings.TrimSpace(os.Getenv(name)); k != "" {
			return k
		}
	}
	return ""
}

package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadAndPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rcode", "config.json")
	cfg := Default()
	p := cfg.Providers["velona"]
	p.APIKey = "sk-test"
	cfg.Providers["velona"] = p
	if err := SaveTo(path, cfg); err != nil {
		t.Fatalf("save failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 perms, got %o", info.Mode().Perm())
	}
	loaded, exists, err := LoadFrom(path)
	if err != nil || !exists {
		t.Fatalf("load failed: exists=%v err=%v", exists, err)
	}
	if loaded.Models[0].EffectiveContextLimit() != DefaultContextLimit {
		t.Fatalf("unexpected context limit: %d", loaded.Models[0].EffectiveContextLimit())
	}
	if loaded.Providers["velona"].BaseURL != DefaultBaseURL {
		t.Fatalf("unexpected base URL: %s", loaded.Providers["velona"].BaseURL)
	}
}

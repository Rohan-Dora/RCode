package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSessionPersistCompactAndLocalTitle(t *testing.T) {
	if got := LocalTitle("Fix the login crash bug in auth middleware please"); got != "Fix the login crash bug" {
		t.Fatalf("unexpected local title: %q", got)
	}

	dir := t.TempDir()
	s, err := Create(dir, "/tmp", "deepseek/deepseek-chat")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMessage(Message{Role: "user", Content: "Update readme with install steps"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddUsage(UsageTotals{InputTokens: 1200, CachedTokens: 800, OutputTokens: 150, Steps: 1, Cost: 0.02, Currency: "₹"}); err != nil {
		t.Fatal(err)
	}

	// Undo created file roundtrip + persistence
	target := filepath.Join(dir, "created.txt")
	if err := s.RecordBackup(target, "write"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(target, []byte("hello"), 0o644)
	if _, err := s.UndoLast(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected created.txt removed by undo")
	}

	loaded, err := Load(dir, s.Meta.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Meta.Title != "Update readme with install steps" {
		t.Fatalf("unexpected title: %q", loaded.Meta.Title)
	}
	if loaded.Totals.CachedTokens != 800 || len(loaded.UndoStack) != 0 {
		t.Fatalf("unexpected loaded state: totals=%+v undo=%d", loaded.Totals, len(loaded.UndoStack))
	}

	if err := loaded.ReplaceWithSummary("Updated README."); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(dir, s.Meta.ID)
	if err != nil || len(reloaded.Messages) != 1 {
		t.Fatalf("expected 1 compacted message, got %d (%v)", len(reloaded.Messages), err)
	}
}

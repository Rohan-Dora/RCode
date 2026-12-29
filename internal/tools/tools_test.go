package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rohan-Dora/RCode/internal/session"
)

func TestWriteEditReadUndoAndPlanBlock(t *testing.T) {
	dir := t.TempDir()
	sess := session.NewInMemory(dir, "test")
	r := NewRunner(dir, "auto", 10240, 250, 10, sess, nil)

	// Write
	res := r.Execute(context.Background(), "write", `{"path":"hello.txt","content":"alpha\nbeta\ngamma\n"}`)
	if res.IsError {
		t.Fatalf("write failed: %s", res.Output)
	}

	// Read
	res = r.Execute(context.Background(), "read", `{"path":"hello.txt","offset":2,"limit":1}`)
	if res.IsError || !strings.Contains(res.Output, "2│beta") {
		t.Fatalf("unexpected read: %s", res.Output)
	}

	// Edit
	res = r.Execute(context.Background(), "edit", `{"path":"hello.txt","old":"beta","new":"BETA"}`)
	if res.IsError {
		t.Fatalf("edit failed: %s", res.Output)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if !strings.Contains(string(got), "BETA") {
		t.Fatalf("edit did not persist: %q", string(got))
	}

	// Search & Files
	res = r.Execute(context.Background(), "search", `{"pattern":"BETA"}`)
	if res.IsError || !strings.Contains(res.Output, "hello.txt:2:") {
		t.Fatalf("unexpected search: %s", res.Output)
	}
	res = r.Execute(context.Background(), "files", `{}`)
	if res.IsError || !strings.Contains(res.Output, "hello.txt") {
		t.Fatalf("unexpected files: %s", res.Output)
	}

	// Undo restores prior content (no backup dir in memory mode -> test with disk session)
	dataDir := t.TempDir()
	diskSess, err := session.Create(dataDir, dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	r2 := NewRunner(dir, "auto", 10240, 250, 10, diskSess, nil)
	_ = r2.Execute(context.Background(), "edit", `{"path":"hello.txt","old":"BETA","new":"GAMMA"}`)
	if _, err := diskSess.UndoLast(); err != nil {
		t.Fatalf("undo failed: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if !strings.Contains(string(after), "BETA") {
		t.Fatalf("undo did not restore BETA: %q", string(after))
	}

	// Plan mode blocks mutations
	r2.Mode = "plan"
	if !r2.Execute(context.Background(), "shell", `{"cmd":"echo hi"}`).IsError {
		t.Fatal("expected shell blocked in plan mode")
	}
	if !r2.Execute(context.Background(), "write", `{"path":"x.txt","content":"no"}`).IsError {
		t.Fatal("expected write blocked in plan mode")
	}
}

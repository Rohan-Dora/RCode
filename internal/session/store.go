package session

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Message struct {
	Role       string     `json:"role"` // user | assistant | tool
	Content    string     `json:"content,omitempty"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolName   string     `json:"tool_name,omitempty"`
	Meta       string     `json:"meta,omitempty"` // compact stub description when pruned
	Time       int64      `json:"time"`
}

type UsageTotals struct {
	InputTokens      int     `json:"input_tokens"`
	CachedTokens     int     `json:"cached_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	OutputTokens     int     `json:"output_tokens"`
	ReasoningTokens  int     `json:"reasoning_tokens"`
	Steps            int     `json:"steps"`
	Cost             float64 `json:"cost"`
	Currency         string  `json:"currency,omitempty"`
}

func (u *UsageTotals) Add(other UsageTotals) {
	u.InputTokens += other.InputTokens
	u.CachedTokens += other.CachedTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	u.OutputTokens += other.OutputTokens
	u.ReasoningTokens += other.ReasoningTokens
	u.Steps += other.Steps
	u.Cost += other.Cost
	if other.Currency != "" {
		u.Currency = other.Currency
	}
}

func (u UsageTotals) TotalTokens() int {
	return u.InputTokens + u.OutputTokens
}

type Meta struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Cwd       string `json:"cwd"`
	Model     string `json:"model"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

type UndoEntry struct {
	File       string `json:"file"`
	BackupFile string `json:"backup_file,omitempty"`
	Existed    bool   `json:"existed"`
	Tool       string `json:"tool"`
	Time       int64  `json:"time"`
}

type record struct {
	Type    string       `json:"type"` // meta | msg | usage | compact | title | undo
	Meta    *Meta        `json:"meta,omitempty"`
	Message *Message     `json:"msg,omitempty"`
	Usage   *UsageTotals `json:"usage,omitempty"`
	Title   string       `json:"title,omitempty"`
	Summary string       `json:"summary,omitempty"`
	Undo    *UndoEntry   `json:"undo,omitempty"`
}

type Session struct {
	Meta      Meta
	Messages  []Message
	Totals    UsageTotals
	LastInput int // latest measured prompt_tokens (for context gauge)
	UndoStack []UndoEntry
	dir       string
}

type Summary struct {
	Meta      Meta
	MsgCount  int
	Totals    UsageTotals
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s-%s", time.Now().Format("20060102-150405"), hex.EncodeToString(b[:]))
}

// LocalTitle derives a concise title locally from the first user prompt (0 LLM tokens!).
func LocalTitle(prompt string) string {
	fields := strings.Fields(strings.TrimSpace(prompt))
	if len(fields) == 0 {
		return "New session"
	}
	if len(fields) > 5 {
		fields = fields[:5]
	}
	t := strings.Join(fields, " ")
	if len([]rune(t)) > 40 {
		r := []rune(t)
		t = string(r[:37]) + "..."
	}
	return t
}

func sessionsDir(dataDir string) string {
	return filepath.Join(dataDir, "sessions")
}

func undoDir(dataDir, id string) string {
	return filepath.Join(dataDir, "undo", id)
}

func filePath(dataDir, id string) string {
	return filepath.Join(sessionsDir(dataDir), id+".jsonl")
}

func Create(dataDir, cwd, model string) (*Session, error) {
	now := time.Now().Unix()
	s := &Session{
		Meta: Meta{
			ID:        newID(),
			Title:     "New session",
			Cwd:       cwd,
			Model:     model,
			CreatedAt: now,
			UpdatedAt: now,
		},
		dir: dataDir,
	}
	if err := os.MkdirAll(sessionsDir(dataDir), 0o700); err != nil {
		return nil, fmt.Errorf("create sessions dir: %w", err)
	}
	if err := s.append(record{Type: "meta", Meta: &s.Meta}); err != nil {
		return nil, err
	}
	return s, nil
}

func Load(dataDir, id string) (*Session, error) {
	path := filePath(dataDir, id)
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	s := &Session{dir: dataDir}
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var rec record
			if jerr := json.Unmarshal(line, &rec); jerr == nil {
				switch rec.Type {
				case "meta":
					if rec.Meta != nil {
						s.Meta = *rec.Meta
					}
				case "title":
					if rec.Title != "" {
						s.Meta.Title = rec.Title
					}
				case "msg":
					if rec.Message != nil {
						s.Messages = append(s.Messages, *rec.Message)
					}
				case "usage":
					if rec.Usage != nil {
						s.Totals.Add(*rec.Usage)
						if rec.Usage.InputTokens > 0 {
							s.LastInput = rec.Usage.InputTokens
						}
					}
				case "compact":
					// Resume only from the compacted summary to keep RAM tiny.
					s.Messages = []Message{{
						Role:    "user",
						Content: "[Conversation summary]\n" + rec.Summary,
						Time:    time.Now().Unix(),
					}}
					s.LastInput = 0
				case "undo":
					if rec.Undo != nil {
						s.UndoStack = append(s.UndoStack, *rec.Undo)
					}
				case "undo_pop":
					if len(s.UndoStack) > 0 {
						s.UndoStack = s.UndoStack[:len(s.UndoStack)-1]
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			break
		}
	}
	if s.Meta.ID == "" {
		return nil, fmt.Errorf("invalid session %q", id)
	}
	return s, nil
}

func List(dataDir string, limit int) ([]Summary, error) {
	entries, err := os.ReadDir(sessionsDir(dataDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Summary, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".jsonl")
		s, err := Load(dataDir, id)
		if err != nil {
			continue
		}
		out = append(out, Summary{
			Meta:     s.Meta,
			MsgCount: len(s.Messages),
			Totals:   s.Totals,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Meta.UpdatedAt == out[j].Meta.UpdatedAt {
			return out[i].Meta.ID > out[j].Meta.ID
		}
		return out[i].Meta.UpdatedAt > out[j].Meta.UpdatedAt
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Session) append(rec record) error {
	if s.dir == "" {
		return nil
	}
	if err := os.MkdirAll(sessionsDir(s.dir), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(filePath(s.dir, s.Meta.ID), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write(b)
	return err
}

func (s *Session) AddMessage(m Message) error {
	if m.Time == 0 {
		m.Time = time.Now().Unix()
	}
	s.Messages = append(s.Messages, m)
	s.Meta.UpdatedAt = m.Time
	if s.Meta.Title == "New session" && m.Role == "user" && strings.TrimSpace(m.Content) != "" {
		s.Meta.Title = LocalTitle(m.Content)
		_ = s.append(record{Type: "title", Title: s.Meta.Title})
	}
	return s.append(record{Type: "msg", Message: &m})
}

func (s *Session) AddUsage(u UsageTotals) error {
	s.Totals.Add(u)
	if u.InputTokens > 0 {
		s.LastInput = u.InputTokens
	}
	s.Meta.UpdatedAt = time.Now().Unix()
	return s.append(record{Type: "usage", Usage: &u})
}

func (s *Session) ReplaceWithSummary(summary string) error {
	s.Messages = []Message{{
		Role:    "user",
		Content: "[Conversation summary]\n" + summary,
		Time:    time.Now().Unix(),
	}}
	s.LastInput = 0
	s.Meta.UpdatedAt = time.Now().Unix()
	return s.append(record{Type: "compact", Summary: summary})
}

func (s *Session) RecordBackup(filePathAbs, toolName string) error {
	entry := UndoEntry{
		File: filePathAbs,
		Tool: toolName,
		Time: time.Now().Unix(),
	}
	data, err := os.ReadFile(filePathAbs)
	if err == nil {
		entry.Existed = true
		if s.dir != "" {
			dir := undoDir(s.dir, s.Meta.ID)
			if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
				return mkErr
			}
			var b [4]byte
			_, _ = rand.Read(b[:])
			name := fmt.Sprintf("%d-%s.bak", time.Now().UnixNano(), hex.EncodeToString(b[:]))
			full := filepath.Join(dir, name)
			if wErr := os.WriteFile(full, data, 0o600); wErr != nil {
				return wErr
			}
			entry.BackupFile = full
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.UndoStack = append(s.UndoStack, entry)
	return s.append(record{Type: "undo", Undo: &entry})
}

// UndoLast restores the most recently modified or created file.
func (s *Session) UndoLast() (string, error) {
	if len(s.UndoStack) == 0 {
		return "", errors.New("nothing to undo in this session")
	}
	entry := s.UndoStack[len(s.UndoStack)-1]
	s.UndoStack = s.UndoStack[:len(s.UndoStack)-1]
	_ = s.append(record{Type: "undo_pop"})
	if !entry.Existed {
		if err := os.Remove(entry.File); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove created file %s: %w", entry.File, err)
		}
		return fmt.Sprintf("removed %s (was newly created)", entry.File), nil
	}
	if entry.BackupFile == "" {
		return "", fmt.Errorf("backup missing for %s", entry.File)
	}
	data, err := os.ReadFile(entry.BackupFile)
	if err != nil {
		return "", fmt.Errorf("read backup: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(entry.File), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(entry.File, data, 0o644); err != nil {
		return "", fmt.Errorf("restore %s: %w", entry.File, err)
	}
	return fmt.Sprintf("restored %s", entry.File), nil
}

// NewInMemory creates a non-persisted session for tests or --no-save mode.
func NewInMemory(cwd, model string) *Session {
	now := time.Now().Unix()
	return &Session{
		Meta: Meta{
			ID:        newID(),
			Title:     "New session",
			Cwd:       cwd,
			Model:     model,
			CreatedAt: now,
			UpdatedAt: now,
		},
	}
}

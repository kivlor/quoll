package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// transcript persists the session as JSONL (PRD §7): one object per line,
// {ts, role, content?, tool_calls?, tool_call_id?, name?}, after every turn.
type transcript struct{ f *os.File }

type record struct {
	TS         string     `json:"ts"`
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

func newTranscript(path string) (*transcript, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &transcript{f: f}, nil
}

// Implicit transcripts must not follow a workspace .quoll symlink outside root.
func newWorkspaceTranscript(root, path string) (*transcript, error) {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	if err := dir.MkdirAll(".quoll", 0o700); err != nil {
		return nil, err
	}
	f, err := dir.OpenFile(filepath.Join(".quoll", filepath.Base(path)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &transcript{f: f}, nil
}

func (t *transcript) append(m message) error {
	rec := record{
		TS: time.Now().UTC().Format(time.RFC3339Nano), Role: m.Role,
		Content: m.Content, Reasoning: m.Reasoning, ToolCalls: m.ToolCalls,
		ToolCallID: m.ToolCallID, Name: m.Name,
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := t.f.Write(append(line, '\n')); err != nil {
		return err
	}
	return nil // unbuffered writes; no fsync required per turn
}

func (t *transcript) close() error { return t.f.Close() }

// loadTranscript reads a JSONL session file back into a messages array.
func loadTranscript(path string) ([]message, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var msgs []message
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var rec record
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return nil, fmt.Errorf("%s:%d: bad transcript line: %v", path, i+1, err)
		}
		switch rec.Role {
		case "system", "user", "assistant", "tool":
		default:
			return nil, fmt.Errorf("%s:%d: unsupported transcript role %q", path, i+1, rec.Role)
		}
		msgs = append(msgs, message{
			Role: rec.Role, Content: rec.Content, Reasoning: rec.Reasoning,
			ToolCalls: rec.ToolCalls, ToolCallID: rec.ToolCallID, Name: rec.Name,
		})
	}
	return msgs, nil
}

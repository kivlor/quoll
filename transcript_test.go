package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadTranscriptRejectsInvalidRecords(t *testing.T) {
	for _, tc := range []struct {
		name, line, want string
	}{
		{"malformed JSON", `{"role":`, "bad transcript line"},
		{"unknown role", `{"role":"developer"}`, `unsupported transcript role "developer"`},
		{"missing role", `{"content":"hi"}`, `unsupported transcript role ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "session.jsonl")
			data := "{\"role\":\"user\",\"content\":\"hello\"}\n\n" + tc.line + "\n"
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			msgs, err := loadTranscript(path)
			want := fmt.Sprintf("%s:3: %s", path, tc.want)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("loadTranscript error = %v, want %q", err, want)
			}
			if len(msgs) != 0 {
				t.Fatalf("invalid transcript returned partial history: %+v", msgs)
			}
		})
	}
}

func TestWorkspaceTranscriptDoesNotOverwriteExistingSession(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".quoll", "session.jsonl")
	tr, err := newWorkspaceTranscript(root, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.append(message{Role: "user", Content: "  first line\n\nlast line\n"}); err != nil {
		_ = tr.close()
		t.Fatal(err)
	}
	if err := tr.close(); err != nil {
		t.Fatal(err)
	}

	duplicate, err := newWorkspaceTranscript(root, path)
	if err == nil {
		_ = duplicate.close()
		t.Fatal("opened an existing workspace transcript")
	}
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("duplicate error = %v, want fs.ErrExist", err)
	}
	msgs, err := loadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Content != "  first line\n\nlast line\n" {
		t.Fatalf("existing transcript did not round-trip unchanged: %+v", msgs)
	}
}

func TestWorkspaceTranscriptRejectsExternalSymlink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".quoll")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	tr, err := newWorkspaceTranscript(root, filepath.Join(root, ".quoll", "session.jsonl"))
	if err == nil {
		_ = tr.close()
		t.Fatal("opened a transcript outside the workspace")
	}
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("external directory was modified: %v", entries)
	}
}

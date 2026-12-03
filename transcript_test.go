package main

import (
	"fmt"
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

func TestHomeTranscriptWritesUnderQuollSessions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()

	tr, err := newHomeTranscript(root)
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

	// The file lands under ~/.quoll/sessions, named after the workspace root.
	sessions := filepath.Join(home, ".quoll", "sessions")
	matches, err := filepath.Glob(filepath.Join(sessions, filepath.Base(root)+"-*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("session files = %v", matches)
	}
	info, err := os.Stat(sessions)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("sessions dir mode = %o, want 700", perm)
	}
	msgs, err := loadTranscript(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].Role != "user" || msgs[0].Content != "  first line\n\nlast line\n" {
		t.Fatalf("transcript did not round-trip unchanged: %+v", msgs)
	}
}

func TestHomeTranscriptDoesNotOverwriteExistingSession(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := t.TempDir()

	paths := make([]string, 2)
	for i := range paths {
		tr, err := newHomeTranscript(root)
		if err != nil {
			t.Fatal(err)
		}
		// The second call in the same process and second must pick a
		// fresh name rather than append to or clobber the first.
		if err := tr.append(message{Role: "user", Content: fmt.Sprintf("run %d", i)}); err != nil {
			_ = tr.close()
			t.Fatal(err)
		}
		if err := tr.close(); err != nil {
			t.Fatal(err)
		}
		paths[i] = tr.f.Name()
	}
	if paths[0] == paths[1] {
		t.Fatalf("both runs wrote the same session file: %s", paths[0])
	}
	for i, path := range paths {
		msgs, err := loadTranscript(path)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 1 || msgs[0].Content != fmt.Sprintf("run %d", i) {
			t.Fatalf("session %q did not round-trip unchanged: %+v", path, msgs)
		}
	}
}

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEmbeddedTurnRoundTrip(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "a.txt", "first\n  second\r\nlast")
	gen := &fakeGen{steps: []fakeStep{
		{text: "Reading the second line.\n" + callXML("read", "path", "a.txt", "offset", "2", "limit", "1")},
		{text: "Done."},
	}}
	if _, err := newTestLoop(t, gen, root).Run(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	msgs := gen.seen[1]
	if len(msgs) != 2 || msgs[0].Content != "Reading the second line." {
		t.Fatalf("unexpected transcript: %+v", msgs)
	}
	if !strings.HasPrefix(msgs[1].Content, "  second\r\n") || !strings.Contains(msgs[1].Content, "resume at line 3") {
		t.Fatalf("range request was not dispatched correctly: %q", msgs[1].Content)
	}
	prompt := renderAssistant(msgs[0])
	if strings.Count(prompt, toolCallOpen) != 1 || !strings.Contains(prompt, "<parameter=offset>\n2\n") {
		t.Fatalf("call not rendered exactly once: %s", prompt)
	}
}

func TestTranscriptFailureStopsToolExecution(t *testing.T) {
	root := t.TempDir()
	gen := &fakeGen{steps: []fakeStep{{text: callXML("write", "path", "out.txt", "content", "data")}}}
	l := newTestLoop(t, gen, root)
	sentinel := errors.New("transcript unavailable")
	l.OnAppend = func(message) error { return sentinel }
	if _, err := l.Run(context.Background(), nil); !errors.Is(err, sentinel) {
		t.Fatalf("got %v, want persistence error", err)
	}
	if _, err := os.Stat(filepath.Join(root, "out.txt")); !os.IsNotExist(err) {
		t.Fatalf("unexpected file stat: %v", err)
	}
}

func TestImplicitTranscriptDoesNotFollowExternalSymlink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, ".quoll")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	tr, err := newWorkspaceTranscript(root, sessionPath(root))
	if err == nil {
		_ = tr.close()
		t.Fatal("opened transcript outside workspace")
	}
}

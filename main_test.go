package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// main_test covers the CLI layer: run() with flags, stdin prompt, missing
// config, version, and session replay. newEngineFn is swapped for a fake
// generator so no native libs or GGUF are needed.

// installFakeEngine swaps newEngineFn for the duration of the test and
// returns the underlying scripted generator. fakeGen has a no-op Close, so it
// satisfies modelEngine.
func installFakeEngine(t *testing.T, steps ...fakeStep) *fakeGen {
	t.Helper()
	gen := &fakeGen{steps: steps}
	orig := newEngineFn
	newEngineFn = func(_ loadConfig, _ requestConfig, _ daemonOpts) (modelEngine, error) {
		return gen, nil
	}
	t.Cleanup(func() { newEngineFn = orig })
	return gen
}

func TestCLIVersion(t *testing.T) {
	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("version exit code = %d", code)
	}
}

func TestCLIMissingModel(t *testing.T) {
	// An isolated home keeps the assertion hermetic: a real ~/.quoll with a
	// cached default model would resolve the model and run to completion.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("QUOLL_MODEL", "")
	t.Setenv("YZMA_LIB", "")
	t.Setenv("QUOLL_LIB", "")
	installFakeEngine(t, fakeStep{text: "should not run"})
	// Even with the engine faked, a missing model path is rejected by flags
	// validation before inference. Point -lib so the check that fires is model.
	code := run([]string{"-lib", "/tmp/fake-lib", "hi"})
	if code == 0 {
		t.Fatal("missing model should fail")
	}
}

func TestCLIBadRoot(t *testing.T) {
	installFakeEngine(t, fakeStep{text: "should not run"})
	code := run([]string{"-root", "/nonexistent-dir-xyz", "-model", "m.gguf", "hi"})
	if code == 0 {
		t.Fatal("bad root should fail")
	}
}

func TestCLIStdinPrompt(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir() // implicit sessions go to ~/.quoll/sessions
	t.Setenv("HOME", home)
	writeFile(t, root, "a.go", "package a // TODO: x\n")
	gen := installFakeEngine(t,
		fakeStep{text: callXML("find", "glob", "*.go")},
		fakeStep{text: "found the TODO"},
	)

	oldStdin, oldStdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	r, wStdin, _ := os.Pipe()
	os.Stdin = r
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	go func() {
		_, _ = fmt.Fprint(wStdin, "find the TODO comments")
		_ = wStdin.Close()
	}()

	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib"})
	os.Stdout = oldStdout
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}
	if gen.n != 2 {
		t.Fatalf("generator used %d steps", gen.n)
	}

	matches, _ := filepath.Glob(filepath.Join(home, ".quoll", "sessions", "*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("transcript files = %v", matches)
	}
	msgs, err := loadTranscript(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"system", "user", "assistant", "tool", "assistant"}
	if strings.Join(roles(msgs), ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles(msgs), want)
	}
	if !strings.Contains(msgs[3].Content, "a.go") {
		t.Fatalf("find result missing from transcript: %q", msgs[3].Content)
	}
}

func TestCLIInteractiveNoPrompt(t *testing.T) {
	root := t.TempDir()
	installFakeEngine(t, fakeStep{text: "should not run"})
	orig := stdinTTY
	stdinTTY = func() bool { return true }
	t.Cleanup(func() { stdinTTY = orig })
	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib"})
	if code == 0 {
		t.Fatal("no prompt on an interactive stdin should fail instead of waiting")
	}
}

func TestCLIEmptyPipedPrompt(t *testing.T) {
	root := t.TempDir()
	installFakeEngine(t, fakeStep{text: "should not run"})

	oldStdin, oldStdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	r, wStdin, _ := os.Pipe()
	os.Stdin = r
	_ = wStdin.Close() // a pipe that closes with nothing written
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull

	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib"})
	os.Stdout = oldStdout
	if code == 0 {
		t.Fatal("an empty piped stdin should fail")
	}
}

func TestCLISessionResumeAndReplay(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "sess.jsonl")
	installFakeEngine(t, fakeStep{text: "first answer"}, fakeStep{text: "second answer"})

	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib",
		"-session", session, "first prompt"})
	if code != 0 {
		os.Stdout = oldStdout
		t.Fatalf("first run exit = %d", code)
	}
	code = run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib",
		"-session", session, "second prompt"})
	os.Stdout = oldStdout
	if code != 0 {
		t.Fatalf("second run exit = %d", code)
	}

	// replay mode: no prompt, no model load -> prints last assistant message
	r, w, _ := os.Pipe()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, w
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	code = run([]string{"-root", root, "-session", session})
	_ = w.Close()
	out, _ := readAll(r)
	if code != 0 {
		t.Fatalf("replay exit = %d", code)
	}
	if strings.TrimSpace(string(out)) != "second answer" {
		t.Fatalf("replay printed %q", out)
	}

	// Resume must append prior context: the second run saw the first turn.
	loaded, err := loadTranscript(session)
	if err != nil {
		t.Fatal(err)
	}
	// system,user,assistant (first run) + user,assistant (resumed run)
	if len(loaded) != 5 {
		t.Fatalf("transcript lines = %d: %+v", len(loaded), loaded)
	}
	wantRoles := "system,user,assistant,user,assistant"
	if got := strings.Join(roles(loaded), ","); got != wantRoles {
		t.Fatalf("roles = %s, want %s", got, wantRoles)
	}
}

func TestCLIUnknownToolContinues(t *testing.T) {
	root := t.TempDir()
	home := t.TempDir() // implicit sessions go to ~/.quoll/sessions
	t.Setenv("HOME", home)
	installFakeEngine(t,
		fakeStep{text: callXML("exec", "cmd", "ls")},
		fakeStep{text: "recovered"},
	)

	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	defer func() { os.Stdout = oldStdout }()

	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib", "go"})
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".quoll", "sessions", "*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("transcripts = %v", matches)
	}
	msgs, err := loadTranscript(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	var toolRes string
	for _, m := range msgs {
		if m.Role == "tool" {
			toolRes = m.Content
		}
	}
	if !strings.Contains(toolRes, "unknown function") {
		t.Fatalf("tool result = %q", toolRes)
	}
}

func TestCLIReplayNeedsNoModel(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "sess.jsonl")
	installFakeEngine(t, fakeStep{text: "an answer"})
	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	code := run([]string{"-root", root, "-model", "m.gguf", "-lib", "/tmp/fake-lib",
		"-session", session, "make an answer"})
	os.Stdout = oldStdout
	if code != 0 {
		t.Fatalf("first run exit = %d", code)
	}

	// Replay with no -model/-lib at all: must succeed without loading a model.
	r, w, _ := os.Pipe()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, w
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	t.Setenv("QUOLL_MODEL", "")
	t.Setenv("YZMA_LIB", "")
	t.Setenv("QUOLL_LIB", "")
	code = run([]string{"-root", root, "-session", session})
	_ = w.Close()
	out, _ := readAll(r)
	if code != 0 {
		t.Fatalf("replay exit = %d", code)
	}
	if strings.TrimSpace(string(out)) != "an answer" {
		t.Fatalf("replay printed %q", out)
	}
}

func readAll(f *os.File) ([]byte, error) {
	var buf []byte
	b := make([]byte, 4096)
	for {
		n, err := f.Read(b)
		buf = append(buf, b[:n]...)
		if err != nil {
			return buf, nil
		}
	}
}

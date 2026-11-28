package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// main_test covers the CLI layer: run() with flags, stdin prompt, missing
// config, version, and session replay.

// newFakeOpenAI returns a canned OpenAI-compatible chat-completions server
// that walks the given scripted responses (content or tool call).
func newFakeOpenAI(t *testing.T, responses []string) *httptest.Server {
	t.Helper()
	var n int
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			w.WriteHeader(404)
			return
		}
		if n >= len(responses) {
			t.Errorf("script exhausted after %d responses", n)
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"script exhausted"}}]}`)
			return
		}
		fmt.Fprint(w, responses[n])
		n++
	}))
}

func TestCLIVersion(t *testing.T) {
	if code := run([]string{"--version"}); code != 0 {
		t.Fatalf("version exit code = %d", code)
	}
}

func TestCLIMissingModel(t *testing.T) {
	t.Setenv("QUOLL_MODEL", "")
	code := run([]string{"-base-url", "http://localhost:1", "hi"})
	if code == 0 {
		t.Fatal("missing model should fail")
	}
}

func TestCLIBadRoot(t *testing.T) {
	t.Setenv("QUOLL_MODEL", "m")
	code := run([]string{"-root", "/nonexistent-dir-xyz", "hi"})
	if code == 0 {
		t.Fatal("bad root should fail")
	}
}

func TestCLIStdinPrompt(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.go", "package a // TODO: x\n")
	srv := newFakeOpenAI(t, []string{
		assistantJSON("", call("c1", "find", map[string]string{"glob": "*.go"})),
		assistantJSON("found the TODO"),
	})
	defer srv.Close()

	oldStdin, oldStdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	r, wStdin, _ := os.Pipe()
	os.Stdin = r
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	go func() {
		fmt.Fprint(wStdin, "find the TODO comments")
		wStdin.Close()
	}()

	code := run([]string{"-root", root, "-model", "m", "-base-url", srv.URL})
	os.Stdout = oldStdout
	if code != 0 {
		t.Fatalf("exit code = %d", code)
	}

	// transcript must exist under .quoll and contain the full loop
	matches, _ := filepath.Glob(filepath.Join(root, ".quoll", "*.jsonl"))
	if len(matches) != 1 {
		t.Fatalf("transcript files = %v", matches)
	}
	msgs, err := loadTranscript(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	roles := []string{}
	for _, m := range msgs {
		roles = append(roles, m.Role)
	}
	// system, user, assistant(find), tool, assistant(final)
	want := []string{"system", "user", "assistant", "tool", "assistant"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if !strings.Contains(msgs[3].Content, "a.go") {
		t.Fatalf("find result missing from transcript: %q", msgs[3].Content)
	}
}

func TestCLISessionResumeAndReplay(t *testing.T) {
	root := t.TempDir()
	session := filepath.Join(root, "sess.jsonl")

	responses := []string{assistantJSON("first answer"), assistantJSON("second answer")}
	srv := newFakeOpenAI(t, responses)
	defer srv.Close()

	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	code := run([]string{"-root", root, "-model", "m", "-base-url", srv.URL,
		"-session", session, "first prompt"})
	if code != 0 {
		os.Stdout = oldStdout
		t.Fatalf("first run exit = %d", code)
	}
	code = run([]string{"-root", root, "-model", "m", "-base-url", srv.URL,
		"-session", session, "second prompt"})
	if code != 0 {
		os.Stdout = oldStdout
		t.Fatalf("second run exit = %d", code)
	}
	os.Stdout = oldStdout

	// replay mode: no prompt, no API hit -> prints last assistant message
	r, w, _ := os.Pipe()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = r, w
	defer func() { os.Stdin, os.Stdout = oldStdin, oldStdout }()
	code = run([]string{"-root", root, "-session", session})
	w.Close()
	out, _ := readAll(r)
	if code != 0 {
		t.Fatalf("replay exit = %d", code)
	}
	if strings.TrimSpace(string(out)) != "second answer" {
		t.Fatalf("replay printed %q", out)
	}
}

func TestCLIUnknownToolContinues(t *testing.T) {
	root := t.TempDir()
	srv := newFakeOpenAI(t, []string{
		assistantJSON("", call("c1", "exec", map[string]string{"cmd": "ls"})),
		assistantJSON("recovered"),
	})
	defer srv.Close()

	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	defer func() { os.Stdout = oldStdout }()

	code := run([]string{"-root", root, "-model", "m", "-base-url", srv.URL, "-api-key", "k", "go"})
	if code != 0 {
		t.Fatalf("exit = %d", code)
	}
	matches, _ := filepath.Glob(filepath.Join(root, ".quoll", "*.jsonl"))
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
	if !strings.Contains(toolRes, "unknown tool exec") {
		t.Fatalf("tool result = %q", toolRes)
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

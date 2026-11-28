package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func writeFixture(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	writeFixture(t, root, "a.go", "package a\n\n// TODO: fix a\nfunc A() {}\n")
	writeFixture(t, root, "sub/b.go", "package b\n// todo: fix b\n")
	writeFixture(t, root, "sub/.hidden/h.go", "package h // TODO: hidden\n")
	writeFixture(t, root, ".skip.go", "package skip // TODO: skip\n")
	writeFixture(t, root, "notes.txt", "TODO in text\n")
	writeFixture(t, root, "bin.dat", "TODO\x00binary\n")
	return root
}

func TestTruncateRuneBoundary(t *testing.T) {
	s := strings.Repeat("é", 3000) // 2 bytes per rune
	got := truncate(s, 100)
	if len(got) > 148 { // 100 + marker
		t.Fatalf("len = %d, want <= 148", len(got))
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncated string is not valid UTF-8")
	}
	if !strings.Contains(got, "[truncated at") {
		t.Fatalf("missing marker: %q", got)
	}
	// cut must land exactly on a rune boundary
	if n := len(got); n > 0 && !utf8.RuneStart(got[0]) {
		t.Fatal("starts mid-rune")
	}
}

func TestFindGlob(t *testing.T) {
	root := fixture(t)
	out, err := toolFind(root, `{"glob":"**/*.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	want := map[string]bool{"a.go": true, "sub/b.go": true}
	for _, l := range lines {
		delete(want, l)
	}
	if len(want) != 0 {
		t.Fatalf("missing paths %v in output:\n%s", want, out)
	}
	if strings.Contains(out, ".hidden") || strings.Contains(out, ".skip.go") {
		t.Fatalf("hidden files leaked:\n%s", out)
	}
	if strings.Contains(out, "bin.dat") || strings.Contains(out, "notes.txt") {
		t.Fatalf("non-.go files leaked:\n%s", out)
	}

	// bare glob matches basenames at any depth
	out, err = toolFind(root, `{"glob":"*.go"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "sub/b.go") {
		t.Fatalf("*.go should match nested basenames:\n%s", out)
	}
}

func TestFindGrep(t *testing.T) {
	root := fixture(t)
	out, err := toolFind(root, `{"grep":"todo"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "a.go\n   3: // TODO: fix a") {
		t.Fatalf("a.go match missing:\n%s", out)
	}
	if !strings.Contains(out, "sub/b.go\n   2: // todo: fix b") {
		t.Fatalf("sub/b.go match missing:\n%s", out)
	}
	if strings.Contains(out, "bin.dat") {
		t.Fatalf("binary file was grepped:\n%s", out)
	}
	if strings.Contains(out, ".hidden") {
		t.Fatalf("hidden file was grepped:\n%s", out)
	}
}

func TestFindGlobAndGrepMutuallyExclusive(t *testing.T) {
	_, err := toolFind(fixture(t), `{"glob":"*.go","grep":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("want mutual-exclusion error, got %v", err)
	}
}

func TestFindLimitAndMarker(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 60; i++ {
		writeFixture(t, root, "f"+string(rune('a'+i%26))+string(rune('0'+i/26))+".txt", "x")
	}
	out, err := toolFind(root, `{"limit":10}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "... 50 more (use a narrower glob)") {
		t.Fatalf("missing truncation marker:\n%s", out)
	}
	if strings.Contains(out, "(no matches)") {
		t.Fatal("no-match marker in non-empty result")
	}
}

func TestFindNoMatches(t *testing.T) {
	out, err := toolFind(fixture(t), `{"glob":"*.zig"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "(no matches)" {
		t.Fatalf("got %q", out)
	}
}

func TestRead(t *testing.T) {
	root := t.TempDir()
	var content strings.Builder
	for i := 1; i <= 10; i++ {
		content.WriteString(strings.Repeat("x", i) + "\n")
	}
	writeFixture(t, root, "f.txt", content.String())

	out, err := toolRead(root, `{"path":"f.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != content.String() {
		t.Fatalf("read altered file content: %q", out)
	}
	writeFixture(t, root, "raw.txt", "  hello\r\n\nno final newline")
	if out := runTool(root, "read", `{"path":"raw.txt"}`, 20000); out != "  hello\r\n\nno final newline" {
		t.Fatalf("read altered whitespace: %q", out)
	}

	out, err = toolRead(root, `{"path":"f.txt","offset":3,"limit":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if out != "xxx\nxxxx\n\n... [more lines; resume at line 5]" {
		t.Fatalf("offset/limit gave:\n%q", out)
	}
}

func TestReadErrors(t *testing.T) {
	root := fixture(t)
	if out := runTool(root, "read", `{"path":"nope.txt"}`, 20000); !strings.Contains(out, `"error"`) {
		t.Fatalf("missing file should be an error JSON, got %q", out)
	}
	if out := runTool(root, "read", `{"path":".."}`, 20000); !strings.Contains(out, `"error"`) {
		t.Fatalf("escaping path should be an error JSON, got %q", out)
	}
	if out := runTool(root, "read", `{"path":"sub"}`, 20000); !strings.Contains(out, `"error"`) {
		t.Fatalf("directory read should be an error JSON, got %q", out)
	}
	if out := runTool(root, "read", `{}`, 20000); !strings.Contains(out, `"error"`) {
		t.Fatalf("missing path should be an error JSON, got %q", out)
	}
}

func TestWrite(t *testing.T) {
	root := t.TempDir()
	out, err := toolWrite(root, `{"path":"d1/d2/f.txt","content":"hello"}`)
	if err != nil {
		t.Fatal(err)
	}
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("write result not JSON: %q", out)
	}
	if res["path"] != "d1/d2/f.txt" || res["bytes"] != float64(5) {
		t.Fatalf("write result = %v", res)
	}
	data, err := os.ReadFile(filepath.Join(root, "d1", "d2", "f.txt"))
	if err != nil || string(data) != "hello" {
		t.Fatalf("file not written: %v %q", err, data)
	}

	if _, err := toolWrite(root, `{"path":"d1"}`); err == nil {
		t.Fatal("missing content should be an error")
	}
	if _, err := toolWrite(root, `{"content":"x"}`); err == nil {
		t.Fatal("missing path should be an error")
	}
}

func TestWriteEscape(t *testing.T) {
	root := t.TempDir()
	for _, args := range []string{
		`{"path":"../out.txt","content":"x"}`,
		`{"path":"/etc/out.txt","content":"x"}`,
		`{"path":"a/../../out.txt","content":"x"}`,
	} {
		if out := runTool(root, "write", args, 20000); !strings.Contains(out, `"error"`) {
			t.Fatalf("%s should be an error JSON, got %q", args, out)
		}
	}
	if _, err := os.Stat(filepath.Dir(root) + "/out.txt"); err == nil {
		t.Fatal("escaped write happened")
	}
}

func TestRunToolUnknown(t *testing.T) {
	out := runTool(t.TempDir(), "exec", `{}`, 20000)
	if !strings.Contains(out, "unknown tool exec") {
		t.Fatalf("got %q", out)
	}
}

func TestRunToolTruncation(t *testing.T) {
	out := runTool(t.TempDir(), "read", "{}", 40) // error path, short
	if !strings.Contains(out, `"error"`) {
		t.Fatalf("got %q", out)
	}
}

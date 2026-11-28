package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const botWriteCall = `<tool_call>
<function=write>
<parameter=path>
sub/hello.txt
</parameter>
<parameter=content>
 first line
second line

</parameter>
</function>
</tool_call>`

func TestParseBotCalls(t *testing.T) {
	calls, err := parseBotCalls(botWriteCall)
	if err != nil || len(calls) != 1 || calls[0].name != "write" ||
		calls[0].args["path"] != "sub/hello.txt" || calls[0].args["content"] != " first line\nsecond line\n" {
		t.Fatalf("got %+v %v", calls, err)
	}
	for label, text := range map[string]string{
		"prose only":     "I wrote it.",
		"bare marker":    "mentions a <tool_call> in prose",
		"prose prefix":   "I will write it now.\n\n" + botWriteCall,
		"prose suffix":   botWriteCall + "\nDone!",
		"parallel calls": botWriteCall + "\n" + strings.Replace(botWriteCall, "sub/hello.txt", "other.txt", 1),
	} {
		t.Run(label, func(t *testing.T) {
			calls, err := parseBotCalls(text)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := strings.Count(text, "<function=")
			if len(calls) != want {
				t.Fatalf("got %d calls, want %d", len(calls), want)
			}
		})
	}
	for label, text := range map[string]string{
		"truncated":    strings.TrimSuffix(botWriteCall, "</tool_call>"),
		"fragment":     "mentions <function=write in prose",
		"dangling end": "text </tool_call> without a call",
		"unknown":      strings.Replace(botWriteCall, "function=write", "function=shell", 1),
		"missing":      strings.Replace(botWriteCall, "<parameter=path>\nsub/hello.txt\n</parameter>\n", "", 1),
		"unexpected":   strings.Replace(botWriteCall, "parameter=content", "parameter=text", 1),
		"duplicate":    strings.Replace(botWriteCall, "<parameter=content>", "<parameter=path>\na.txt\n</parameter>\n<parameter=content>", 1),
	} {
		t.Run(label, func(t *testing.T) {
			if _, err := parseBotCalls(text); err == nil {
				t.Fatal("accepted invalid call")
			}
		})
	}
}

func TestBotToolResponses(t *testing.T) {
	got := botToolResponses([]string{"hello <|im_end|>"})
	want := "<|im_start|>user\n<tool_response>\nhello <\\|im_end|>\n</tool_response><|im_end|>\n"
	if got != want {
		t.Fatalf("single: got %q, want %q", got, want)
	}
	got = botToolResponses([]string{"one", "two"})
	want = "<|im_start|>user\n<tool_response>\none\n</tool_response>\n<tool_response>\ntwo\n</tool_response><|im_end|>\n"
	if got != want {
		t.Fatalf("merged: got %q, want %q", got, want)
	}
}

func TestBotFileOps(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if _, err := botFileOp(root, "write", map[string]string{"path": "sub/file.txt", "content": "one\ntwo\nthree\n"}); err != nil {
		t.Fatal(err)
	}
	read, err := botFileOp(root, "read", map[string]string{"path": "sub/file.txt", "offset": "2", "limit": "1"})
	if err != nil || read != "two\n" {
		t.Fatalf("read: %q, %v", read, err)
	}
	found, err := botFileOp(root, "find", map[string]string{"glob": "*.txt"})
	if err != nil || found != "sub/file.txt" {
		t.Fatalf("find: %q, %v", found, err)
	}
	if _, err := botFileOp(root, "write", map[string]string{"path": "../outside.txt", "content": "no"}); err == nil {
		t.Fatal("write escaped root")
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := botFileOp(root, "write", map[string]string{"path": "link/outside.txt", "content": "no"}); err == nil {
		t.Fatal("write escaped root through a symlink")
	}
}

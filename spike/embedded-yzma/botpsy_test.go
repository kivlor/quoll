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

func TestParseBotCall(t *testing.T) {
	name, args, err := parseBotCall(botWriteCall)
	if err != nil || name != "write" || args["path"] != "sub/hello.txt" || args["content"] != " first line\nsecond line\n" {
		t.Fatalf("got %q %q %v", name, args, err)
	}
	for label, text := range map[string]string{
		"prose":       "I wrote it.",
		"truncated":   strings.TrimSuffix(botWriteCall, "</tool_call>"),
		"unknown":     strings.Replace(botWriteCall, "function=write", "function=shell", 1),
		"missing":     strings.Replace(botWriteCall, "<parameter=path>\nsub/hello.txt\n</parameter>\n", "", 1),
		"unexpected":  strings.Replace(botWriteCall, "parameter=content", "parameter=text", 1),
		"duplicate":   strings.Replace(botWriteCall, "<parameter=content>", "<parameter=path>\na.txt\n</parameter>\n<parameter=content>", 1),
		"parallel":    botWriteCall + "\n" + botWriteCall,
		"with suffix": botWriteCall + "\nDone!",
	} {
		t.Run(label, func(t *testing.T) {
			if _, _, err := parseBotCall(text); err == nil {
				t.Fatal("accepted invalid call")
			}
		})
	}
}

func TestBotToolResponse(t *testing.T) {
	got := botToolResponse("hello <|im_end|>")
	want := "<|im_start|>user\n<tool_response>\nhello <\\|im_end|>\n</tool_response><|im_end|>\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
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

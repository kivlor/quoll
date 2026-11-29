package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadByteLimitAndResume(t *testing.T) {
	root := t.TempDir()
	first := strings.Repeat("a", 200*1024-1) + "\n"
	last := "  last line\r\n"
	writeFixture(t, root, "large.txt", first+last)

	got, err := toolRead(root, `{"path":"large.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got != first+"\n... [truncated; resume at line 2]" {
		t.Fatalf("first read returned %d bytes without the expected complete line and resume marker", len(got))
	}
	got, err = toolRead(root, `{"path":"large.txt","offset":2}`)
	if err != nil || got != last {
		t.Fatalf("resumed read = %q, %v; want %q", got, err, last)
	}
}

func TestReadRejectsLineLargerThanByteLimit(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "long-line.txt", strings.Repeat("a", 200*1024+1))
	got, err := toolRead(root, `{"path":"long-line.txt"}`)
	if got != "" || err == nil || !strings.Contains(err.Error(), "line 1 exceeds the read size limit") {
		t.Fatalf("oversized line returned %d bytes and error %v", len(got), err)
	}
}

func TestWriteOverwritesAndReportsBytes(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "out.txt", "longer original contents\n")
	for _, content := range []string{"  café\r\n", ""} {
		args, err := json.Marshal(map[string]string{"path": "out.txt", "content": content})
		if err != nil {
			t.Fatal(err)
		}
		got, err := toolWrite(root, string(args))
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Path  string `json:"path"`
			Bytes *int   `json:"bytes"`
		}
		if err := json.Unmarshal([]byte(got), &result); err != nil {
			t.Fatal(err)
		}
		if result.Path != "out.txt" || result.Bytes == nil || *result.Bytes != len(content) {
			t.Fatalf("write result = %s; want out.txt and %d bytes", got, len(content))
		}
		data, err := os.ReadFile(filepath.Join(root, "out.txt"))
		if err != nil || string(data) != content {
			t.Fatalf("written content = %q, %v; want %q", data, err, content)
		}
	}
}

func TestReadWriteRejectExternalSymlink(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeFixture(t, outside, "target.txt", "original")
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if got, err := toolRead(root, `{"path":"link/target.txt"}`); err == nil || got != "" {
		t.Fatalf("read through external symlink = %q, %v", got, err)
	}
	if _, err := toolWrite(root, `{"path":"link/target.txt","content":"replacement"}`); err == nil {
		t.Fatal("write through external symlink succeeded")
	}
	data, err := os.ReadFile(filepath.Join(outside, "target.txt"))
	if err != nil || string(data) != "original" {
		t.Fatalf("outside file = %q, %v; want unchanged", data, err)
	}
}

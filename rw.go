package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type readArgs struct {
	Path   string `json:"path"`
	Offset int    `json:"offset"`
	Limit  int    `json:"limit"`
}

type writeArgs struct {
	Path    *string `json:"path"`
	Content *string `json:"content"`
}

func toolRead(root, raw string) (string, error) {
	var a readArgs
	if raw == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", fmt.Errorf("read: invalid arguments: %v", err)
	}
	if a.Path == "" {
		return "", errors.New("read: path is required")
	}
	full, err := jail(root, a.Path)
	if err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	info, err := os.Stat(full)
	if err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	if info.IsDir() {
		return "", fmt.Errorf("read: %s is a directory", a.Path)
	}
	f, err := os.Open(full)
	if err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	defer f.Close()

	offset, limit := max(a.Offset, 1), clamp(a.Limit, 2000, 5000)
	var b strings.Builder
	total, ln := 0, 0
	sc := newLineScanner(f)
	for sc.Scan() {
		ln++
		if ln < offset {
			continue
		}
		if ln >= offset+limit {
			break
		}
		line := fmt.Sprintf("%4d: %s\n", ln, sc.Text())
		if total+len(line) > 200*1024 {
			break
		}
		b.WriteString(line)
		total += len(line)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	if b.Len() == 0 {
		return "(empty)", nil
	}
	return b.String(), nil
}

func toolWrite(root, raw string) (string, error) {
	var a writeArgs
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", fmt.Errorf("write: invalid arguments: %v", err)
	}
	if a.Path == nil || *a.Path == "" {
		return "", errors.New("write: path is required")
	}
	if a.Content == nil {
		return "", errors.New("write: content is required")
	}
	full, err := jail(root, *a.Path)
	if err != nil {
		return "", fmt.Errorf("write: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", fmt.Errorf("write: %v", err)
	}
	if err := os.WriteFile(full, []byte(*a.Content), 0o644); err != nil {
		return "", fmt.Errorf("write: %v", err)
	}
	out, err := json.Marshal(map[string]any{"path": *a.Path, "bytes": len(*a.Content)})
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func newLineScanner(f *os.File) *bufio.Scanner {
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 2*1024*1024)
	return sc
}

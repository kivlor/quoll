package main

import (
	"bufio"
	"bytes"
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
	if _, err := jail(root, a.Path); err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	if info, err := dir.Stat(a.Path); err != nil {
		return "", fmt.Errorf("read: %w", err)
	} else if !info.Mode().IsRegular() {
		return "", fmt.Errorf("read: %s is not a regular file", a.Path)
	}
	f, err := dir.Open(a.Path)
	if err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	defer func() { _ = f.Close() }()

	offset, limit := max(a.Offset, 1), clamp(a.Limit, 2000, 5000)
	var b strings.Builder
	ln := 0
	sc := newLineScanner(f)
	sc.Split(scanRawLine)
	for sc.Scan() {
		ln++
		if ln < offset {
			continue
		}
		if ln-offset >= limit {
			return b.String() + fmt.Sprintf("\n... [more lines; resume at line %d]", ln), nil
		}
		line := sc.Text()
		if b.Len()+len(line) > 200*1024 {
			if b.Len() == 0 {
				return "", fmt.Errorf("read: line %d exceeds the read size limit", ln)
			}
			return b.String() + fmt.Sprintf("\n... [truncated; resume at line %d]", ln), nil
		}
		b.WriteString(line)
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("read: %v", err)
	}
	return b.String(), nil
}

func scanRawLine(data []byte, atEOF bool) (int, []byte, error) {
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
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
	if _, err := jail(root, *a.Path); err != nil {
		return "", fmt.Errorf("write: %w", err)
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	path := *a.Path
	if err := dir.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("write: %w", err)
	}
	if info, err := dir.Stat(path); err == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("write: %s is not a regular file", path)
	} else if err != nil && !os.IsNotExist(err) {
		return "", fmt.Errorf("write: %w", err)
	}
	if err := dir.WriteFile(path, []byte(*a.Content), 0o644); err != nil {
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

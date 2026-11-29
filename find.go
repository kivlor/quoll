package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type findArgs struct {
	Glob  string `json:"glob"`
	Grep  string `json:"grep"`
	Limit int    `json:"limit"`
}

func toolFind(root, raw string) (string, error) {
	var a findArgs
	if raw == "" {
		raw = "{}"
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return "", fmt.Errorf("find: invalid arguments: %v", err)
	}
	if a.Glob != "" && a.Grep != "" {
		return "", errors.New("find: glob and grep are mutually exclusive")
	}
	limit := clamp(a.Limit, 50, 200)
	re, reAlt, err := compileGlob(a.Glob)
	if err != nil {
		return "", err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = dir.Close() }()
	grep, blocks, more := strings.ToLower(a.Grep), []string{}, 0
	for _, rel := range listFiles(dir.FS()) {
		if re != nil && !matchGlob(re, reAlt, a.Glob, rel) {
			continue
		}
		block := rel
		if grep != "" {
			lines, ok := grepFile(dir, rel, grep)
			if !ok || len(lines) == 0 {
				continue
			}
			block = rel + "\n" + strings.Join(lines, "\n")
		}
		if len(blocks) >= limit {
			more++
			continue
		}
		blocks = append(blocks, block)
	}
	if len(blocks) == 0 {
		return "(no matches)", nil
	}
	out := strings.Join(blocks, "\n")
	if more > 0 {
		out += fmt.Sprintf("\n... %d more (use a narrower glob)", more)
	}
	return out, nil
}

// listFiles walks root for regular files (root-relative slash paths), pruning hidden entries and never following symlinks.
func listFiles(root fs.FS) []string {
	var rels []string
	_ = fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error { // walkfn never errors
		if err != nil {
			return nil // unreadable entry: skip
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") { // hidden dirs prune, files skip
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rels = append(rels, p)
		return nil
	})
	return rels
}

// compileGlob compiles a glob into a regexp, plus an "alt" regexp when the
// pattern starts with **/ so "**/x" also matches top-level "x".
func compileGlob(pat string) (*regexp.Regexp, *regexp.Regexp, error) {
	if pat == "" {
		return nil, nil, nil
	}
	re, err := globRegexp(pat)
	if err != nil {
		return nil, nil, fmt.Errorf("find: bad glob: %v", err)
	}
	if !strings.HasPrefix(pat, "**/") {
		return re, nil, nil
	}
	if reAlt, err := globRegexp(strings.TrimPrefix(pat, "**/")); err == nil {
		return re, reAlt, nil
	}
	return re, nil, nil
}

func matchGlob(re, reAlt *regexp.Regexp, pat, rel string) bool {
	if re.MatchString(rel) || (reAlt != nil && reAlt.MatchString(rel)) {
		return true
	}
	return !strings.Contains(pat, "/") && re.MatchString(filepath.Base(rel))
}

// globRegexp compiles a shell-style pattern: ** spans separators, * and ?
// do not.
var globReplacer = strings.NewReplacer(`\*\*`, `.*`, `\*`, `[^/]*`, `\?`, `[^/]`)

func globRegexp(pat string) (*regexp.Regexp, error) {
	return regexp.Compile("^" + globReplacer.Replace(regexp.QuoteMeta(pat)) + "$")
}

// grepFile returns up to 5 matching lines ("%4d: text") from p, or ok=false
// for unreadable or binary-looking files (NUL in first 8192 bytes).
func grepFile(root *os.Root, p, needle string) ([]string, bool) {
	f, err := root.Open(p)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 8192)
	n, _ := io.ReadFull(f, head)
	if n > 0 && bytes.IndexByte(head[:n], 0) >= 0 {
		return nil, false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, false
	}
	sc := newLineScanner(f)
	var lines []string
	ln := 0
	for sc.Scan() && len(lines) < 5 {
		ln++
		if strings.Contains(strings.ToLower(sc.Text()), needle) {
			lines = append(lines, fmt.Sprintf("%4d: %s", ln, strings.TrimSpace(sc.Text())))
		}
	}
	return lines, true
}

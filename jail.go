package main

import (
	"errors"
	"path/filepath"
	"strings"
)

// jail resolves a root-relative path to an absolute path guaranteed to stay
// under root (PRD §4); all three file tools share this one resolver. A safe
// path is not empty, not absolute (incl. Windows drive paths), has no ".."
// component, and resolving symlinks cannot escape root.
func jail(root, p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	if filepath.IsAbs(p) || isDriveAbs(p) {
		return "", errors.New("absolute paths are not allowed: " + p)
	}
	cp := filepath.Clean(filepath.FromSlash(p))
	for _, comp := range strings.Split(cp, string(filepath.Separator)) {
		if comp == ".." {
			return "", errors.New("path escapes root: " + p)
		}
	}
	// Resolve the deepest existing ancestor so symlinked components cannot redirect
	// the final path outside root.
	full, cur, suffix := filepath.Join(root, cp), filepath.Join(root, cp), []string{}
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			full = filepath.Join(real, filepath.Join(suffix...))
			break
		}
		if cur == root {
			return "", errors.New("cannot resolve path: " + p)
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		if next := filepath.Dir(cur); next != cur {
			cur = next
		} else {
			return "", errors.New("cannot resolve path: " + p)
		}
	}
	rootReal, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	if !within(rootReal, full) {
		return "", errors.New("path escapes root: " + p)
	}
	return full, nil
}

// isDriveAbs reports whether p looks like a Windows drive-absolute path.
func isDriveAbs(p string) bool {
	if len(p) < 3 || p[1] != ':' || (p[2] != '\\' && p[2] != '/') {
		return false
	}
	c := p[0]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func within(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator))
}

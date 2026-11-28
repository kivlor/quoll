package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJail(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	rootReal := mustEvalSymlinks(t, root)

	if err := os.MkdirAll(filepath.Join(root, "sub", "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "f.txt"), filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "sub", "d"), filepath.Join(root, "dlink")); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"plain file", "f.txt", filepath.Join(rootReal, "f.txt"), false},
		{"interior dot dot cleaned", "sub/../f.txt", filepath.Join(rootReal, "f.txt"), false},
		{"subdir file", "sub/f.txt", filepath.Join(rootReal, "sub", "f.txt"), false},
		{"root itself", ".", rootReal, false},
		{"symlink inside root", "alias", filepath.Join(rootReal, "f.txt"), false},
		{"dir symlink inside root", "dlink/x.txt", filepath.Join(rootReal, "sub", "d", "x.txt"), false},
		{"nonexistent deep path", "newdir/deep/f.txt", filepath.Join(rootReal, "newdir", "deep", "f.txt"), false},
		{"empty path", "", "", true},
		{"dot dot escape", "../escape", "", true},
		{"deep dot dot escape", "sub/../../../x", "", true},
		{"absolute path", "/etc/passwd", "", true},
		{"windows drive path", `C:\Windows\x`, "", true},
		{"symlink escaping root", "escape", "", true},
		{"symlink escaping root via write", "escape/f.txt", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := jail(root, tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("jail(%q) = %q, want error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("jail(%q): %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("jail(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func mustEvalSymlinks(t *testing.T, p string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

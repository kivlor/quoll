package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func manifestFS(t *testing.T, files map[string]string) fstest.MapFS {
	t.Helper()
	fsys := fstest.MapFS{embeddedLibDir + "/.gitkeep": &fstest.MapFile{}}
	var lines string
	for _, name := range []string{"libggml.so", "libllama.so"} {
		sum := sha256.Sum256([]byte(files[name]))
		lines += hex.EncodeToString(sum[:]) + "  " + name + "\n"
		fsys[embeddedLibDir+"/"+name] = &fstest.MapFile{Data: []byte(files[name])}
	}
	fsys[embeddedLibDir+"/MANIFEST"] = &fstest.MapFile{Data: []byte(lines)}
	return fsys
}

func TestExtractLibDirRoundTrip(t *testing.T) {
	fsys := manifestFS(t, map[string]string{
		"libggml.so":  "ggml-bytes",
		"libllama.so": "llama-bytes",
	})
	dir, err := extractLibDir(fsys, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"libggml.so": "ggml-bytes", "libllama.so": "llama-bytes"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != want {
			t.Fatalf("%s = %q, want %q", name, data, want)
		}
	}

	// A second run reuses the existing cache dir without rewriting it.
	again, err := extractLibDir(fsys, filepath.Dir(filepath.Dir(dir)))
	if err != nil {
		t.Fatal(err)
	}
	if again != dir {
		t.Fatalf("second extraction = %q, want %q", again, dir)
	}
}

func TestExtractLibDirDigestMismatch(t *testing.T) {
	sum := sha256.Sum256([]byte("expected content"))
	fsys := fstest.MapFS{
		embeddedLibDir + "/libggml.so": &fstest.MapFile{Data: []byte("tampered")},
		embeddedLibDir + "/MANIFEST": &fstest.MapFile{Data: []byte(
			hex.EncodeToString(sum[:]) + "  libggml.so\n")},
	}
	if _, err := extractLibDir(fsys, t.TempDir()); err == nil {
		t.Fatal("expected digest mismatch error")
	} else if !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("err = %v, want digest mismatch in message", err)
	}
}

func TestExtractLibDirNotBundled(t *testing.T) {
	// A plain build carries only the committed placeholder: no manifest,
	// no bundled libs, no error.
	fsys := fstest.MapFS{embeddedLibDir + "/.gitkeep": &fstest.MapFile{}}
	dir, err := extractLibDir(fsys, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if dir != "" {
		t.Fatalf("dir = %q, want empty", dir)
	}
}

func TestExtractLibDirManifestListsMissingFile(t *testing.T) {
	sum := sha256.Sum256([]byte("missing"))
	fsys := fstest.MapFS{
		embeddedLibDir + "/MANIFEST": &fstest.MapFile{Data: []byte(
			hex.EncodeToString(sum[:]) + "  libggml.so\n")},
	}
	if _, err := extractLibDir(fsys, t.TempDir()); err == nil {
		t.Fatal("expected error for manifest entry without staged file")
	}
}

func TestEmbeddedLibAssetsRejectsBadEntries(t *testing.T) {
	for name, body := range map[string]string{
		"subdir name":     "aabb  nested/libggml.so\n",
		"manifest itself": "aabb  MANIFEST\n",
		"one field":       "aabb\n",
	} {
		fsys := fstest.MapFS{
			embeddedLibDir + "/MANIFEST": &fstest.MapFile{Data: []byte(body)},
		}
		if _, _, err := embeddedLibAssets(fsys); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
}

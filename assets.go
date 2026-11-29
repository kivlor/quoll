package main

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// embeddedLib carries the llama.cpp shared libraries staged at build time by
// make build-cpu / make build-cuda (scripts/stage-libs.sh). A clean checkout
// holds only a .gitkeep placeholder, so plain `make build` binaries have no
// bundled libraries and fall back to -lib / QUOLL_LIB / YZMA_LIB.
//
//go:embed all:embedded/lib
var embeddedLib embed.FS

const embeddedLibDir = "embedded/lib"

// embeddedLibAssets parses the staged MANIFEST into a name -> sha256 map.
// A missing or empty manifest means the binary carries no bundled libraries.
func embeddedLibAssets(fsys fs.FS) (files map[string]string, manifest []byte, err error) {
	raw, err := fs.ReadFile(fsys, embeddedLibDir+"/MANIFEST")
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("read manifest: %w", err)
	}
	files = make(map[string]string)
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 || filepath.Base(fields[1]) != fields[1] || fields[1] == "MANIFEST" {
			return nil, nil, fmt.Errorf("bad manifest entry %q", line)
		}
		files[fields[1]] = fields[0]
	}
	if len(files) == 0 {
		return nil, nil, nil
	}
	return files, raw, nil
}

// extractEmbeddedLib materializes the bundled libraries under the user cache
// dir and returns that directory, or "" when nothing is bundled. dlopen needs
// real files, so extraction is unavoidable; the cache dir name pins the
// manifest digest, so a binary restaged with different libraries never reuses
// a stale cache.
func extractEmbeddedLib() (string, error) {
	root, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate cache dir: %w", err)
	}
	return extractLibDir(embeddedLib, root)
}

func extractLibDir(fsys fs.FS, cacheRoot string) (string, error) {
	files, manifest, err := embeddedLibAssets(fsys)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", nil
	}
	sum := sha256.Sum256(manifest)
	dir := filepath.Join(cacheRoot, "quoll", "lib-"+hex.EncodeToString(sum[:6]))
	if completeLibDir(files, dir) {
		return dir, nil
	}
	tmp := dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return "", fmt.Errorf("clear staging dir: %w", err)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	// A failed or raced extraction never leaves partial files behind: the
	// staging dir is removed unless the rename below publishes it.
	defer func() { _ = os.RemoveAll(tmp) }()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := fs.ReadFile(fsys, embeddedLibDir+"/"+name)
		if err != nil {
			return "", fmt.Errorf("read bundled %s: %w", name, err)
		}
		digest := sha256.Sum256(data)
		if hex.EncodeToString(digest[:]) != files[name] {
			return "", fmt.Errorf("bundled %s: digest mismatch (staged files changed after staging?)", name)
		}
		if err := os.WriteFile(filepath.Join(tmp, name), data, 0o755); err != nil {
			return "", fmt.Errorf("extract bundled %s: %w", name, err)
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		// Another run completed the same dir concurrently; reuse it when
		// usable, otherwise report the real failure.
		_ = os.RemoveAll(tmp)
		if completeLibDir(files, dir) {
			return dir, nil
		}
		return "", fmt.Errorf("publish extracted libs: %w", err)
	}
	return dir, nil
}

// completeLibDir reports whether every manifest entry exists as a non-empty
// regular file. Directories only ever appear via an atomic rename of a
// fully verified staging dir, so this implies valid contents.
func completeLibDir(files map[string]string, dir string) bool {
	for name := range files {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false
		}
	}
	return true
}

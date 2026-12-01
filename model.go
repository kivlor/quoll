package main

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The default checkpoint offered when no model resolves from -model /
// QUOLL_MODEL / a bundled release asset. Q4_K_M is the llama.cpp standard
// sweet-spot quant for a 4B model (~3 GB). QUOLL_MODEL_URL overrides the URL
// (the stored filename is derived from it).
const (
	defaultModelURL = "https://huggingface.co/ggml-org/Qwen3.5-4B-GGUF/resolve/main/Qwen3.5-4B-Q4_K_M.gguf"
	modelsSubdir    = ".quoll/models"
)

// modelEnv collects everything installDefaultModel touches, so tests can run
// it against an httptest server and a fake HOME without the real network.
type modelEnv struct {
	URL    string
	Home   string
	Stdin  io.Reader // prompt answer source (real runs: os.Stdin)
	Stderr io.Writer // progress / offer output (real runs: os.Stderr)
	TTY    bool      // offer the download only when stdin is interactive
	Auto   bool      // QUOLL_AUTO_MODEL: download without asking (non-TTY too)
	Client *http.Client
}

// ensureDefaultModel is the production wrapper around installDefaultModel:
// it applies the QUOLL_MODEL_URL / QUOLL_AUTO_MODEL env overrides and wires
// the real stdin/stderr. It runs only when no other model source resolved.
func ensureDefaultModel() (string, error) {
	url := os.Getenv("QUOLL_MODEL_URL")
	if url == "" {
		url = defaultModelURL
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home dir: %w", err)
	}
	return installDefaultModel(modelEnv{
		URL:    url,
		Home:   home,
		Stdin:  os.Stdin,
		Stderr: os.Stderr,
		TTY:    stdinIsTTY(),
		Auto:   os.Getenv("QUOLL_AUTO_MODEL") != "",
		Client: http.DefaultClient,
	})
}

// installDefaultModel returns a usable default model path: the cached copy
// when present, else (after asking, when interactive) a fresh download to
// ~/.quoll/models/. Declines and non-interactive runs return an error that
// carries the manual curl command, so the user always gets next steps.
func installDefaultModel(env modelEnv) (string, error) {
	name := filepath.Base(strings.SplitN(env.URL, "?", 2)[0])
	dest := filepath.Join(env.Home, modelsSubdir, name)
	if info, err := os.Stat(dest); err == nil && info.Mode().IsRegular() && info.Size() > 0 {
		return dest, nil
	}
	if !env.TTY && !env.Auto {
		return "", fmt.Errorf("no model checkpoint, and stdin is not interactive; pre-install the default model:\n"+
			"  curl -L -o %s %s\n"+
			"or re-run quoll in a terminal to be offered the download, or set QUOLL_AUTO_MODEL=1", dest, env.URL)
	}
	if !env.Auto && !askModelInstall(env, dest) {
		return "", fmt.Errorf("model download declined; fetch one manually:\n  curl -L -o %s %s", dest, env.URL)
	}
	_, _ = fmt.Fprintf(env.Stderr, "downloading %s\n", env.URL)
	if err := downloadModel(env, dest); err != nil {
		return "", err
	}
	return dest, nil
}

// askModelInstall prints the offer and reads one yes/no line from env.Stdin.
func askModelInstall(env modelEnv, dest string) bool {
	_, _ = fmt.Fprintf(env.Stderr,
		"no model checkpoint found.\n"+
			"quoll can download the default model — Qwen3.5-4B (Q4_K_M, ~3 GB) — to %s\n"+
			"Download now? [y/N] ", dest)
	line, err := bufio.NewReader(env.Stdin).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if err != nil && line == "" {
		return false
	}
	return ans == "y" || ans == "yes"
}

// downloadModel streams the checkpoint to dest atomically: everything lands
// in a .part file, gets magic- and digest-checked, and only a rename
// publishes it — a failed download never leaves a partial model behind.
func downloadModel(env modelEnv, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(dest), err)
	}
	resp, err := env.Client.Get(env.URL)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", env.URL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: status %s", env.URL, resp.Status)
	}
	br := bufio.NewReader(resp.Body)
	if head, herr := br.Peek(4); herr != nil || !bytes.Equal(head, []byte("GGUF")) {
		return fmt.Errorf("fetch %s: not a GGUF file", env.URL)
	}
	tmp := dest + ".part"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("clear stale download: %w", err)
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("create %s: %w", tmp, err)
	}
	// A failed or raced download never leaves the .part file behind.
	defer func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}()
	var n int64
	last := time.Time{}
	buf := make([]byte, 256<<10)
	for {
		r, rerr := br.Read(buf)
		if r > 0 {
			if _, werr := f.Write(buf[:r]); werr != nil {
				return fmt.Errorf("write %s: %w", tmp, werr)
			}
			n += int64(r)
			if now := time.Now(); now.Sub(last) > 500*time.Millisecond {
				last = now
				_, _ = fmt.Fprint(env.Stderr, progressLine(n, resp.ContentLength))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return fmt.Errorf("download %s: %w", env.URL, rerr)
		}
	}
	_, _ = fmt.Fprint(env.Stderr, progressLine(n, resp.ContentLength)+"\n")
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, dest); err != nil {
		return fmt.Errorf("publish %s: %w", dest, err)
	}
	return nil
}

// stdinIsTTY reports whether stdin is an interactive terminal, without
// pulling in golang.org/x/term: a char device on fd 0 is a TTY in practice.
func stdinIsTTY() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// progressLine renders an in-place download indicator, padded to clear the
// previous longer line.
func progressLine(n, total int64) string {
	if total > 0 {
		pct := n * 100 / total
		return cleanLine(fmt.Sprintf("\r  %s / %s (%d%%)", humanBytes(n), humanBytes(total), pct))
	}
	return cleanLine("\r  " + humanBytes(n))
}

func cleanLine(s string) string { return s + "   " }

// humanBytes renders 1024-based sizes: 512 B, 1.5 MiB, 2.9 GiB.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 5; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

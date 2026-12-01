package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGGUF is a small stand-in checkpoint: valid magic, some payload.
var fakeGGUF = "GGUF\x03\x00\x00\x00" + strings.Repeat("weights", 1000)

// serveModel starts an httptest server serving a fake GGUF at a path derived
// from env.URL's basename, and returns the env to pass to installDefaultModel.
func serveModel(t *testing.T, env *modelEnv) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, fakeGGUF)
	}))
	t.Cleanup(srv.Close)
	env.URL = srv.URL + "/Qwen3.5-4B-Q4_K_M.gguf"
	env.Client = srv.Client()
	return srv
}

func modelEnvFor(home string) modelEnv {
	return modelEnv{
		Home:   home,
		Stdin:  strings.NewReader("y\n"),
		Stderr: io.Discard,
		TTY:    true,
	}
}

func TestInstallDefaultModelDownloadsOnYes(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	serveModel(t, &env)

	path, err := installDefaultModel(env)
	if err != nil {
		t.Fatalf("installDefaultModel: %v", err)
	}
	if want := filepath.Join(env.Home, modelsSubdir, "Qwen3.5-4B-Q4_K_M.gguf"); path != want {
		t.Errorf("path = %q, want %q", path, want)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read downloaded model: %v", err)
	}
	if string(data) != fakeGGUF {
		t.Errorf("downloaded content mismatch (len %d)", len(data))
	}
	if _, err := os.Stat(path + ".part"); !os.IsNotExist(err) {
		t.Errorf(".part left behind: %v", err)
	}
}

func TestInstallDefaultModelDecline(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	env.Stdin = strings.NewReader("n\n")
	srv := serveModel(t, &env)
	srv.Close() // no request may happen

	_, err := installDefaultModel(env)
	if err == nil || !strings.Contains(err.Error(), "curl -L -o ") {
		t.Fatalf("err = %v, want decline message with curl command", err)
	}
}

func TestInstallDefaultModelNonTTYNeedsAuto(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	env.TTY = false
	srv := serveModel(t, &env)
	srv.Close()

	_, err := installDefaultModel(env)
	if err == nil || !strings.Contains(err.Error(), "QUOLL_AUTO_MODEL=1") {
		t.Fatalf("err = %v, want non-interactive message mentioning QUOLL_AUTO_MODEL", err)
	}
}

func TestInstallDefaultModelAutoDownloads(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	env.TTY, env.Auto = false, true
	serveModel(t, &env)

	path, err := installDefaultModel(env)
	if err != nil {
		t.Fatalf("installDefaultModel: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("downloaded model missing: %v", err)
	}
}

func TestInstallDefaultModelUsesCache(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	cached := filepath.Join(env.Home, modelsSubdir, "Qwen3.5-4B-Q4_K_M.gguf")
	if err := os.MkdirAll(filepath.Dir(cached), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cached, []byte("GGUF-cached"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := serveModel(t, &env)
	srv.Close() // cache hit: no request may happen

	path, err := installDefaultModel(env)
	if err != nil {
		t.Fatalf("installDefaultModel: %v", err)
	}
	if path != cached {
		t.Errorf("path = %q, want cached %q", path, cached)
	}
	data, _ := os.ReadFile(path)
	if string(data) != "GGUF-cached" {
		t.Errorf("cached model was overwritten")
	}
}

func TestInstallDefaultModelBadMagic(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "not-a-gguf-at-all")
	}))
	t.Cleanup(srv.Close)
	env.URL = srv.URL + "/Qwen3.5-4B-Q4_K_M.gguf"
	env.Client = srv.Client()

	_, err := installDefaultModel(env)
	if err == nil || !strings.Contains(err.Error(), "not a GGUF file") {
		t.Fatalf("err = %v, want magic-check failure", err)
	}
	dest := filepath.Join(env.Home, modelsSubdir, "Qwen3.5-4B-Q4_K_M.gguf")
	if _, serr := os.Stat(dest); !os.IsNotExist(serr) {
		t.Errorf("bad download was published: %v", serr)
	}
	if _, serr := os.Stat(dest + ".part"); !os.IsNotExist(serr) {
		t.Errorf(".part left behind: %v", serr)
	}
}

func TestInstallDefaultModelHTTPError(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	env.URL = srv.URL + "/Qwen3.5-4B-Q4_K_M.gguf"
	env.Client = srv.Client()

	_, err := installDefaultModel(env)
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("err = %v, want status failure", err)
	}
}

func TestInstallDefaultModelProgress(t *testing.T) {
	env := modelEnvFor(t.TempDir())
	env.Stderr = &strings.Builder{}
	serveModel(t, &env)

	if _, err := installDefaultModel(env); err != nil {
		t.Fatalf("installDefaultModel: %v", err)
	}
	out := env.Stderr.(*strings.Builder).String()
	if !strings.Contains(out, "downloading") || !strings.HasSuffix(strings.TrimSpace(out), "B") {
		t.Errorf("progress output missing or malformed: %q", out)
	}
}

func TestHumanBytes(t *testing.T) {
	cases := []struct {
		n    int64
		want string
	}{
		{512, "512 B"},
		{2 << 20, "2.0 MiB"},
		{3_234_351_434, "3.0 GiB"},
	}
	for _, c := range cases {
		if got := humanBytes(c.n); got != c.want {
			t.Errorf("humanBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

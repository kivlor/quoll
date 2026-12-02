package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// daemon_test covers the warm-model daemon (PLAN §Tests) with fakeGen-style
// scripted generators: no native libs, no GGUF, no real spawn. The SIGTERM
// test re-executes this binary as a fake daemon child via QUOLL_TEST_SOCK.

// fakeDaemonGen adapts a function to the daemonGen seam.
type fakeDaemonGen struct {
	fn      func(ctx context.Context, rc requestConfig, msgs []message) (string, string, error)
	summary string
}

func (g *fakeDaemonGen) Generate(ctx context.Context, rc requestConfig, msgs []message) (string, string, error) {
	return g.fn(ctx, rc, msgs)
}
func (g *fakeDaemonGen) Summary() string {
	if g.summary != "" {
		return g.summary
	}
	return "fake"
}
func (g *fakeDaemonGen) Close() {}

func staticGen(reasoning, text string) daemonGen {
	return &fakeDaemonGen{fn: func(context.Context, requestConfig, []message) (string, string, error) {
		return reasoning, text, nil
	}}
}

// TestMain routes two re-exec modes: the SIGTERM-test child (env-gated) and
// an integration-test child invoked as `quoll -serve ...`, which must run the
// real CLI rather than the test runner.
func TestMain(m *testing.M) {
	if os.Getenv("QUOLL_TEST_DAEMON_CHILD") != "" {
		os.Exit(daemonChildMain())
	}
	for _, a := range os.Args {
		if a == "-serve" {
			os.Exit(run(os.Args[1:]))
		}
	}
	os.Exit(m.Run())
}

// daemonChildMain is the fake daemon the SIGTERM test spawns: serve a static
// generator on the socket/pid paths passed via env until killed or idle.
func daemonChildMain() int {
	sock := os.Getenv("QUOLL_TEST_SOCK")
	pid := os.Getenv("QUOLL_TEST_PID")
	idle := time.Hour
	if v := os.Getenv("QUOLL_TEST_IDLE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			idle = d
		}
	}
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	if err := serveWith(lc, sock, pid, idle, staticGen("", "ok")); err != nil {
		fmt.Fprintf(os.Stderr, "child serve: %v\n", err)
		return 1
	}
	return 0
}

// startTestDaemon serves gen on sock in-process and returns a channel that
// yields serveWith's return value (nil after a clean shutdown).
func startTestDaemon(t *testing.T, sock, pidPath string, idle time.Duration, gen daemonGen) <-chan error {
	t.Helper()
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveWith(loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}, sock, pidPath, idle, gen)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			t.Fatalf("daemon exited before serving: %v", err)
		default:
		}
		if _, err := os.Stat(sock); err == nil {
			return errCh
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", sock)
	return nil
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", path)
}

// shortTmpDir returns a temp dir under /tmp: t.TempDir() on macOS lives
// under a long /var/folders/... path that pushes a socket path past the
// 104-byte sun_path limit, and bind then fails with only "invalid argument".
func shortTmpDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "quoll-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// testPaths isolates daemon paths in a fake home.
func testPaths(t *testing.T, lc loadConfig) (sock, lock, log, pid string) {
	t.Helper()
	t.Setenv("HOME", shortTmpDir(t))
	s, l, lg, p, err := daemonPaths(lc)
	if err != nil {
		t.Fatal(err)
	}
	return s, l, lg, p
}

func testOpts() daemonOpts {
	return daemonOpts{Idle: time.Minute, ReadyTimeout: 5 * time.Second, Stderr: io.Discard}
}

func TestFrameRoundTrip(t *testing.T) {
	tools := []toolDef{{Type: "function", Function: toolDefFn{Name: "find", Parameters: json.RawMessage(`{}`)}}}
	in := rpcFrame{
		Kind: frameGenerate, ID: 3,
		Msgs:      []message{{Role: "user", Content: "hi"}},
		Thinking:  false, // must survive the wire even though it is the zero value
		MaxTokens: 512, Seed: 7, Tools: tools,
	}
	var buf bytes.Buffer
	if err := writeFrame(&buf, in); err != nil {
		t.Fatal(err)
	}
	out, err := readFrame(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if out.Kind != frameGenerate || out.ID != 3 || out.Thinking != false ||
		out.MaxTokens != 512 || out.Seed != 7 || len(out.Tools) != 1 ||
		len(out.Msgs) != 1 || out.Msgs[0].Content != "hi" {
		t.Fatalf("round trip changed the frame: %+v", out)
	}
	// a truncated frame errors instead of blocking
	if _, err := readFrame(bytes.NewReader(buf.Bytes()[:2])); err == nil {
		t.Fatal("truncated header should error")
	}
}

func TestDaemonDigest(t *testing.T) {
	base := loadConfig{LibDir: "/lib", ModelPath: "/models/a.gguf", GPU: true}
	same := base // NCtx zero normalizes to engineNCtx on both sides
	same.NCtx = engineNCtx
	if daemonDigest(base) != daemonDigest(same) {
		t.Fatal("NCtx 0 and engineNCtx must hash identically")
	}
	for _, diff := range []loadConfig{
		{LibDir: "/lib2", ModelPath: "/models/a.gguf", GPU: true},
		{LibDir: "/lib", ModelPath: "/models/b.gguf", GPU: true},
		{LibDir: "/lib", ModelPath: "/models/a.gguf", GPU: false},
	} {
		if daemonDigest(base) == daemonDigest(diff) {
			t.Fatalf("configs %+v and %+v must get distinct daemons", base, diff)
		}
	}
	// distinct digests ⇒ distinct socket paths (two daemons coexist)
	t.Setenv("HOME", t.TempDir())
	s1, _, _, _, err := daemonPaths(base)
	if err != nil {
		t.Fatal(err)
	}
	s2, _, _, _, err := daemonPaths(loadConfig{LibDir: "/lib", ModelPath: "/models/a.gguf", GPU: false})
	if err != nil {
		t.Fatal(err)
	}
	if s1 == s2 {
		t.Fatalf("socket paths collide: %s", s1)
	}
}

func TestRemoteGenerate(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	var mu sync.Mutex
	var seen []requestConfig
	gen := &fakeDaemonGen{fn: func(_ context.Context, rc requestConfig, msgs []message) (string, string, error) {
		mu.Lock()
		seen = append(seen, rc)
		mu.Unlock()
		if len(msgs) != 1 || msgs[0].Content != "hi" {
			return "", "", fmt.Errorf("unexpected msgs: %+v", msgs)
		}
		return "thinking", "answer", nil
	}}
	startTestDaemon(t, sock, pid, time.Minute, gen)

	eng, hello, err := dialRemote(sock, lc)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if hello.Version != version || hello.Digest != daemonDigest(lc) {
		t.Fatalf("bad handshake: %+v", hello)
	}
	eng.rc = requestConfig{Thinking: true, MaxTokens: 64, Seed: 9, Tools: toolSchemas}
	reasoning, text, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if reasoning != "thinking" || text != "answer" {
		t.Fatalf("generate = %q, %q", reasoning, text)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 {
		t.Fatalf("daemon ran %d requests", len(seen))
	}
	rc := seen[0]
	if !rc.Thinking || rc.MaxTokens != 64 || rc.Seed != 9 || len(rc.Tools) != len(toolSchemas) {
		t.Fatalf("request config did not survive the wire: %+v", rc)
	}
}

func TestRemoteCancelPropagates(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	started := make(chan struct{}, 1)
	gen := &fakeDaemonGen{fn: func(ctx context.Context, _ requestConfig, _ []message) (string, string, error) {
		started <- struct{}{}
		<-ctx.Done() // block until the client cancels
		return "", "", ctx.Err()
	}}
	startTestDaemon(t, sock, pid, time.Minute, gen)

	eng, _, err := dialRemote(sock, lc)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.rc = requestConfig{MaxTokens: 16}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	_, _, err = eng.Generate(ctx, []message{{Role: "user", Content: "hi"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
	if eng.dead {
		t.Fatal("a drained cancel should not poison the connection")
	}
}

func TestDaemonGeneratesSerialize(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	var active, peak atomic.Int32
	gen := &fakeDaemonGen{fn: func(context.Context, requestConfig, []message) (string, string, error) {
		if n := active.Add(1); int(n) > int(peak.Load()) {
			peak.Store(n)
		}
		time.Sleep(50 * time.Millisecond)
		active.Add(-1)
		return "", "ok", nil
	}}
	startTestDaemon(t, sock, pid, time.Minute, gen)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			eng, _, err := dialRemote(sock, lc)
			if err != nil {
				errs <- err
				return
			}
			defer eng.Close()
			eng.rc = requestConfig{MaxTokens: 16}
			if _, _, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if peak.Load() > 1 {
		t.Fatalf("generations interleaved: peak concurrency %d", peak.Load())
	}
}

func TestDaemonIdleTimeout(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	errCh := startTestDaemon(t, sock, pid, 100*time.Millisecond, staticGen("", "ok"))

	// One request bumps the deadline; after it, the daemon must exit and
	// unlink both socket and pid file.
	eng, _, err := dialRemote(sock, lc)
	if err != nil {
		t.Fatal(err)
	}
	eng.rc = requestConfig{MaxTokens: 16}
	if _, _, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatal(err)
	}
	eng.Close()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("idle shutdown: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not exit after the idle timeout")
	}
	for _, path := range []string{sock, pid} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after idle exit", path)
		}
	}
}

func TestDaemonSigtermUnlinksAndExits(t *testing.T) {
	dir := shortTmpDir(t) // keep the socket path under macOS's 104-byte limit
	sock, pid := filepath.Join(dir, "d.sock"), filepath.Join(dir, "d.pid")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(),
		"QUOLL_TEST_DAEMON_CHILD=1", "QUOLL_TEST_SOCK="+sock, "QUOLL_TEST_PID="+pid)
	var log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitForFile(t, sock)
	waitForFile(t, pid)

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("daemon child exit: %v (log: %s)", err, log.String())
	}
	for _, path := range []string{sock, pid} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after SIGTERM", path)
		}
	}
}

// rawHelloServer listens, answers the first connection with a bogus hello,
// then closes the listener: any later dial is refused. Deterministic for the
// mismatch test — the client's re-dial under the lock cannot hit this server.
func rawHelloServer(t *testing.T, sock string, bad rpcFrame) {
	t.Helper()
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = ln.Close() // refuse every later dial first
		_ = writeFrame(conn, bad)
		_ = conn.Close()
	}()
}

func TestConnectOrSpawnMismatchKillsAndRespawns(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	// A stale daemon answers with the wrong version and records a foreign pid.
	rawHelloServer(t, sock, rpcFrame{Kind: frameHello, Version: "0.0.0-stale", Digest: daemonDigest(lc)})
	if err := os.WriteFile(pid, []byte("999999\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	killed := make(chan int, 1)
	origKill := killDaemonFn
	killDaemonFn = func(p int) error { killed <- p; return nil }
	t.Cleanup(func() { killDaemonFn = origKill })

	origExec := execDaemonFn
	execDaemonFn = func(lc loadConfig, idle time.Duration) error {
		// the "respawn": a real in-process daemon takes over the socket
		go func() { _ = serveWith(lc, sock, pid, idle, staticGen("", "fresh")) }()
		return nil
	}
	t.Cleanup(func() { execDaemonFn = origExec })

	eng, err := connectOrSpawn(lc, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	re := eng.(*remoteEngine)
	re.rc = requestConfig{MaxTokens: 16}
	if _, text, err := re.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil || text != "fresh" {
		t.Fatalf("respawned daemon: text=%q err=%v", text, err)
	}
	select {
	case p := <-killed:
		if p != 999999 {
			t.Fatalf("killed pid %d, want the stale daemon's 999999", p)
		}
	default:
		t.Fatal("stale daemon was not killed")
	}
}

func TestConnectOrSpawnStaleSocket(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	// A crashed daemon left a socket file behind: dial fails, the spawn path
	// must clean it up and start a fresh daemon on the same path.
	if err := os.WriteFile(sock, []byte("dead"), 0o600); err != nil {
		t.Fatal(err)
	}
	origExec := execDaemonFn
	execDaemonFn = func(lc loadConfig, idle time.Duration) error {
		go func() { _ = serveWith(lc, sock, pid, idle, staticGen("", "ok")) }()
		return nil
	}
	t.Cleanup(func() { execDaemonFn = origExec })

	eng, err := connectOrSpawn(lc, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	re := eng.(*remoteEngine)
	re.rc = requestConfig{MaxTokens: 16}
	if _, _, err := re.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil {
		t.Fatalf("generate on respawned daemon: %v", err)
	}
}

func TestConnectOrSpawnWarm(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)
	startTestDaemon(t, sock, pid, time.Minute, staticGen("", "warm"))

	origExec := execDaemonFn
	execDaemonFn = func(loadConfig, time.Duration) error {
		t.Fatal("a warm daemon must not be respawned")
		return nil
	}
	t.Cleanup(func() { execDaemonFn = origExec })

	eng, err := connectOrSpawn(lc, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	re := eng.(*remoteEngine)
	re.rc = requestConfig{MaxTokens: 16}
	if _, text, err := re.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil || text != "warm" {
		t.Fatalf("warm daemon: text=%q err=%v", text, err)
	}
}

func TestResolveEngineWarmDaemonBindsRequestConfig(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	sock, _, _, pid := testPaths(t, lc)

	// The daemon records the requestConfig it was handed per frame.
	gotCh := make(chan requestConfig, 4)
	gen := &fakeDaemonGen{fn: func(_ context.Context, rc requestConfig, _ []message) (string, string, error) {
		gotCh <- rc
		return "", "warm", nil
	}}
	startTestDaemon(t, sock, pid, time.Minute, gen)

	origExec := execDaemonFn
	execDaemonFn = func(loadConfig, time.Duration) error {
		t.Fatal("a warm daemon must not be respawned")
		return nil
	}
	t.Cleanup(func() { execDaemonFn = origExec })

	want := requestConfig{
		Thinking: true, MaxTokens: 4096, Seed: 7,
		Tools: []toolDef{{Type: "function", Function: toolDefFn{Name: "find"}}},
	}
	eng, err := resolveEngine(lc, want, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, text, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil || text != "warm" {
		t.Fatalf("warm daemon: text=%q err=%v", text, err)
	}
	select {
	case got := <-gotCh:
		if !got.Thinking || got.MaxTokens != want.MaxTokens || got.Seed != want.Seed ||
			len(got.Tools) != 1 || got.Tools[0].Function.Name != "find" {
			t.Fatalf("daemon got %+v, want the run's request config %+v", got, want)
		}
	default:
		t.Fatal("daemon received no request config")
	}
}

func TestResolveEngineSpawnFailureFallsBack(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	testPaths(t, lc) // fake home: no daemon answers, spawn "fails"

	origExec := execDaemonFn
	execDaemonFn = func(loadConfig, time.Duration) error { return errors.New("boom") }
	t.Cleanup(func() { execDaemonFn = origExec })

	origLocal := newLocalEngineFn
	newLocalEngineFn = func(loadConfig) (daemonGen, error) { return staticGen("why", "local"), nil }
	t.Cleanup(func() { newLocalEngineFn = origLocal })

	eng, err := resolveEngine(lc, requestConfig{Thinking: true, MaxTokens: 32}, testOpts())
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	reasoning, text, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if reasoning != "why" || text != "local" {
		t.Fatalf("in-process fallback: %q, %q", reasoning, text)
	}
}

func TestResolveEngineNoDaemonFlag(t *testing.T) {
	lc := loadConfig{LibDir: "test-lib", ModelPath: "test.gguf"}
	testPaths(t, lc)

	origExec := execDaemonFn
	execDaemonFn = func(loadConfig, time.Duration) error {
		t.Fatal("-no-daemon must not touch the daemon at all")
		return nil
	}
	t.Cleanup(func() { execDaemonFn = origExec })
	origLocal := newLocalEngineFn
	newLocalEngineFn = func(loadConfig) (daemonGen, error) { return staticGen("", "local"), nil }
	t.Cleanup(func() { newLocalEngineFn = origLocal })

	opts := testOpts()
	opts.Disabled = true
	eng, err := resolveEngine(lc, requestConfig{}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, text, err := eng.Generate(context.Background(), []message{{Role: "user", Content: "hi"}}); err != nil || text != "local" {
		t.Fatalf("no-daemon run: text=%q err=%v", text, err)
	}
}

// TestDaemonIntegrationRealEngine drives the full production path with a real
// checkpoint: two sequential run() calls, the first spawning a real daemon
// child (this binary, re-exec'd as `quoll -serve`), the second reusing its
// socket. Skipped without native assets, like the engine smoke tests.
func TestDaemonIntegrationRealEngine(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	lib := os.Getenv("QUOLL_TEST_LIB")
	model := os.Getenv("QUOLL_TEST_MODEL")
	if lib == "" || model == "" {
		t.Skip("set QUOLL_TEST_LIB and QUOLL_TEST_MODEL to run the real daemon integration test")
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("QUOLL_DAEMON_IDLE", "5s") // the spawned daemon exits soon after the test

	oldStdout := os.Stdout
	devNull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	os.Stdout = devNull
	defer func() { os.Stdout = oldStdout }()

	argv := []string{"-lib", lib, "-model", model, "-root", root}
	for i, prompt := range []string{"Reply with the single word OK.", "Now reply with DONE."} {
		if code := run(append(append([]string(nil), argv...), prompt)); code != 0 {
			os.Stdout = oldStdout
			t.Fatalf("run %d exit = %d", i+1, code)
		}
	}

	// Exactly one daemon served both runs: one listen line in the log.
	matches, _ := filepath.Glob(filepath.Join(home, ".quoll", "daemon-*.log"))
	if len(matches) != 1 {
		os.Stdout = oldStdout
		t.Fatalf("daemon logs = %v", matches)
	}
	logBytes, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(logBytes), "listening"); n != 1 {
		t.Fatalf("daemon spawned %d times, want 1 (no socket reuse):\n%s", n, logBytes)
	}
}

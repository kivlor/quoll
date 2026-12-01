package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Client-side daemon lifecycle (PLAN §Lifecycle): dial the warm daemon, and
// on a miss spawn it exactly once under a flock, clean up anything a crashed
// predecessor left behind, and poll until the handshake answers.

// daemonOpts is the client's view of the daemon settings, resolved from
// flags and env by main.
type daemonOpts struct {
	Disabled     bool          // -no-daemon / QUOLL_DAEMON=0: never touch the socket
	Idle         time.Duration // idle timeout the spawned daemon should use
	ReadyTimeout time.Duration // how long to wait for a fresh daemon's handshake
	Stderr       io.Writer     // engine: line destination (os.Stderr in production)
}

// daemonDigest is the socket identity: same lib+model+gpu+nCtx ⇒ same daemon,
// so four parallel quolls share one process for free, while a different
// -model or -gpu gets its own instead of a mismatch error.
func daemonDigest(lc loadConfig) string {
	if lc.NCtx <= 0 {
		lc.NCtx = engineNCtx
	}
	h := sha256.New()
	// hash.Hash never errors, but say so explicitly for errcheck
	_, _ = fmt.Fprintf(h, "%s\x00%s\x00gpu=%t\x00nctx=%d\x00", lc.LibDir, lc.ModelPath, lc.GPU, lc.NCtx)
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// quollHome is ~/.quoll, mode 0700: same-user only.
func quollHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locate home dir: %w", err)
	}
	dir := filepath.Join(home, ".quoll")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}
	_ = os.Chmod(dir, 0o700) // tighten pre-existing dirs; best effort
	return dir, nil
}

func daemonPaths(lc loadConfig) (sock, lock, log, pid string, err error) {
	dir, err := quollHome()
	if err != nil {
		return "", "", "", "", err
	}
	d := daemonDigest(lc)
	base := filepath.Join(dir, "daemon-"+d)
	return base + ".sock", base + ".lock", base + ".log", base + ".pid", nil
}

// execDaemonFn is the spawn seam: production re-execs the quoll binary in
// daemon mode; tests substitute an in-process fake server.
var execDaemonFn = execDaemon

// killDaemonFn is the stale-kill seam (SIGTERM the pid from the pid file).
var killDaemonFn = killDaemon

// execDaemon starts a detached `quoll -serve` for this load config: its own
// session (setsid), stdio appended to the daemon log, idle timeout passed
// via env. The socket path is derived inside the child from the same digest.
func execDaemon(lc loadConfig, idle time.Duration) error {
	if idle <= 0 {
		idle = defaultDaemonIdle
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	_, _, logPath, _, err := daemonPaths(lc)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", logPath, err)
	}
	defer func() { _ = log.Close() }()
	devnull, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", os.DevNull, err)
	}
	defer func() { _ = devnull.Close() }()
	args := []string{"-serve", "-lib", lc.LibDir, "-model", lc.ModelPath}
	if !lc.GPU {
		args = append(args, "-gpu=false")
	}
	cmd := exec.Command(exe, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devnull, log, log
	cmd.Env = append(os.Environ(), "QUOLL_DAEMON_IDLE="+idle.String())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // detached: outlives the client
	if err := cmd.Start(); err != nil {
		return err
	}
	// Reap the child so it never lingers as a zombie; the daemon exits on
	// its own via the idle timeout or a signal.
	go func() { _ = cmd.Wait() }()
	return nil
}

func killDaemon(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }

// killStaleDaemon SIGTERMs the daemon recorded in the pid file; it unlinks
// its socket and pid file on the way out. Best effort: a missing or already
// dead pid is not an error — the spawn path cleans the socket anyway.
func killStaleDaemon(pidPath string) {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return
	}
	_ = killDaemonFn(pid)
}

// connectOrSpawn returns a working remoteEngine: dial the warm daemon, and
// on a miss take the flock, re-check (two quolls starting simultaneously),
// clean up any stale socket, spawn detached, and poll for readiness.
func connectOrSpawn(lc loadConfig, opts daemonOpts) (modelEngine, error) {
	sock, lockPath, logPath, pidPath, err := daemonPaths(lc)
	if err != nil {
		return nil, err
	}
	if opts.ReadyTimeout <= 0 {
		opts.ReadyTimeout = 30 * time.Second // a 3 GB model load takes a while
	}
	if opts.Stderr == nil {
		opts.Stderr = os.Stderr
	}
	// Generation runs in the daemon: per-turn timings (QUOLL_TIMING=1) land in
	// its log, so tell the user where to look instead of printing nothing. The
	// engine line rides the same gating as the in-process engine's.
	announce := func(hello rpcFrame) {
		if os.Getenv("QUOLL_VERBOSE") != "" {
			_, _ = fmt.Fprintf(opts.Stderr, "engine: %s\n", hello.Engine)
		}
		if os.Getenv("QUOLL_TIMING") != "" {
			_, _ = fmt.Fprintf(opts.Stderr, "gen: per-turn timings are appended to %s\n", logPath)
		}
	}

	// Fast path: a warm daemon is already listening.
	if eng, hello, derr := dialRemote(sock, lc); derr == nil {
		announce(hello)
		return eng, nil
	} else if isHelloMismatch(derr) {
		// Version/digest mismatch: retire the stale daemon (it unlinks its
		// socket), then respawn under the lock below.
		killStaleDaemon(pidPath)
	}

	// Slow path under the flock: exactly one client spawns or cleans up.
	lk, err := acquireDaemonLock(lockPath)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", lockPath, err)
	}
	defer lk.release()

	if eng, hello, derr := dialRemote(sock, lc); derr == nil {
		// someone else spawned it while we waited on the lock
		announce(hello)
		return eng, nil
	} else if isHelloMismatch(derr) {
		return nil, derr // still the old daemon: fall back to in-process
	}
	// Nothing answers: a crashed daemon may have left its socket behind.
	_ = os.Remove(sock)

	if err := execDaemonFn(lc, opts.Idle); err != nil {
		return nil, fmt.Errorf("spawn daemon: %w", err)
	}
	deadline := time.Now().Add(opts.ReadyTimeout)
	for {
		eng, hello, derr := dialRemote(sock, lc)
		if derr == nil {
			announce(hello)
			return eng, nil
		}
		if isHelloMismatch(derr) || time.Now().After(deadline) {
			return nil, fmt.Errorf("daemon did not become ready within %s", opts.ReadyTimeout)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

type daemonLock struct{ f *os.File }

func acquireDaemonLock(path string) (*daemonLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &daemonLock{f: f}, nil
}

func (l *daemonLock) release() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

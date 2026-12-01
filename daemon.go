package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// The warm-model daemon (PLAN §Lifecycle): loads the engine once, serves
// Generate over its Unix domain socket, and exits after the idle timeout or
// SIGTERM/SIGINT — unlinking the socket and pid file on every exit path so a
// crashed daemon never poisons the next client's spawn.
//
// It is a stateless text-in/text-out service: no filesystem root, no tool
// execution, no transcript. Those stay entirely in the client.

const defaultDaemonIdle = 10 * time.Minute

// daemonGen is what the daemon serves: per-request generation over one loaded
// model. *engine implements it; tests substitute a scripted fake.
type daemonGen interface {
	Generate(ctx context.Context, rc requestConfig, msgs []message) (reasoning, text string, err error)
	Summary() string
	Close()
}

// serveDaemon is the `quoll -serve` entry point: resolve the socket from the
// load config, load the real engine, serve until idle or signal.
func serveDaemon(lc loadConfig, idle time.Duration) error {
	if idle <= 0 {
		idle = defaultDaemonIdle
	}
	sock, _, _, pidPath, err := daemonPaths(lc)
	if err != nil {
		return err
	}
	e, err := newEngine(lc)
	if err != nil {
		return err
	}
	defer e.Close()
	return serveWith(lc, sock, pidPath, idle, e)
}

type daemonServer struct {
	lc       loadConfig
	sock     string
	pidPath  string
	idle     time.Duration
	gen      daemonGen
	ln       net.Listener
	genMu    sync.Mutex // one llama context: generate calls serialize (PLAN §Concurrency, phase 1)
	baseCtx  context.Context
	baseCxl  context.CancelFunc
	mu       sync.Mutex
	stopping bool
	lastAct  time.Time
	idleT    *time.Timer
	done     chan struct{}
	once     sync.Once
}

// serveWith is the testable daemon core: it serves gen on sock and returns
// once the server has shut down (idle expiry or signal).
func serveWith(lc loadConfig, sock, pidPath string, idle time.Duration, gen daemonGen) error {
	if idle <= 0 {
		idle = defaultDaemonIdle
	}
	d := &daemonServer{
		lc: lc, sock: sock, pidPath: pidPath, idle: idle, gen: gen,
		done: make(chan struct{}),
	}
	d.baseCtx, d.baseCxl = context.WithCancel(context.Background())

	// A crashed predecessor may have left its socket file behind.
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("listen %s: %w", sock, err)
	}
	d.ln = ln
	writePidFile(pidPath, os.Getpid())
	fmt.Fprintf(os.Stderr, "quoll daemon %s listening on %s (engine: %s, idle %s)\n",
		version, sock, gen.Summary(), idle)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		stop() // restore default signal behavior: a second SIGTERM kills hard
		fmt.Fprintln(os.Stderr, "quoll daemon: signal received, shutting down")
		d.shutdown()
	}()

	d.armIdle()
	go d.accept()
	<-d.done
	return nil
}

func (d *daemonServer) accept() {
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			select {
			case <-d.done: // shutdown closed the listener: normal exit
			default:
				fmt.Fprintf(os.Stderr, "quoll daemon: accept: %v\n", err)
				d.shutdown()
			}
			return
		}
		go d.handleConn(conn)
	}
}

// handleConn frames one client connection. The read loop never blocks on
// generation: a generate frame spawns a handler so a later cancel frame on
// the same connection still gets read while the request is in flight.
func (d *daemonServer) handleConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	c := &connHandler{d: d, conn: conn}
	hello := rpcFrame{Kind: frameHello, Version: version, Digest: daemonDigest(d.lc), Engine: d.gen.Summary()}
	if err := c.writeFrame(hello); err != nil {
		return
	}
	for {
		f, err := readFrame(conn)
		if err != nil {
			c.cancelAll() // client is gone: stop anything it started
			return
		}
		switch f.Kind {
		case frameGenerate:
			go c.generate(f)
		case frameCancel:
			c.cancelReq(f.ID)
		default: // protocol violation: drop the connection
			c.cancelAll()
			return
		}
	}
}

type connHandler struct {
	d    *daemonServer
	conn net.Conn
	mu   sync.Mutex // conn writes, serialized across result goroutines
	ifmu sync.Mutex
	infl map[uint64]context.CancelFunc
}

func (c *connHandler) writeFrame(f rpcFrame) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return writeFrame(c.conn, f)
}

func (c *connHandler) register(id uint64, cxl context.CancelFunc) {
	c.ifmu.Lock()
	defer c.ifmu.Unlock()
	if c.infl == nil {
		c.infl = map[uint64]context.CancelFunc{}
	}
	c.infl[id] = cxl
}

func (c *connHandler) cancelReq(id uint64) {
	c.ifmu.Lock()
	defer c.ifmu.Unlock()
	if cxl, ok := c.infl[id]; ok {
		cxl()
	}
}

func (c *connHandler) unregister(id uint64) {
	c.ifmu.Lock()
	defer c.ifmu.Unlock()
	delete(c.infl, id)
}

func (c *connHandler) cancelAll() {
	c.ifmu.Lock()
	defer c.ifmu.Unlock()
	for id, cxl := range c.infl {
		cxl()
		delete(c.infl, id)
	}
}

// generate runs one request: it queues on the single llama context (a cancel
// registered before queueing still reaches it), rebuilds the per-request
// config from the frame, and reports the result or error back.
func (c *connHandler) generate(f rpcFrame) {
	rc := requestConfig{Thinking: f.Thinking, MaxTokens: f.MaxTokens, Seed: f.Seed, Tools: f.Tools}
	ctx, cxl := context.WithCancel(c.d.baseCtx)
	defer cxl()
	c.register(f.ID, cxl)
	defer c.unregister(f.ID)

	res := rpcFrame{Kind: frameResult, ID: f.ID}
	if !c.d.acquireGen() {
		res.Error = "daemon is shutting down"
		_ = c.writeFrame(res)
		return
	}
	reasoning, text, err := c.d.gen.Generate(ctx, rc, f.Msgs)
	c.d.releaseGen()
	c.d.bumpIdle()
	if err != nil {
		res.Error = err.Error()
	} else {
		res.Reasoning, res.Text = reasoning, text
	}
	_ = c.writeFrame(res)
}

// acquireGen takes the generation lock unless the daemon is stopping. After
// stopping is set, no goroutine that acquires the lock touches the engine,
// so shutdown can take the lock to wait out the in-flight request before the
// engine is freed.
func (d *daemonServer) acquireGen() bool {
	d.genMu.Lock()
	d.mu.Lock()
	stopping := d.stopping
	d.mu.Unlock()
	if stopping {
		d.genMu.Unlock()
		return false
	}
	return true
}

func (d *daemonServer) releaseGen() { d.genMu.Unlock() }

func (d *daemonServer) armIdle() {
	if d.idle <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastAct = time.Now()
	d.idleT = time.AfterFunc(d.idle, d.idleExpired)
}

// bumpIdle resets the idle deadline after each completed request.
func (d *daemonServer) bumpIdle() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lastAct = time.Now()
	if d.idleT != nil {
		d.idleT.Reset(d.idle)
	}
}

func (d *daemonServer) idleExpired() {
	d.mu.Lock()
	if d.idle > 0 && time.Since(d.lastAct) < d.idle {
		// a request completed while the timer fired: re-arm
		d.idleT.Reset(d.idle)
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	fmt.Fprintf(os.Stderr, "quoll daemon idle for %s, exiting\n", d.idle)
	d.shutdown()
}

// shutdown is the single exit path: idle, signal or listener error all land
// here. It cancels in-flight work, waits out the current generation, and
// unlinks the socket and pid file so the next client spawns cleanly.
func (d *daemonServer) shutdown() {
	d.once.Do(func() {
		d.mu.Lock()
		d.stopping = true
		d.mu.Unlock()
		d.baseCxl()
		if d.idleT != nil {
			d.idleT.Stop()
		}
		// hold the generation lock through cleanup: the in-flight request was
		// canceled above and returns promptly, and no later acquirer touches
		// the engine once stopping is set
		d.genMu.Lock()
		_ = d.ln.Close()
		_ = os.Remove(d.sock)
		removePidFile(d.pidPath, os.Getpid())
		d.genMu.Unlock()
		close(d.done)
	})
}

func writePidFile(path string, pid int) {
	if err := os.WriteFile(path, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "quoll daemon: write pid file: %v\n", err)
	}
}

// removePidFile only unlinks the pid file when it still records this pid: a
// replacement daemon may already own it.
func removePidFile(path string, pid int) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	if cur, perr := strconv.Atoi(strings.TrimSpace(string(data))); perr != nil || cur != pid {
		return
	}
	_ = os.Remove(path)
}

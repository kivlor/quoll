package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

var version = "0.7.1"

// modelEngine is the engine contract the CLI needs: one turn of generation
// plus a Close to release native resources. Both the real embedded engine and
// the test fake implement it.
type modelEngine interface {
	generator
	Close()
}

// newEngineFn is a seam for CLI tests: they replace it with a fake generator
// so no native libraries, socket, daemon, or GGUF are needed. Production
// resolves remote daemon → spawn → in-process (PLAN M3).
var newEngineFn = func(lc loadConfig, rc requestConfig, opts daemonOpts) (modelEngine, error) {
	return resolveEngine(lc, rc, opts)
}

// newLocalEngineFn is the in-process fallback seam: production loads the
// real embedded engine; tests substitute a fake.
var newLocalEngineFn = func(lc loadConfig) (daemonGen, error) {
	return newEngine(lc)
}

// resolveEngine picks the compute path: a warm daemon if one answers (or can
// be spawned), else today's in-process engine. A spawn or dial failure is
// not fatal — the run continues in-process and the next run respawns.
func resolveEngine(lc loadConfig, rc requestConfig, opts daemonOpts) (modelEngine, error) {
	if !opts.Disabled {
		if eng, err := connectOrSpawn(lc, opts); err == nil {
			// Bind this run's request config to the client so thinking,
			// token budget, seed and tools travel with every frame: the
			// warm daemon holds only the model, never per-run state.
			eng.(*remoteEngine).rc = rc
			return eng, nil
		}
	}
	e, err := newLocalEngineFn(lc)
	if err != nil {
		return nil, err
	}
	return &boundEngine{e: e, rc: rc}, nil
}

// boundEngine adapts the per-request engine API to the CLI's one-config-per-
// run generator contract: the request config is fixed for the process.
type boundEngine struct {
	e  daemonGen
	rc requestConfig
}

func (b *boundEngine) Generate(ctx context.Context, msgs []message) (string, string, error) {
	return b.e.Generate(ctx, b.rc, msgs)
}

func (b *boundEngine) Close() { b.e.Close() }

// stdinTTY is the seam CLI tests use to simulate an interactive stdin;
// production defers to stdinIsTTY (model.go).
var stdinTTY = stdinIsTTY

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	fs := flag.NewFlagSet("quoll", flag.ContinueOnError)
	bundledLib, bundledModel := bundledAssets()
	var (
		root       = fs.String("root", ".", "jail root for all file tools")
		libDir     = fs.String("lib", assetDefault(bundledLib, "QUOLL_LIB", "YZMA_LIB"), "llama.cpp shared-library dir (env QUOLL_LIB, YZMA_LIB)")
		modelPath  = fs.String("model", assetDefault(bundledModel, "QUOLL_MODEL"), "GGUF checkpoint (env QUOLL_MODEL; without one, quoll offers to fetch quoll-2b)")
		maxSteps   = fs.Int("max-steps", 40, "max model turns per run")
		maxTool    = fs.Int("max-tool", 20000, "max bytes of any single tool result")
		maxTokens  = fs.Int("max-tokens", engineMaxTokens, "max generated tokens per turn")
		session    = fs.String("session", "", "resume a saved session (JSONL path)")
		thinking   = fs.Bool("thinking", false, "enable the model's thinking block (off by default; the default quoll-2b checkpoint is tuned for non-thinking mode)")
		gpu        = fs.Bool("gpu", true, "offload model layers to the GPU when a device exists (Metal on macOS, CUDA 13 on Linux; falls back to CPU; -gpu=false forces CPU)")
		seed       = fs.Uint("seed", 1, "sampling seed")
		showVer    = fs.Bool("version", false, "print version")
		serve      = fs.Bool("serve", false, "run as the warm-model daemon (normally spawned automatically; exits when idle)")
		noDaemon   = fs.Bool("no-daemon", false, "load the model in-process instead of using the warm-model daemon (env QUOLL_DAEMON=0)")
		daemonIdle = fs.Duration("daemon-idle", defaultDaemonIdle, "idle time before the warm-model daemon exits (env QUOLL_DAEMON_IDLE)")
	)
	if err := fs.Parse(argv); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if *showVer {
		fmt.Println("quoll " + version)
		return 0
	}
	if *serve {
		if len(fs.Args()) > 0 {
			return fatal("-serve does not take a prompt")
		}
		if *session != "" {
			return fatal("-serve cannot be combined with -session")
		}
		if *noDaemon {
			return fatal("-serve and -no-daemon are mutually exclusive")
		}
	}
	// Bundled libs are the last resort: env vars and a staged lib dir beside
	// the executable always win, so an explicit -lib can still override.
	if *libDir == "" {
		dir, err := extractEmbeddedLib()
		if err != nil {
			return fatal("bundled libs: %v", err)
		}
		*libDir = dir
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))

	// Replay mode needs no model at all: just print the last answer.
	if *session != "" && prompt == "" {
		msgList, err := loadTranscript(*session)
		if err != nil {
			return fatal("%v", err)
		}
		if last := lastAssistant(msgList); last != nil {
			fmt.Println(last.Content)
			return 0
		}
		return fatal("session %s has no assistant message", *session)
	}

	// The default model resolves last: a cached copy in ~/.quoll/models/ is
	// used as-is, and a fresh interactive run offers to download it. Non-
	// interactive runs fail with the exact pre-install command instead.
	if *modelPath == "" {
		path, err := ensureDefaultModel()
		if err != nil {
			return fatal("%v", err)
		}
		*modelPath = path
	}

	lc := loadConfig{LibDir: *libDir, ModelPath: *modelPath, GPU: *gpu}

	// Daemon mode: load the engine once and serve Generate over the socket
	// until idle or signal. No prompt, no transcript, no tools run here.
	if *serve {
		if err := serveDaemon(lc, daemonIdleFromEnv(*daemonIdle)); err != nil {
			return fatal("%v", err)
		}
		return 0
	}

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return fatal("bad root: %v", err)
	}
	if info, err := os.Stat(absRoot); err != nil || !info.IsDir() {
		return fatal("root %s is not a directory", *root)
	}
	if *maxSteps < 1 || *maxTool < 1 || *maxTokens < 1 {
		return fatal("max-steps, max-tool and max-tokens must be >= 1")
	}

	if err := validateEngineAssets(*libDir, *modelPath); err != nil {
		return fatal("%v", err)
	}
	var msgs []message
	var trans *transcript
	if *session != "" {
		if msgs, err = loadTranscript(*session); err != nil && !os.IsNotExist(err) {
			return fatal("%v", err)
		}
		trans, err = newTranscript(*session)
	} else {
		if prompt == "" { // stdin is only read when no prompt argument was given
			if stdinTTY() {
				// An interactive stdin would block on EOF forever: quoll never
				// prompts for a conversation, so the prompt is required up front.
				return fatal("no prompt given (pass it as an argument or pipe it via stdin)")
			}
			data, rerr := io.ReadAll(os.Stdin) // heredoc / pipe
			if rerr != nil {
				return fatal("reading stdin: %v", rerr)
			}
			prompt = strings.TrimSpace(string(data))
			if prompt == "" {
				return fatal("no prompt given (argument or stdin required)")
			}
		}
		trans, err = newWorkspaceTranscript(absRoot, sessionPath(absRoot))
	}
	if err != nil {
		return fatal("transcript: %v", err)
	}
	defer func() { _ = trans.close() }()
	if len(msgs) == 0 {
		msgs = []message{{Role: "system", Content: defaultPersona}}
		if err := trans.append(msgs[0]); err != nil {
			return fatal("transcript: %v", err)
		}
	}
	msgs = append(msgs, message{Role: "user", Content: prompt})
	if err := trans.append(msgs[len(msgs)-1]); err != nil {
		return fatal("transcript: %v", err)
	}

	sp := startSpinner(os.Stderr, spinnerEnabled())
	defer sp.stop()
	sp.step("Starting") // engine load or daemon spawn, before the loop takes over
	eng, err := newEngineFn(lc, requestConfig{
		Thinking: *thinking, MaxTokens: *maxTokens, Seed: uint32(*seed),
		Tools: toolSchemas,
	}, daemonOpts{
		Disabled:     *noDaemon || os.Getenv("QUOLL_DAEMON") == "0",
		Idle:         daemonIdleFromEnv(*daemonIdle),
		ReadyTimeout: 30 * time.Second,
		Stderr:       os.Stderr,
	})
	if err != nil {
		sp.stop()
		return fatal("%v", err)
	}
	defer eng.Close()

	l := &loop{
		Root:     absRoot,
		Tools:    toolSchemas,
		Gen:      eng,
		MaxSteps: *maxSteps,
		MaxTool:  *maxTool,
	}
	l.OnAppend = trans.append
	l.OnStep = sp.step
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	final, err := l.Run(ctx, msgs)
	sp.stop()
	if err != nil {
		return fatal("%v", err)
	}
	fmt.Println(final.Content)
	return 0
}

func sessionPath(root string) string {
	name := fmt.Sprintf("%s-%d.jsonl", time.Now().Format("20060102-150405"), os.Getpid())
	return filepath.Join(root, ".quoll", name)
}

// daemonIdleFromEnv applies the QUOLL_DAEMON_IDLE override; an unparseable
// value falls back to the flag default rather than failing the run.
func daemonIdleFromEnv(flagVal time.Duration) time.Duration {
	if v := os.Getenv("QUOLL_DAEMON_IDLE"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return flagVal
}

func lastAssistant(msgs []message) *message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && len(msgs[i].ToolCalls) == 0 && msgs[i].Content != "" &&
			(i+1 == len(msgs) || msgs[i+1].Role != "tool") {
			return &msgs[i]
		}
	}
	return nil
}

// Bundle paths are executable-relative, never workspace-relative. Each asset
// is only reported when it actually exists beside the executable.
func bundledAssets() (lib, model string) {
	exe, err := os.Executable()
	if err != nil {
		return "", ""
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	dir := filepath.Dir(exe)
	lib, model = filepath.Join(dir, "lib"), filepath.Join(dir, "model.gguf")
	if _, err := os.Stat(lib); err != nil {
		lib = ""
	}
	if _, err := os.Stat(model); err != nil {
		model = ""
	}
	return lib, model
}

func assetDefault(fallback string, keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return fallback
}

func fatal(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "quoll: "+format+"\n", args...)
	return 1
}

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var version = "0.1.0"

const defaultSystem = `You are quoll, a small coding agent working inside one directory (your root).
You find, read, and write files to complete the user's task.
Rules:
- Prefer find to locate files, read before editing anything, and write with the complete new file content.
- Paths are relative to the root. You cannot leave the root.
- Make changes minimal and consistent with existing file style.
- When you are done, reply with a short summary of what you did.`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(argv []string) int {
	fs := flag.NewFlagSet("quoll", flag.ContinueOnError)
	var (
		root     = fs.String("root", ".", "jail root for all file tools")
		model    = fs.String("model", envOr("QUOLL_MODEL"), "model name sent to the API (env QUOLL_MODEL)")
		baseURL  = fs.String("base-url", envOr("QUOLL_BASE_URL", "https://api.openai.com/v1"), "API base URL (env QUOLL_BASE_URL)")
		apiKey   = fs.String("api-key", envOr("QUOLL_API_KEY", "OPENAI_API_KEY"), "bearer token (env QUOLL_API_KEY, OPENAI_API_KEY)")
		maxSteps = fs.Int("max-steps", 40, "max model turns per run")
		maxTool  = fs.Int("max-tool", 20000, "max bytes of any single tool result")
		session  = fs.String("session", "", "resume a saved session (JSONL path)")
		system   = fs.String("system", defaultSystem, "system prompt")
		showVer  = fs.Bool("version", false, "print version")
	)
	if err := fs.Parse(argv); err != nil {
		return 2
	}
	if *showVer {
		fmt.Println("quoll " + version)
		return 0
	}
	prompt := strings.TrimSpace(strings.Join(fs.Args(), " "))

	// Replay mode needs no model or API: just print the last answer.
	if *session != "" && prompt == "" {
		if msgList, err := loadTranscript(*session); err != nil {
			return fatal("%v", err)
		} else if last := lastAssistant(msgList); last != nil {
			fmt.Println(last.Content)
			return 0
		} else {
			return fatal("session %s has no assistant message", *session)
		}
	}

	absRoot, err := filepath.Abs(*root)
	if err != nil {
		return fatal("bad root: %v", err)
	}
	if info, err := os.Stat(absRoot); err != nil || !info.IsDir() {
		return fatal("root %s is not a directory", *root)
	}
	if *model == "" {
		return fatal("no model given: use -model or QUOLL_MODEL")
	}
	if *maxSteps < 1 || *maxTool < 1 {
		return fatal("max-steps and max-tool must be >= 1")
	}

	var msgs []message
	var trans *transcript
	if *session != "" {
		if msgs, err = loadTranscript(*session); err != nil && !os.IsNotExist(err) {
			return fatal("%v", err)
		}
		trans, err = newTranscript(*session)
	} else {
		if prompt == "" { // read stdin (heredoc-friendly)
			data, rerr := io.ReadAll(os.Stdin)
			if rerr != nil {
				return fatal("reading stdin: %v", rerr)
			}
			prompt = strings.TrimSpace(string(data))
			if prompt == "" {
				return fatal("no prompt given (argument or stdin required)")
			}
		}
		msgs = []message{{Role: "system", Content: *system}}
		if trans, err = newTranscript(sessionPath(absRoot)); err == nil {
			err = trans.append(msgs[0])
		}
	}
	if err != nil {
		return fatal("transcript: %v", err)
	}
	msgs = append(msgs, message{Role: "user", Content: prompt})
	if err := trans.append(msgs[len(msgs)-1]); err != nil {
		return fatal("transcript: %v", err)
	}

	l := &loop{
		BaseURL:  *baseURL,
		APIKey:   *apiKey,
		Model:    *model,
		Root:     absRoot,
		Tools:    toolSchemas,
		MaxSteps: *maxSteps,
		MaxTool:  *maxTool,
		Backoff:  []time.Duration{time.Second, 2 * time.Second, 4 * time.Second},
		Client:   &http.Client{Timeout: 5 * time.Minute},
	}
	l.OnAppend = func(m message) { _ = trans.append(m) }
	final, err := l.Run(context.Background(), msgs)
	_ = trans.close()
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

func lastAssistant(msgs []message) *message {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			return &msgs[i]
		}
	}
	return nil
}

func envOr(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func fatal(format string, args ...any) int {
	fmt.Fprintf(os.Stderr, "quoll: "+format+"\n", args...)
	return 1
}

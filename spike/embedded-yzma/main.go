// Spike: self-contained in-process agent loops on FunctionGemma and BotPsy via yzma
// (purego/libffi over llama.cpp — no cgo, no server, no network).
//
// Usage:
//
//	go run . -lib ~/yzma-lib -model ~/models/functiongemma-270m-it-Q4_K_M.gguf \
//	         -root /tmp/dir "Create hello.txt containing exactly the word hi"
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/hybridgroup/yzma/pkg/llama"
)

// ---- quoll-ish tool definitions (name, description, params) ----

type param struct {
	Name        string
	Description string
	Type        string // "string" | "integer"
}

type tool struct {
	Name        string
	Description string
	Params      []param
	Required    []string
}

var tools = []tool{
	{Name: "find", Description: "Find files under the root by glob pattern. Returns root-relative paths.",
		Params: []param{
			{Name: "glob", Description: "shell-style pattern matched against root-relative paths, e.g. **/*.go; empty = all files", Type: "string"},
			{Name: "limit", Description: "max paths returned (default 50)", Type: "integer"},
		}},
	{Name: "read", Description: "Read lines from a file. Paths are root-relative.",
		Params: []param{
			{Name: "path", Description: "root-relative file path", Type: "string"},
			{Name: "offset", Description: "1-based first line to return (default 1)", Type: "integer"},
			{Name: "limit", Description: "number of lines to return (default 2000)", Type: "integer"},
		}, Required: []string{"path"}},
	{Name: "write", Description: "Overwrite a whole file with new content, creating parent dirs as needed. Paths are root-relative.",
		Params: []param{
			{Name: "path", Description: "root-relative file path", Type: "string"},
			{Name: "content", Description: "complete new file content", Type: "string"},
		}, Required: []string{"path", "content"}},
	{Name: "finish", Description: "Call this exactly once when the task is complete. Provide a short summary of what you did.",
		Params: []param{
			{Name: "summary", Description: "short summary of what you did", Type: "string"},
		}, Required: []string{"summary"}},
}

// ---- FunctionGemma wire format (hand-rendered from its Jinja template) ----

func esc(s string) string { return "<escape>" + s + "<escape>" }

func renderDeclaration(t tool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "declaration:%s{description:%s", t.Name, esc(t.Description))
	var ps []string
	for _, p := range t.Params { // template dictsorts properties alphabetically
		ps = append(ps, fmt.Sprintf("%s:{description:%s,type:%s}", p.Name, esc(p.Description), esc(strings.ToUpper(p.Type))))
	}
	sort.Strings(ps)
	fmt.Fprintf(&b, ",parameters:{properties:{%s}", strings.Join(ps, ","))
	if len(t.Required) > 0 {
		fmt.Fprintf(&b, ",required:[%s]", escList(t.Required))
	}
	b.WriteString(",type:" + esc("OBJECT") + "}")
	b.WriteString("}")
	return b.String()
}

func escList(items []string) string {
	var es []string
	for _, r := range items {
		es = append(es, esc(r))
	}
	return strings.Join(es, ",")
}

func renderPrompt(dev, user string) string {
	var b strings.Builder
	b.WriteString("<start_of_turn>developer\n" + dev)
	for _, t := range tools {
		b.WriteString("<start_function_declaration>" + renderDeclaration(t) + "<end_function_declaration>")
	}
	b.WriteString("<end_of_turn>\n")
	b.WriteString("<start_of_turn>user\n" + strings.TrimSpace(user) + "<end_of_turn>\n")
	b.WriteString("<start_of_turn>model\n")
	return b.String()
}

// parseCall extracts name and args from `call:name{key:<escape>v<escape>,...}`.
func parseCall(s string) (name string, args map[string]string, ok bool) {
	s = strings.TrimPrefix(s, "call:")
	i := strings.IndexByte(s, '{')
	if i < 0 || !strings.HasSuffix(s, "}") {
		return "", nil, false
	}
	name, body := s[:i], s[i+1:len(s)-1]
	args = map[string]string{}
	for _, kv := range splitTop(body) {
		eq := strings.IndexByte(kv, ':')
		if eq < 0 {
			continue
		}
		k, v := kv[:eq], kv[eq+1:]
		args[k] = strings.TrimSuffix(strings.TrimPrefix(v, "<escape>"), "<escape>")
	}
	return name, args, true
}

// splitTop splits on commas that are not inside <escape> ... <escape> pairs.
func splitTop(s string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "<escape>"):
			depth = 1 - depth
			i += len("<escape>") - 1
		case depth == 0 && s[i] == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

// ---- in-process engine (yzma) ----

var (
	vocab   llama.Vocab
	model   llama.Model
	lctx    llama.Context
	sampler llama.Sampler
)

func main() {
	libPath := flag.String("lib", os.Getenv("YZMA_LIB"), "llama.cpp libs dir (env YZMA_LIB)")
	modelPath := flag.String("model", "", "path to a GGUF model file")
	root := flag.String("root", ".", "root directory for tools")
	dumpTemplate := flag.Bool("dump-template", false, "print the embedded chat template and exit")
	format := flag.String("format", "functiongemma", "model protocol: functiongemma or botpsy")
	gpu := flag.Bool("gpu", false, "offload model layers to the GPU")
	thinking := flag.Bool("thinking", true, "enable BotPsy thinking mode")
	seed := flag.Uint("seed", 1, "BotPsy sampling seed")
	flag.Parse()
	user := strings.TrimSpace(strings.Join(flag.Args(), " "))
	if *format != "functiongemma" && *format != "botpsy" {
		fmt.Fprintln(os.Stderr, "unknown model format:", *format)
		os.Exit(2)
	}
	if *modelPath == "" || (user == "" && !*dumpTemplate) {
		fmt.Fprintln(os.Stderr, "need -model <file> and a prompt argument")
		os.Exit(2)
	}

	if err := llama.Load(*libPath); err != nil {
		fmt.Fprintln(os.Stderr, "load lib:", err)
		os.Exit(1)
	}
	llama.LogSet(llama.LogSilent())
	llama.Init()
	defer llama.Close()

	t0 := time.Now()
	var err error
	mp := llama.ModelDefaultParams()
	if *format == "botpsy" {
		mp.NGpuLayers = 0 // use CPU unless explicitly offloaded
	}
	if *gpu || os.Getenv("FG_GPU") != "" {
		mp.NGpuLayers = 99 // offload everything to the GPU
	}
	model, err = llama.ModelLoadFromFile(*modelPath, mp)
	if err != nil || model == 0 {
		fmt.Fprintln(os.Stderr, "load model:", err)
		os.Exit(1)
	}
	defer llama.ModelFree(model)
	vocab = llama.ModelGetVocab(model)

	if *dumpTemplate {
		fmt.Println(llama.ModelChatTemplate(model, ""))
		return
	}

	cp := llama.ContextDefaultParams()
	cp.NCtx = 8192
	lctx, err = llama.InitFromModel(model, cp)
	if err != nil {
		fmt.Fprintln(os.Stderr, "init context:", err)
		os.Exit(1)
	}
	defer llama.Free(lctx)

	fmt.Fprintf(os.Stderr, "model loaded in %s\n", time.Since(t0).Round(time.Millisecond))
	if *format == "botpsy" {
		if err := runBotPsy(*root, user, *thinking, uint32(*seed)); err != nil {
			fmt.Fprintln(os.Stderr, "botpsy:", err)
			os.Exit(1)
		}
		return
	}

	sampler = llama.SamplerChainInit(llama.SamplerChainDefaultParams())
	defer llama.SamplerFree(sampler)
	llama.SamplerChainAdd(sampler, llama.SamplerInitGreedy()) // reproducible

	dev := "You are quoll, a small coding agent working inside one directory (your root). " +
		"You find, read, and write files to complete the user's task. " +
		"Paths are relative to the root. When you are done, call finish with a short summary."

	text := renderPrompt(dev, user)
	if os.Getenv("FG_DUMP_PROMPT") != "" {
		fmt.Print(text)
		os.Exit(0)
	}
	t1 := time.Now()

	final := runLoop(*root, text)
	fmt.Fprintf(os.Stderr, "--- %d calls, %s total ---\n", nCalls, time.Since(t1).Round(time.Millisecond))
	fmt.Println(final)
}

var nCalls int

// runLoop decodes one long model turn: a call triggers a tool result injected
// as `<start_function_response>response:...<end_function_response>`, then the
// model continues until `<end_of_turn>`.
func runLoop(root, text string) string {
	decoded := ""
	buf := make([]byte, 256)
	for pos := 0; pos < 64; pos++ { // decode steps (batched per piece)
		// tokenize whatever is new and decode it
		toks := llama.Tokenize(vocab, text, pos == 0, true)
		batch := llama.BatchGetOne(toks)
		if _, err := llama.Decode(lctx, batch); err != nil {
			fmt.Fprintln(os.Stderr, "decode:", err)
			return decoded
		}
		// generate until a stop marker or EOG
		gen := 0
		for {
			if gen++; gen > 512 {
				fmt.Fprintln(os.Stderr, "[spike: token limit]")
				return decoded
			}
			tok := llama.SamplerSample(sampler, lctx, -1)
			if llama.VocabIsEOG(vocab, tok) {
				return decoded
			}
			// feed the sampled token back so the logits advance
			if _, err := llama.Decode(lctx, llama.BatchGetOne([]llama.Token{tok})); err != nil {
				fmt.Fprintln(os.Stderr, "decode:", err)
				return decoded
			}
			l := llama.TokenToPiece(vocab, tok, buf, 0, true)
			if l < 0 {
				buf = make([]byte, -l)
				l = llama.TokenToPiece(vocab, tok, buf, 0, true)
			}
			piece := ""
			if l > 0 && int(l) <= len(buf) {
				piece = string(buf[:l])
			}
			if os.Getenv("FG_TRACE") != "" {
				fmt.Fprintf(os.Stderr, "%q\n", piece)
			}
			decoded += piece

			if strings.Contains(decoded, "<end_function_call>") {
				nCalls++
				callText := extractLastCall(decoded)
				name, args, ok := parseCall(callText)
				if !ok {
					text = "<start_function_response>response:finish{value:<escape>could not parse call<escape>}<end_function_response>"
				} else if name == "finish" {
					return args["summary"]
				} else {
					result := runTool(root, name, args)
					fmt.Fprintf(os.Stderr, "[call %s args=%v -> %.120q]\n", name, args, result)
					text = "<start_function_response>response:" + name +
						"{value:" + esc(result) + "}<end_function_response>"
				}
				decoded = "" // fresh accumulation for the next segment
				break        // decode the injected response, then continue
			}
			if strings.Contains(decoded, "<end_of_turn>") {
				return strings.TrimSuffix(decoded, "<end_of_turn>")
			}
		}
	}
	return decoded + " [spike: step limit]"
}

func extractLastCall(s string) string {
	i := strings.LastIndex(s, "<start_function_call>")
	if i < 0 {
		return ""
	}
	s = s[i+len("<start_function_call>"):]
	if j := strings.Index(s, "<end_function_call>"); j >= 0 {
		s = s[:j]
	}
	return s
}

// ---- tool execution ----

func runTool(root, name string, args map[string]string) string {
	switch name {
	case "write":
		p := filepath.Join(root, filepath.Clean("/"+args["path"]))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "error: " + err.Error()
		}
		if err := os.WriteFile(p, []byte(args["content"]), 0o644); err != nil {
			return "error: " + err.Error()
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(args["content"]), args["path"])
	case "read":
		p := filepath.Join(root, filepath.Clean("/"+args["path"]))
		data, err := os.ReadFile(p)
		if err != nil {
			return "error: " + err.Error()
		}
		if len(data) > 400 {
			data = data[:400]
		}
		return string(data)
	case "find":
		var out []string
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && len(out) < 50 {
				if args["glob"] == "" || matchGlob(args["glob"], p) {
					out = append(out, p)
				}
			}
			return nil
		})
		return strings.Join(out, "\n")
	}
	return "error: unknown tool " + name
}

func matchGlob(pattern, path string) bool {
	ok, err := filepath.Match(pattern, filepath.Base(path))
	if err != nil {
		return false
	}
	return ok || strings.Contains(path, strings.Trim(pattern, "*"))
}

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hybridgroup/yzma/pkg/llama"
)

// Text-only, single-call subset of BotPsy's embedded Qwen3.5 chat template.
const botToolInstructions = `

If you choose to call a function ONLY reply in the following format with NO suffix:

<tool_call>
<function=example_function_name>
<parameter=example_parameter_1>
value_1
</parameter>
<parameter=example_parameter_2>
This is the value for the second parameter
that can span
multiple lines
</parameter>
</function>
</tool_call>

<IMPORTANT>
Reminder:
- Function calls MUST follow the specified format: an inner <function=...></function> block must be nested within <tool_call></tool_call> XML tags
- Required parameters MUST be specified
- You may provide optional reasoning for your function call in natural language BEFORE the function call, but NOT after
- If there is no function call available, answer the question like normal with your current knowledge and do not tell the user about function calls
</IMPORTANT>`

const botEnd = "<|im_end|>\n"
const botAssistant = "<|im_start|>assistant\n<think>\n"

func botInstruction(user string) string {
	var b strings.Builder
	b.WriteString("<|im_start|>system\n# Tools\n\nYou have access to the following functions:\n\n<tools>")
	for _, t := range tools {
		properties := map[string]any{}
		for _, p := range t.Params {
			properties[p.Name] = map[string]string{"type": p.Type, "description": p.Description}
		}
		params := map[string]any{"type": "object", "properties": properties}
		if len(t.Required) > 0 {
			params["required"] = t.Required
		}
		encoded, _ := json.Marshal(map[string]any{"type": "function", "function": map[string]any{
			"name": t.Name, "description": t.Description, "parameters": params,
		}}) // only strings, maps and slices
		b.WriteByte('\n')
		b.Write(encoded)
	}
	b.WriteString("\n</tools>" + botToolInstructions)
	b.WriteString("\n\nYou are quoll, a small coding agent working inside one directory (your root). Paths are relative to the root. When done, call finish with a short summary.")
	b.WriteString(botEnd + "<|im_start|>user\n" + botData(user) + botEnd)
	return b.String()
}

func botData(s string) string {
	// Do not allow file contents or user text to insert ChatML control tokens.
	return strings.ReplaceAll(strings.TrimSpace(s), "<|", "<\\|")
}

func botToolResponse(result string) string {
	return "<|im_start|>user\n<tool_response>\n" + botData(result) + "\n</tool_response>" + botEnd
}

func parseBotCall(text string) (string, map[string]string, error) {
	_, text, found := strings.Cut(text, "<tool_call>\n<function=")
	if !found || !strings.HasSuffix(text, "</function>\n</tool_call>") {
		return "", nil, fmt.Errorf("expected one complete tool call")
	}
	name, rest, ok := strings.Cut(strings.TrimSuffix(text, "</function>\n</tool_call>"), ">\n")
	if !ok {
		return "", nil, fmt.Errorf("missing function header")
	}
	for _, t := range tools {
		if t.Name != name {
			continue
		}
		args := make(map[string]string)
		for rest != "" {
			rest, ok = strings.CutPrefix(rest, "<parameter=")
			key, value, header := strings.Cut(rest, ">\n")
			value, tail, end := strings.Cut(value, "\n</parameter>\n")
			if !ok || !header || !end {
				return "", nil, fmt.Errorf("malformed parameter for %s", name)
			}
			valid := false
			for _, p := range t.Params {
				if p.Name == key {
					valid = true
					if p.Type == "integer" {
						n, err := strconv.Atoi(value)
						valid = err == nil && n > 0
					}
				}
			}
			if _, dup := args[key]; dup || !valid {
				return "", nil, fmt.Errorf("invalid or repeated parameter %q for %s", key, name)
			}
			args[key], rest = value, tail
		}
		for _, key := range t.Required {
			if _, ok := args[key]; !ok {
				return "", nil, fmt.Errorf("missing parameter %q for %s", key, name)
			}
		}
		return name, args, nil
	}
	return "", nil, fmt.Errorf("unknown function %q", name)
}

func runBotPsy(dir, user string, thinking bool, seed uint32) error {
	const maxTurns, maxNewTokens = 8, 2048
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	mem, err := llama.GetMemory(lctx)
	if err != nil {
		return err
	}
	history := botInstruction(user)
	generation := botAssistant
	if !thinking {
		generation += "\n</think>\n\n"
	}
	started := time.Now()
	for turn := range maxTurns {
		if err := llama.MemoryClear(mem, true); err != nil {
			return err
		}
		tokens := llama.Tokenize(vocab, history+generation, true, true)
		budget := min(maxNewTokens, int(llama.NCtx(lctx))-len(tokens))
		if budget <= 0 {
			return fmt.Errorf("context limit reached")
		}
		text, count, err := botGenerate(tokens, budget, seed+uint32(turn))
		if err != nil {
			return fmt.Errorf("turn %d after %d generated tokens: %w", turn+1, count, err)
		}
		var reasoning string
		if thinking {
			var closed bool
			reasoning, text, closed = strings.Cut(text, "</think>")
			if !closed {
				return fmt.Errorf("turn %d ended without closing the thinking block", turn+1)
			}
		}
		text = strings.TrimSpace(text)
		name, args, err := parseBotCall(text)
		if err != nil {
			return fmt.Errorf("turn %d after %d generated tokens: %w (visible output %.160q)", turn+1, count, err, text)
		}
		if name == "finish" {
			fmt.Fprintf(os.Stderr, "--- %d calls, %s total ---\n", turn+1, time.Since(started).Round(time.Millisecond))
			fmt.Println(args["summary"])
			return nil
		}
		result := botRunTool(root, name, args)
		fmt.Fprintf(os.Stderr, "[call %s args=%v -> %.120q; %d tokens]\n", name, args, result, count)
		// Replay the canonical assistant + tool turns, not an in-turn injection.
		separator := ""
		if !strings.HasPrefix(text, "<tool_call>") {
			// The template inserts a newline between nonempty content and a call.
			i := strings.Index(text, "<tool_call>")
			text = strings.TrimSpace(text[:i]) + "\n" + text[i:]
		} else {
			separator = "\n"
		}
		history += botAssistant + strings.TrimSpace(reasoning) + "\n</think>\n\n" + separator + text + botEnd + botToolResponse(result)
	}
	return fmt.Errorf("tool-turn limit reached without finish")
}

func botGenerate(prompt []llama.Token, budget int, seed uint32) (string, int, error) {
	for start := 0; start < len(prompt); {
		end := min(start+int(llama.NBatch(lctx)), len(prompt))
		if err := botDecode(prompt[start:end]); err != nil {
			return "", 0, err
		}
		start = end
	}
	s := llama.SamplerChainInit(llama.SamplerChainDefaultParams())
	defer llama.SamplerFree(s)
	for _, step := range []llama.Sampler{
		llama.SamplerInitPenalties(llama.VocabNTokens(vocab), 64, 1, 0, 1.5), llama.SamplerInitTopK(20),
		llama.SamplerInitTopP(0.95, 1), llama.SamplerInitTemp(0.3), llama.SamplerInitDist(seed),
	} {
		llama.SamplerChainAdd(s, step)
	}
	var out strings.Builder
	buf := make([]byte, 256)
	for i := range budget {
		tok := llama.SamplerSample(s, lctx, -1)
		if llama.VocabIsEOG(vocab, tok) {
			return out.String(), i, nil
		}
		n := llama.TokenToPiece(vocab, tok, buf, 0, true)
		if n < 0 {
			buf = make([]byte, -n)
			n = llama.TokenToPiece(vocab, tok, buf, 0, true)
		}
		if n < 0 || int(n) > len(buf) {
			return "", i, fmt.Errorf("could not decode sampled token")
		}
		out.Write(buf[:n])
		if err := botDecode([]llama.Token{tok}); err != nil {
			return "", i + 1, err
		}
	}
	return "", budget, fmt.Errorf("generation limit reached (no end-of-turn token)")
}

func botDecode(tokens []llama.Token) error {
	status, err := llama.Decode(lctx, llama.BatchGetOne(tokens))
	if err != nil || status != 0 {
		return fmt.Errorf("decode status %d: %v", status, err)
	}
	return nil
}

func botRunTool(root *os.Root, name string, args map[string]string) string {
	result, err := botFileOp(root, name, args)
	if err != nil {
		return "error: " + err.Error()
	}
	return result
}

func botFileOp(root *os.Root, name string, args map[string]string) (string, error) {
	path := args["path"]
	switch name {
	case "write":
		if err := root.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return "", err
		}
		if err := root.WriteFile(path, []byte(args["content"]), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("wrote %d bytes to %s", len(args["content"]), path), nil
	case "read":
		f, err := root.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 4096))
		lines := strings.SplitAfter(string(data), "\n")
		offset, _ := strconv.Atoi(args["offset"])
		start := min(max(offset-1, 0), len(lines))
		limit, _ := strconv.Atoi(args["limit"])
		if limit == 0 {
			limit = 2000
		}
		return strings.Join(lines[start:start+min(limit, len(lines)-start)], ""), err
	case "find":
		var paths []string
		limit, _ := strconv.Atoi(args["limit"])
		if limit == 0 {
			limit = 50
		}
		err := fs.WalkDir(root.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && (args["glob"] == "" || matchGlob(args["glob"], path)) {
				paths = append(paths, path)
				if len(paths) >= min(limit, 50) {
					return fs.SkipAll
				}
			}
			return nil
		})
		return strings.Join(paths, "\n"), err
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

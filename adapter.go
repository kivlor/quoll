package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// This file is the only place that knows the Qwen3.5-family wire format:
// ChatML turns with <think> reasoning and XML tool calls. It is an adapter,
// not the session record: the transcript stores role/content/tool-call turns,
// and this file renders them to (and parses them from) the model's text.
// Any Qwen3.5-family checkpoint whose tool-call format matches this ChatML
// subset (BotPsy-0.8B, Artemis-2B, ...) can use the same adapter unchanged.

const (
	chatStart = "<|im_start|>"
	chatEnd   = "<|im_end|>\n"
	thinkOpen = "<think>\n"
	thinkEnd  = "</think>"

	toolCallOpen  = "<tool_call>\n<function="
	toolCallClose = "</function>\n</tool_call>"
	toolCallTail  = "</tool_call>"
	toolFnHead    = "<function"
	paramOpen     = "<parameter="
	paramClose    = "\n</parameter>\n"

	toolRespOpen  = "\n<tool_response>\n"
	toolRespClose = "\n</tool_response>"
)

// qwenToolInstructions follows the Qwen3.5 chat template with a concrete
// write example, including a final newline. It is data sent to the model.
const qwenToolInstructions = `

If you choose to call a function ONLY reply in the following format with NO suffix:

<tool_call>
<function=write>
<parameter=path>
hello.txt
</parameter>
<parameter=content>
Hello, world!
This file has two lines.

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

// defaultPersona is used as the system turn when a transcript has none.
const defaultPersona = `You are quoll, a small coding agent working inside one directory (your root).
You find, read, and write files to complete the user's task.
Rules:
- Prefer find to locate files, read before editing anything, and write with the complete new file content.
- Paths are relative to the root. You cannot leave the root.
- Make changes minimal and consistent with existing file style.
- Preserve whitespace in file contents. To write content ending in a newline, leave an extra blank line immediately before </parameter>; the line break that introduces the closing tag is not part of the value.
- When you are done, reply with a short summary of what you did.`

// chatEscape keeps user text and file contents from injecting ChatML control
// tokens. It does NOT trim whitespace: leading spaces, blank lines and final
// newlines in tool results are preserved (PRD-embedded §"Tools").
var chatEscaper = strings.NewReplacer("<|", "<\\|", "<tool_response>", "<\\tool_response>",
	"</tool_response>", "<\\/tool_response>")

func chatEscape(s string) string { return chatEscaper.Replace(s) }

// toolSpec is the subset of a tool's JSON Schema needed to validate a call.
type toolSpec struct {
	Params   map[string]string // parameter name -> JSON type
	Required []string
}

// toolSpecs derives validation specs from the same tool definitions that are
// advertised to the model, so the tools and the parser cannot drift apart.
func toolSpecs(tools []toolDef) (map[string]toolSpec, error) {
	out := make(map[string]toolSpec, len(tools))
	for _, t := range tools {
		var schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal(t.Function.Parameters, &schema); err != nil {
			return nil, fmt.Errorf("tool %s: bad parameters schema: %w", t.Function.Name, err)
		}
		spec := toolSpec{Params: make(map[string]string, len(schema.Properties)), Required: schema.Required}
		for name, p := range schema.Properties {
			spec.Params[name] = p.Type
		}
		out[t.Function.Name] = spec
	}
	return out, nil
}

// parsedCall is one validated tool call in the model's text format.
type parsedCall struct {
	Name string
	Args map[string]string
}

// parseToolCalls extracts every complete tool call from text, tolerating
// natural-language prose before, between and after the calls: the in-process
// equivalent of the server-side tool-call parser these models assume. Plain
// prose without call markers is not an error (the model answered without a
// tool); a partial or malformed call is, so the loop can feed it back for
// self-correction. Nothing is dispatched before validation.
func parseToolCalls(text string, tools []toolDef) ([]parsedCall, error) {
	specs, err := toolSpecs(tools)
	if err != nil {
		return nil, err
	}
	calls, _, err := parseTurn(text, specs)
	return calls, err
}

// callError has a stable category so changing a misspelled name does not evade
// the loop's consecutive-error limit.
type callError struct {
	kind string
	text string
}

func (e *callError) Error() string { return e.text }

func rejectCall(kind, format string, args ...any) error {
	return &callError{kind: kind, text: fmt.Sprintf(format, args...)}
}

func validNames[V any](m map[string]V) string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func parseTurn(text string, specs map[string]toolSpec) ([]parsedCall, string, error) {
	var calls []parsedCall
	var prose strings.Builder
	for {
		before, rest, found := strings.Cut(text, toolCallOpen)
		if strings.Contains(before, "<tool_call>") || strings.Contains(before, toolFnHead) || strings.Contains(before, toolCallTail) {
			return nil, "", rejectCall("malformed call", "truncated tool call")
		}
		prose.WriteString(before)
		if !found {
			return calls, strings.TrimSpace(prose.String()), nil
		}
		block, tail, closed := strings.Cut(rest, toolCallClose)
		if !closed {
			return nil, "", rejectCall("malformed call", "expected one complete tool call")
		}
		name, params, hasHeader := strings.Cut(block, ">\n")
		if !hasHeader {
			return nil, "", rejectCall("malformed call", "missing function header")
		}
		spec, known := specs[name]
		if !known {
			return nil, "", rejectCall("unknown function", "unknown function %q; valid functions: %s", name, validNames(specs))
		}
		args, err := parseCallParams(name, params, spec)
		if err != nil {
			return nil, "", err
		}
		calls = append(calls, parsedCall{Name: name, Args: args})
		text = tail
	}
}

// parseCallParams validates one call's parameter block against the tool
// schema: known parameters only, no repeats, integers parse, required
// parameters present.
func parseCallParams(name, rest string, spec toolSpec) (map[string]string, error) {
	args := make(map[string]string)
	for rest != "" {
		next, ok := strings.CutPrefix(rest, paramOpen)
		key, value, header := strings.Cut(next, ">\n")
		value, tail, end := strings.Cut(value, paramClose)
		if !ok || !header || !end {
			return nil, rejectCall("malformed parameter", "malformed parameter for %s; valid parameters: %s", name, validNames(spec.Params))
		}
		typ, known := spec.Params[key]
		if !known {
			return nil, rejectCall("unknown parameter", "unknown parameter %q for %s; valid parameters: %s", key, name, validNames(spec.Params))
		}
		if typ == "integer" {
			if n, err := strconv.Atoi(value); err != nil || n < 0 {
				return nil, rejectCall("invalid parameter value", "parameter %q for %s is not a non-negative integer", key, name)
			}
		}
		if _, dup := args[key]; dup {
			return nil, rejectCall("repeated parameter", "repeated parameter %q for %s; valid parameters: %s", key, name, validNames(spec.Params))
		}
		args[key], rest = value, tail
	}
	for _, key := range spec.Required {
		if _, ok := args[key]; !ok {
			return nil, rejectCall("missing parameter", "missing parameter %q for %s; valid parameters: %s; required parameters: %s", key, name, validNames(spec.Params), strings.Join(spec.Required, ", "))
		}
	}
	return args, nil
}

// qwenAdapter renders transcript messages into the model's ChatML prompt and
// parses generated text back into reasoning + answer. It holds no model state.
type qwenAdapter struct {
	Tools    []toolDef
	Thinking bool
}

// render returns the full prompt (everything up to the current assistant
// turn) and the prefill that starts that turn. The model continues from the
// prefill: thinking on produces its own reasoning; thinking off gets a closed
// (empty) thinking block.
func (a *qwenAdapter) render(msgs []message) (prompt, prefill string) {
	prefill = chatStart + "assistant\n" + thinkOpen
	if !a.Thinking {
		prefill += "\n" + thinkEnd + "\n\n"
	}
	return renderPrompt(msgs, a.Tools), prefill
}

// extract splits a generated turn into the reasoning inside the thinking
// block and the answer text that follows it. With thinking off the prefill
// already closes the (empty) thinking block, so there is nothing to strip.
func (a *qwenAdapter) extract(out string) (reasoning, text string, err error) {
	if !a.Thinking {
		return "", strings.TrimSpace(out), nil
	}
	reasoning, text, closed := strings.Cut(out, thinkEnd)
	if !closed {
		return "", "", fmt.Errorf("model ended without closing the thinking block")
	}
	return strings.TrimSpace(reasoning), strings.TrimSpace(text), nil
}

// renderPrompt renders the whole conversation (system, user, assistant and
// tool turns) into one ChatML string. Tool results from consecutive tool
// turns are merged into one user turn, matching the model's template.
func renderPrompt(msgs []message, tools []toolDef) string {
	var b strings.Builder
	persona := defaultPersona
	if len(msgs) > 0 && msgs[0].Role == "system" && msgs[0].Content != "" {
		persona = msgs[0].Content
	}
	b.WriteString(chatStart + "system\n# Tools\n\nYou have access to the following functions:\n\n<tools>")
	for _, t := range tools {
		encoded, err := json.Marshal(t)
		if err != nil {
			continue // toolDef is plain data; this cannot fail in practice
		}
		b.WriteByte('\n')
		b.Write(encoded)
	}
	b.WriteString("\n</tools>" + qwenToolInstructions)
	b.WriteString("\n\n" + chatEscape(persona))
	b.WriteString(chatEnd)

	start := 0
	if len(msgs) > 0 && msgs[0].Role == "system" {
		start = 1
	}
	for i := start; i < len(msgs); i++ {
		m := msgs[i]
		switch m.Role {
		case "user":
			b.WriteString(chatStart + "user\n" + chatEscape(m.Content) + chatEnd)
		case "assistant":
			b.WriteString(renderAssistant(m))
		case "tool":
			// Merge consecutive tool turns into one user turn.
			b.WriteString(chatStart + "user")
			for i < len(msgs) && msgs[i].Role == "tool" {
				b.WriteString(toolRespOpen + chatEscape(msgs[i].Content) + toolRespClose)
				i++
			}
			i--
			b.WriteString(chatEnd)
		}
	}
	return b.String()
}

// renderAssistant renders one stored assistant turn back into the wire
// format: the thinking block, then prose and/or the canonical XML of its
// tool calls.
func renderAssistant(m message) string {
	var b strings.Builder
	b.WriteString(chatStart + "assistant\n" + thinkOpen)
	b.WriteString(chatEscape(strings.TrimSpace(m.Reasoning)))
	b.WriteString("\n" + thinkEnd + "\n\n")
	prose := chatEscape(strings.TrimSpace(m.Content))
	if len(m.ToolCalls) == 0 {
		b.WriteString(prose)
		b.WriteString(chatEnd)
		return b.String()
	}
	// The template inserts a newline between nonempty content and a call,
	// and a leading newline for a call-only turn.
	if prose != "" {
		b.WriteString(prose + "\n")
	} else {
		b.WriteString("\n")
	}
	for _, tc := range m.ToolCalls {
		b.WriteString(renderCall(tc))
	}
	b.WriteString(chatEnd)
	return b.String()
}

// renderCall renders one stored tool call back into the model's wire format.
// Parameters are sorted: JSON object order is not preserved by the transcript,
// and the model accepts any parameter order.
func renderCall(tc toolCall) string {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		args = nil // unparsable legacy args render as no parameters
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString(toolCallOpen + tc.Function.Name + ">\n")
	for _, k := range keys {
		var value string
		if err := json.Unmarshal(args[k], &value); err != nil {
			value = string(args[k])
		}
		b.WriteString(paramOpen + k + ">\n" + chatEscape(value) + paramClose)
	}
	b.WriteString(toolCallClose + "\n")
	return b.String()
}

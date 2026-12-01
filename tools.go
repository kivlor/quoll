package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"
)

// toolDef is the wire format for one function tool definition.
type toolDef struct {
	Type     string    `json:"type"`
	Function toolDefFn `json:"function"`
}

type toolDefFn struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

var toolSchemas = []toolDef{
	{Type: "function", Function: toolDefFn{Name: "find",
		Description: "Find files under the root by glob pattern or by content substring. Returns root-relative paths.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"glob":{"type":"string","description":"shell-style pattern matched against root-relative paths, e.g. **/*.go; empty = all files"},"grep":{"type":"string","description":"case-insensitive substring to search file contents; mutually exclusive with glob"},"limit":{"type":"integer","description":"max paths returned (default 50, hard cap 200)"}},"required":[]}`)}},
	{Type: "function", Function: toolDefFn{Name: "read",
		Description: "Read raw text from a file, preserving whitespace and newlines. Paths are root-relative.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"root-relative file path"},"offset":{"type":"integer","description":"1-based first line to return (default 1)"},"limit":{"type":"integer","description":"number of lines to return (default 2000)"}},"required":["path"]}`)}},
	{Type: "function", Function: toolDefFn{Name: "write",
		Description: "Overwrite a whole file with new content, creating parent dirs as needed. Paths are root-relative.",
		Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"root-relative file path"},"content":{"type":"string","description":"complete new file content"}},"required":["path","content"]}`)}},
}

type toolFunc func(root, rawArgs string) (string, error)

var toolImpls = map[string]toolFunc{
	"find":  toolFind,
	"read":  toolRead,
	"write": toolWrite,
}

// clamp returns v bounded to [def, max], with def used when v <= 0.
func clamp(v, def, max int) int {
	if v <= 0 {
		return def
	}
	if v > max {
		return max
	}
	return v
}

// runTool dispatches one tool call and never returns an error to the caller:
// a tool error is data — JSON with an "error" key the model can recover from.
func runTool(root, name, rawArgs string, maxTool int) string {
	out, _ := runToolResult(root, name, rawArgs, maxTool)
	return out
}

// Keep the original error for loop detection; do not infer failure from tool
// output, which may legitimately contain JSON with an "error" key.
func runToolResult(root, name, rawArgs string, maxTool int) (string, error) {
	impl, ok := toolImpls[name]
	if !ok {
		err := fmt.Errorf("unknown tool %s", name)
		return errJSON(err.Error()), err
	}
	out, err := impl(root, rawArgs)
	if err != nil {
		return errJSON(err.Error()), err
	}
	return truncate(strings.ToValidUTF8(out, "\uFFFD"), maxTool), nil
}

func errJSON(msg string) string {
	b, err := json.Marshal(map[string]string{"error": msg})
	if err != nil {
		return `{"error":"internal error"}`
	}
	return string(b)
}

// truncate cuts s to at most max bytes (marker included) on a rune boundary.
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	fallback := "[truncated]"
	if max < 32 {
		return fallback[:min(max, len(fallback))]
	}
	cut := max - 32
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n... [truncated at %d bytes]", cut)
}

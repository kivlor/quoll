package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

// toolCall mirrors one entry of an assistant turn's tool_calls. It is the
// transcript's representation of a call, independent of any model wire format.
type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// message is one turn of the session record (and of a transcript line).
// Reasoning is the model's thinking-block text, kept so re-rendering and
// resume are byte-identical; it is optional and absent in older HTTP sessions.
type message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Reasoning  string     `json:"reasoning,omitempty"`
	ToolCalls  []toolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// generator produces one assistant turn from the conversation so far. The
// embedded engine implements it; tests substitute a fake. No model-format
// details leak into the loop.
type generator interface {
	Generate(ctx context.Context, msgs []message) (reasoning, text string, err error)
}

// loop runs the embedded agent loop: generate -> parse/validate tool calls ->
// dispatch -> tool results -> generate ... until the model replies in prose
// without calls, or a budget is exhausted (PRD-embedded §3).
type loop struct {
	Root     string
	Tools    []toolDef
	Gen      generator
	MaxSteps int
	MaxTool  int
	OnAppend func(message) error // persist each turn before proceeding
	OnStep   func(string)        // report the current activity (spinner label)
}

// errorStreak counts consecutive failures by category, not by error text or
// arguments. A successful tool execution resets it; a new category starts at 1.
type errorStreak struct {
	kind  string
	count int
}

func (s *errorStreak) observe(err error) error {
	if err == nil {
		*s = errorStreak{}
		return nil
	}
	kind := ""
	var rejected *callError
	if errors.As(err, &rejected) {
		kind = rejected.kind
	} else {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			kind = "file not found"
		case errors.Is(err, fs.ErrPermission):
			kind = "permission denied"
		default:
			cause := err
			for errors.Unwrap(cause) != nil {
				cause = errors.Unwrap(cause)
			}
			kind = fmt.Sprintf("tool execution (%T)", cause)
		}
	}
	if kind != s.kind {
		s.kind, s.count = kind, 0
	}
	s.count++
	if s.count >= 3 {
		return fmt.Errorf("stopped after 3 consecutive errors of type %s: %w", kind, err)
	}
	return nil
}

// stepVerbs maps a tool name to the activity the spinner shows while it runs.
var stepVerbs = map[string]string{
	"find":  "Searching",
	"read":  "Reading",
	"write": "Writing",
}

func toolStep(name string) string {
	if v, ok := stepVerbs[name]; ok {
		return v
	}
	return "Running"
}

func (l *loop) emit(step string) {
	if l.OnStep != nil {
		l.OnStep(step)
	}
}

// Run drives msgs through the loop and returns the final assistant message.
func (l *loop) Run(ctx context.Context, msgs []message) (message, error) {
	specs, err := toolSpecs(l.Tools)
	if err != nil {
		return message{}, err
	}
	record := func(m message) error {
		if l.OnAppend != nil {
			if err := l.OnAppend(m); err != nil {
				return fmt.Errorf("transcript: %w", err)
			}
		}
		msgs = append(msgs, m)
		return nil
	}
	var failures errorStreak
	for step := 1; step <= l.MaxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return message{}, err
		}
		l.emit("Thinking")
		reasoning, text, err := l.Gen.Generate(ctx, msgs)
		if err != nil {
			return message{}, fmt.Errorf("step %d: %w", step, err)
		}
		calls, prose, parseErr := parseTurn(strings.TrimSpace(text), specs)
		assistant := message{Role: "assistant", Content: prose, Reasoning: strings.TrimSpace(reasoning)}
		if parseErr != nil {
			assistant.Content = text
			if err := record(assistant); err != nil {
				return message{}, err
			}
			if err := record(message{Role: "tool", Name: "parse", ToolCallID: fmt.Sprintf("parse_%d", len(msgs)),
				Content: errJSON("tool call rejected: " + parseErr.Error())}); err != nil {
				return message{}, err
			}
			if err := failures.observe(parseErr); err != nil {
				return message{}, err
			}
			continue
		}
		if len(calls) == 0 {
			if prose == "" {
				return message{}, fmt.Errorf("step %d produced an empty response", step)
			}
			return assistant, record(assistant)
		}
		tcs := make([]toolCall, len(calls))
		for i, c := range calls {
			args := make(map[string]any, len(c.Args))
			for key, value := range c.Args {
				if specs[c.Name].Params[key] == "integer" {
					args[key], _ = strconv.Atoi(value) // validated by parseTurn
				} else {
					args[key] = value
				}
			}
			raw, err := json.Marshal(args)
			if err != nil {
				return message{}, fmt.Errorf("encode tool arguments: %w", err)
			}
			tcs[i] = toolCall{ID: fmt.Sprintf("call_%d_%d", len(msgs), i), Type: "function"}
			tcs[i].Function.Name = c.Name
			tcs[i].Function.Arguments = string(raw)
		}
		assistant.ToolCalls = tcs
		if err := record(assistant); err != nil {
			return message{}, err
		}
		for _, tc := range tcs {
			if err := ctx.Err(); err != nil {
				return message{}, err
			}
			l.emit(toolStep(tc.Function.Name))
			out, toolErr := runToolResult(l.Root, tc.Function.Name, tc.Function.Arguments, l.MaxTool)
			if err := record(message{
				Role: "tool", Name: tc.Function.Name, ToolCallID: tc.ID,
				Content: out,
			}); err != nil {
				return message{}, err
			}
			if err := failures.observe(toolErr); err != nil {
				return message{}, err
			}
		}
	}
	return message{}, fmt.Errorf("max-steps (%d) exhausted without a final answer", l.MaxSteps)
}

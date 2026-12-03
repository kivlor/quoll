package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeGen is a scripted generator. Each step yields (reasoning, text) in the
// Qwen3.5 wire format, so the loop exercises the real adapter parser.
type fakeGen struct {
	steps []fakeStep
	n     int
	seen  [][]message // snapshot of msgs passed to each Generate call
}

type fakeStep struct {
	reasoning string
	text      string
	err       error
}

func (g *fakeGen) Generate(_ context.Context, msgs []message) (string, string, error) {
	snap := append([]message(nil), msgs...)
	g.seen = append(g.seen, snap)
	if g.n >= len(g.steps) {
		return "", "", fmt.Errorf("fake generator script exhausted after %d steps", g.n)
	}
	s := g.steps[g.n]
	g.n++
	return s.reasoning, s.text, s.err
}

func (g *fakeGen) Close() {}

// callXML builds one tool call in the Qwen3.5 text format.
func callXML(name string, args ...string) string {
	var b strings.Builder
	b.WriteString(toolCallOpen + name + ">\n")
	for i := 0; i+1 < len(args); i += 2 {
		b.WriteString(paramOpen + args[i] + ">\n" + args[i+1] + paramClose)
	}
	b.WriteString(toolCallClose + "\n")
	return b.String()
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func newTestLoop(t *testing.T, gen generator, root string) *loop {
	t.Helper()
	return &loop{
		Root:     root,
		Tools:    toolSchemas,
		Gen:      gen,
		MaxSteps: 10,
		MaxTool:  20000,
	}
}

func TestLoopDirectAnswer(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{{reasoning: "let me think", text: "done!"}}}
	final, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "done!" {
		t.Fatalf("final = %q", final.Content)
	}
	if final.Reasoning != "let me think" {
		t.Fatalf("reasoning = %q", final.Reasoning)
	}
	if len(gen.seen) != 1 {
		t.Fatalf("Generate called %d times", len(gen.seen))
	}
}

func TestLoopToolCallsWriteThenRead(t *testing.T) {
	root := t.TempDir()
	gen := &fakeGen{steps: []fakeStep{
		{text: callXML("write", "path", "notes.txt", "content", "hello quoll")},
		{text: callXML("read", "path", "notes.txt")},
		{text: "wrote and read the file"},
	}}
	var appended []message
	l := newTestLoop(t, gen, root)
	l.OnAppend = func(m message) error { appended = append(appended, m); return nil }

	final, err := l.Run(context.Background(), []message{{Role: "user", Content: "write then read notes.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "wrote and read the file" {
		t.Fatalf("final = %q", final.Content)
	}

	data, err := os.ReadFile(filepath.Join(root, "notes.txt"))
	if err != nil || string(data) != "hello quoll" {
		t.Fatalf("write tool did not create the file: %v %q", err, data)
	}

	if len(gen.seen) != 3 {
		t.Fatalf("Generate called %d times", len(gen.seen))
	}
	// Second generation sees: user, assistant(write), tool(write).
	second := gen.seen[1]
	if len(second) != 3 || second[0].Role != "user" || second[1].Role != "assistant" || second[2].Role != "tool" {
		t.Fatalf("roles after first turn = %v", roles(second))
	}
	if len(second[1].ToolCalls) != 1 || second[1].ToolCalls[0].Function.Name != "write" {
		t.Errorf("assistant tool_calls not preserved: %+v", second[1].ToolCalls)
	}
	if second[2].Name != "write" || !strings.Contains(second[2].Content, "notes.txt") {
		t.Errorf("tool message = %+v", second[2])
	}
	// Third generation sees the read tool result.
	third := gen.seen[2]
	last := third[len(third)-1]
	if last.Role != "tool" || last.Name != "read" || !strings.Contains(last.Content, "hello quoll") {
		t.Errorf("read result missing: %+v", last)
	}
	// Transcript hook saw: 2 assistant(call) + 2 tool + final assistant.
	if len(appended) != 5 {
		t.Fatalf("OnAppend called %d times: %+v", len(appended), appended)
	}
}

func TestLoopReportsSteps(t *testing.T) {
	root := t.TempDir()
	gen := &fakeGen{steps: []fakeStep{
		{text: callXML("write", "path", "notes.txt", "content", "hi")},
		{text: callXML("find", "glob", "*.txt")},
		{text: "done"},
	}}
	var steps []string
	l := newTestLoop(t, gen, root)
	l.OnStep = func(step string) { steps = append(steps, step) }
	if _, err := l.Run(context.Background(), []message{{Role: "user", Content: "go"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"Thinking", "Writing", "Thinking", "Searching", "Thinking"}
	if strings.Join(steps, "|") != strings.Join(want, "|") {
		t.Fatalf("steps = %v, want %v", steps, want)
	}
}

func TestLoopStepVerbs(t *testing.T) {
	for name, want := range map[string]string{
		"read": "Reading", "write": "Writing", "find": "Searching",
	} {
		if got := toolStep(name); got != want {
			t.Errorf("toolStep(%q) = %q, want %q", name, got, want)
		}
	}
	if got := toolStep("nope"); got != "Running" {
		t.Errorf("toolStep(unknown) = %q, want Running", got)
	}
}

func TestLoopGeneratorError(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{{err: errors.New("inference exploded")}}}
	_, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "inference exploded") {
		t.Fatalf("want generator error, got %v", err)
	}
	if !strings.Contains(err.Error(), "step 1") {
		t.Fatalf("error should name the step: %v", err)
	}
}

func TestLoopMaxStepsExhausted(t *testing.T) {
	steps := []fakeStep{}
	for i := 0; i < 3; i++ {
		steps = append(steps, fakeStep{text: callXML("read", "path", "a.txt")})
	}
	root := t.TempDir()
	writeFile(t, root, "a.txt", "x\n")
	l := newTestLoop(t, &fakeGen{steps: steps}, root)
	l.MaxSteps = 3
	_, err := l.Run(context.Background(), []message{{Role: "user", Content: "loop forever"}})
	if err == nil || !strings.Contains(err.Error(), "max-steps (3) exhausted") {
		t.Fatalf("want max-steps error, got %v", err)
	}
}

func TestLoopUnknownToolRecovers(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{
		{text: callXML("exec", "cmd", "ls")},
		{text: "recovered from unknown tool"},
	}}
	final, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), []message{{Role: "user", Content: "try exec"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "recovered from unknown tool" {
		t.Fatalf("final = %q", final.Content)
	}
	// The rejected call was fed back as a validation error, not dispatched.
	toolFeedback := gen.seen[1][len(gen.seen[1])-1]
	if toolFeedback.Role != "tool" || !strings.Contains(toolFeedback.Content, "unknown function") {
		t.Fatalf("validation feedback = %+v", toolFeedback)
	}
}

func TestLoopToolErrorIsData(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{
		{text: callXML("read", "path", "missing.txt")},
		{text: "handled the read error"},
	}}
	final, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), []message{{Role: "user", Content: "read missing"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "handled the read error" {
		t.Fatalf("final = %q", final.Content)
	}
	toolRes := gen.seen[1][len(gen.seen[1])-1].Content
	var decoded map[string]any
	if err := json.Unmarshal([]byte(toolRes), &decoded); err != nil {
		t.Fatalf("tool result is not JSON: %q", toolRes)
	}
	if _, ok := decoded["error"]; !ok {
		t.Fatalf("tool result lacks error key: %q", toolRes)
	}
}

func TestLoopMalformedCallRejectedBeforeDispatch(t *testing.T) {
	// A truncated call must be rejected before any tool executes, then fed
	// back as a validation error; the model can recover on the next step.
	gen := &fakeGen{steps: []fakeStep{
		{text: "<tool_call>\n<function=write>\n<parameter=path>\nn.txt\n"},
		{text: "recovered"},
	}}
	root := t.TempDir()
	final, err := newTestLoop(t, gen, root).Run(context.Background(), []message{{Role: "user", Content: "write"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "recovered" {
		t.Fatalf("final = %q", final.Content)
	}
	feedback := gen.seen[1][len(gen.seen[1])-1]
	if !strings.Contains(feedback.Content, "tool call rejected") {
		t.Fatalf("no parse feedback: %+v", feedback)
	}
	if _, err := os.Stat(filepath.Join(root, "n.txt")); !os.IsNotExist(err) {
		t.Fatalf("a truncated call must not be dispatched, but n.txt exists")
	}
}

func TestLoopEmptyResponse(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{{text: "   \n  "}}}
	_, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "empty response") {
		t.Fatalf("want empty-response error, got %v", err)
	}
}

func TestTranscriptRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")

	tr, err := newTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	msgs := []message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "", Reasoning: "thinking", ToolCalls: []toolCall{{ID: "c1", Type: "function"}}},
		{Role: "tool", Content: `{"path":"f"}`, ToolCallID: "c1", Name: "write"},
		{Role: "assistant", Content: "done"},
	}
	for _, m := range msgs {
		if err := tr.append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := tr.close(); err != nil {
		t.Fatal(err)
	}

	loaded, err := loadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != len(msgs) {
		t.Fatalf("loaded %d messages", len(loaded))
	}
	for i := range msgs {
		if loaded[i].Role != msgs[i].Role || loaded[i].Content != msgs[i].Content ||
			loaded[i].Reasoning != msgs[i].Reasoning ||
			loaded[i].ToolCallID != msgs[i].ToolCallID || loaded[i].Name != msgs[i].Name {
			t.Fatalf("msg %d = %+v, want %+v", i, loaded[i], msgs[i])
		}
		if len(loaded[i].ToolCalls) != len(msgs[i].ToolCalls) {
			t.Fatalf("msg %d tool_calls = %+v", i, loaded[i].ToolCalls)
		}
	}
}

func TestLoopEndToEndViaTranscript(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")
	writeFile(t, root, "b.txt", "two\n")
	gen := &fakeGen{steps: []fakeStep{
		{text: callXML("find", "glob", "*.txt", "limit", "1")},
		{text: "all done"},
	}}

	path := filepath.Join(root, "t.jsonl") // explicit -session style path
	tr, err := newTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	l := newTestLoop(t, gen, root)
	l.OnAppend = tr.append
	userMsg := message{Role: "user", Content: "list txt files"}
	if err := tr.append(userMsg); err != nil {
		t.Fatal(err)
	}
	final, err := l.Run(context.Background(), []message{userMsg})
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.close(); err != nil {
		t.Fatal(err)
	}
	if final.Content != "all done" {
		t.Fatalf("final = %q", final.Content)
	}

	loaded, err := loadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != 4 { // user, assistant(find), tool, assistant(final)
		t.Fatalf("transcript has %d lines: %+v", len(loaded), loaded)
	}
	if loaded[2].Role != "tool" || !strings.Contains(loaded[2].Content, "a.txt") {
		t.Fatalf("find result not in transcript: %+v", loaded[2])
	}
}

func TestLoopContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	// The fake ignores ctx; this checks the loop itself does not fabricate a
	// success on a cancelled context when the generator surfaces ctx.Err().
	gen := &fakeGen{steps: []fakeStep{{err: context.Canceled}}}
	_, err := newTestLoop(t, gen, t.TempDir()).Run(ctx, []message{{Role: "user", Content: "hi"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

func roles(msgs []message) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.Role
	}
	return out
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

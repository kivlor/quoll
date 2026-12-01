package main

import (
	"context"
	"strings"
	"testing"
)

func TestWorkedWriteExample(t *testing.T) {
	start := strings.Index(qwenToolInstructions, toolCallOpen)
	end := strings.Index(qwenToolInstructions[start:], toolCallClose) + start + len(toolCallClose)
	calls, err := parseToolCalls(qwenToolInstructions[start:end], toolSchemas)
	if err != nil || len(calls) != 1 {
		t.Fatalf("example: %v, %v", calls, err)
	}
	c := calls[0]
	if c.Name != "write" || c.Args["path"] != "hello.txt" || c.Args["content"] != "Hello, world!\nThis file has two lines.\n" {
		t.Fatalf("example = %+v", c)
	}
}

func TestRejectionListsValidNames(t *testing.T) {
	for _, tt := range []struct{ text, want string }{
		{callXML("file_write"), "valid functions: find, read, write"},
		{callXML("write", "file_path", "x"), "valid parameters: content, path"},
		{callXML("write", "path", "x"), "required parameters: path, content"},
	} {
		_, err := parseToolCalls(tt.text, toolSchemas)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Fatalf("want %q, got %v", tt.want, err)
		}
	}
}

func TestLoopStopsConsecutiveErrors(t *testing.T) {
	for _, tt := range []struct {
		name  string
		turns []string
		kind  string
	}{
		{"changing unknown parameters", []string{callXML("write", "file_path", "a"), callXML("write", "filename", "b"), callXML("write", "file_content", "c")}, "unknown parameter"},
		{"changing unknown functions", []string{callXML("exec"), callXML("file_write"), callXML("save")}, "unknown function"},
		{"malformed calls", []string{"<tool_call>", "<function=write>", toolCallOpen + "write>\n"}, "malformed call"},
		{"missing files", []string{callXML("read", "path", "a"), callXML("read", "path", "b"), callXML("read", "path", "c")}, "file not found"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gen := &fakeGen{}
			for _, text := range tt.turns {
				gen.steps = append(gen.steps, fakeStep{text: text})
			}
			gen.steps = append(gen.steps, fakeStep{text: "must not be generated"})
			l := newTestLoop(t, gen, t.TempDir())
			var recorded []message
			l.OnAppend = func(m message) error { recorded = append(recorded, m); return nil }
			_, err := l.Run(context.Background(), []message{{Role: "user", Content: "go"}})
			if err == nil || !strings.Contains(err.Error(), "3 consecutive errors of type "+tt.kind) {
				t.Fatalf("error = %v", err)
			}
			if gen.n != 3 {
				t.Fatalf("generated %d turns", gen.n)
			}
			if len(recorded) != 6 || recorded[5].Role != "tool" || !strings.Contains(recorded[5].Content, "error") {
				t.Fatalf("final failure not persisted: %+v", recorded)
			}
		})
	}
}

func TestLoopConsecutiveErrorResets(t *testing.T) {
	bad := callXML("write", "file_path", "x")
	for _, tt := range []struct{ name, middle string }{
		{"successful tool", callXML("find")},
		{"different error category", callXML("not_a_tool")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gen := &fakeGen{steps: []fakeStep{{text: bad}, {text: bad}, {text: tt.middle}, {text: bad}, {text: bad}, {text: "recovered"}}}
			final, err := newTestLoop(t, gen, t.TempDir()).Run(context.Background(), nil)
			if err != nil || final.Content != "recovered" {
				t.Fatalf("final = %+v, err = %v", final, err)
			}
		})
	}
}

func TestLoopStopsBeforeLaterCallsInBatch(t *testing.T) {
	gen := &fakeGen{steps: []fakeStep{{text: callXML("read", "path", "a") + callXML("read", "path", "b") + callXML("read", "path", "c") + callXML("write", "path", "not-written", "content", "bad")}}}
	root := t.TempDir()
	var results int
	l := newTestLoop(t, gen, root)
	l.OnAppend = func(m message) error {
		if m.Role == "tool" {
			results++
		}
		return nil
	}
	_, err := l.Run(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "3 consecutive") || results != 3 {
		t.Fatalf("results=%d err=%v", results, err)
	}
}

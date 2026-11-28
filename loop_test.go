package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// assistantJSON builds a canned chat-completions body.
func assistantJSON(content string, calls ...toolCall) string {
	callsJSON, _ := json.Marshal(calls)
	if len(calls) == 0 {
		return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":%s}}]}`,
			mustJSON(content))
	}
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":%s}}]}`,
		string(callsJSON))
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func call(id, name string, args any) toolCall {
	var tc toolCall
	tc.ID = id
	tc.Type = "function"
	tc.Function.Name = name
	tc.Function.Arguments = mustJSON(args)
	return tc
}

func newTestLoop(t *testing.T, srv *httptest.Server, root string) *loop {
	t.Helper()
	l := &loop{
		BaseURL:  srv.URL,
		Model:    "test-model",
		Root:     root,
		Tools:    toolSchemas,
		MaxSteps: 10,
		MaxTool:  20000,
		Backoff:  []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
		Client:   srv.Client(),
	}
	return l
}

func TestLoopDirectAnswer(t *testing.T) {
	var gotReq chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		fmt.Fprint(w, assistantJSON("done!"))
	}))
	defer srv.Close()

	l := newTestLoop(t, srv, t.TempDir())
	final, err := l.Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "done!" {
		t.Fatalf("final = %q", final.Content)
	}
	if gotReq.Model != "test-model" {
		t.Errorf("model = %q", gotReq.Model)
	}
	if len(gotReq.Tools) != 4 || gotReq.ToolChoice != "required" {
		t.Errorf("tools/tool_choice not sent: %+v %q", gotReq.Tools, gotReq.ToolChoice)
	}
	if gotReq.Messages[0].Role != "user" {
		t.Errorf("first message role = %q", gotReq.Messages[0].Role)
	}
}

func TestLoopToolCallsWriteThenRead(t *testing.T) {
	root := t.TempDir()
	responses := []string{
		assistantJSON("", call("c1", "write", map[string]string{"path": "notes.txt", "content": "hello quoll"})),
		assistantJSON("", call("c2", "read", map[string]string{"path": "notes.txt"})),
		assistantJSON("wrote and read the file"),
	}
	var requests []chatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		requests = append(requests, req)
		i := len(requests) - 1
		if i >= len(responses) {
			t.Errorf("too many requests (%d)", i+1)
			fmt.Fprint(w, assistantJSON("done"))
			return
		}
		fmt.Fprint(w, responses[i])
	}))
	defer srv.Close()

	var appended []message
	l := newTestLoop(t, srv, root)
	l.OnAppend = func(m message) { appended = append(appended, m) }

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

	if len(requests) != 3 {
		t.Fatalf("got %d requests", len(requests))
	}
	second := requests[1].Messages
	roles := []string{}
	for _, m := range second {
		roles = append(roles, m.Role)
	}
	// user, assistant(tool write), tool, then request 3 adds assistant(tool read)+tool
	if roles[0] != "user" || roles[1] != "assistant" || roles[2] != "tool" {
		t.Fatalf("roles after first turn = %v", roles)
	}
	if second[1].ToolCalls[0].ID != "c1" {
		t.Errorf("assistant tool_calls not preserved verbatim: %+v", second[1].ToolCalls)
	}
	if second[2].ToolCallID != "c1" || second[2].Name != "write" {
		t.Errorf("tool message = %+v", second[2])
	}
	if !strings.Contains(second[2].Content, `"path":"notes.txt"`) {
		t.Errorf("tool result = %q", second[2].Content)
	}

	// the read result must reach the model on turn 3
	third := requests[2].Messages
	readResult := third[len(third)-1] // last message is the read tool result
	if readResult.Role != "tool" || readResult.ToolCallID != "c2" {
		t.Fatalf("read tool message missing: %+v", readResult)
	}
	if !strings.Contains(readResult.Content, "hello quoll") {
		t.Errorf("read result = %q", readResult.Content)
	}

	// transcript hook saw everything
	if len(appended) != 5 { // 2 assistant + 2 tool + final assistant
		t.Fatalf("OnAppend called %d times: %+v", len(appended), appended)
	}
}

func TestLoopRetryOn500(t *testing.T) {
	var attempts atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"message":"upstream boom"}}`)
			return
		}
		fmt.Fprint(w, assistantJSON("recovered"))
	}))
	defer srv.Close()

	l := newTestLoop(t, srv, t.TempDir())
	final, err := l.Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "recovered" {
		t.Fatalf("final = %q", final.Content)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d", attempts.Load())
	}
}

func TestLoopRetriesExhausted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	defer srv.Close()

	l := newTestLoop(t, srv, t.TempDir())
	_, err := l.Run(context.Background(), []message{{Role: "user", Content: "hi"}})
	if err == nil {
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("error should include response body: %v", err)
	}
}

func TestLoopMaxStepsExhausted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, assistantJSON("", call("c", "read", map[string]string{"path": "a.txt"})))
	}))
	defer srv.Close()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "x\n")
	l := newTestLoop(t, srv, root)
	l.MaxSteps = 3
	_, err := l.Run(context.Background(), []message{{Role: "user", Content: "loop forever"}})
	if err == nil || !strings.Contains(err.Error(), "max-steps (3) exhausted") {
		t.Fatalf("want max-steps error, got %v", err)
	}
}

func TestLoopUnknownToolRecovers(t *testing.T) {
	responses := []string{
		assistantJSON("", call("c1", "exec", map[string]string{"cmd": "ls"})),
		assistantJSON("recovered from unknown tool"),
	}
	var toolResults []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolResults = append(toolResults, m.Content)
			}
		}
		i := len(toolResults)
		if i >= len(responses) {
			t.Errorf("too many tool results")
			fmt.Fprint(w, assistantJSON("done"))
			return
		}
		fmt.Fprint(w, responses[i])
	}))
	defer srv.Close()

	l := newTestLoop(t, srv, t.TempDir())
	final, err := l.Run(context.Background(), []message{{Role: "user", Content: "try exec"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "recovered from unknown tool" {
		t.Fatalf("final = %q", final.Content)
	}
	if len(toolResults) != 1 || !strings.Contains(toolResults[0], "unknown tool exec") {
		t.Fatalf("tool results = %q", toolResults)
	}
}

func TestLoopToolErrorIsData(t *testing.T) {
	responses := []string{
		assistantJSON("", call("c1", "read", map[string]string{"path": "missing.txt"})),
		assistantJSON("handled the read error"),
	}
	var toolResults []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		for _, m := range req.Messages {
			if m.Role == "tool" {
				toolResults = append(toolResults, m.Content)
			}
		}
		if len(toolResults) >= len(responses) {
			t.Errorf("too many tool results")
			fmt.Fprint(w, assistantJSON("done"))
			return
		}
		fmt.Fprint(w, responses[len(toolResults)])
	}))
	defer srv.Close()

	l := newTestLoop(t, srv, t.TempDir())
	final, err := l.Run(context.Background(), []message{{Role: "user", Content: "read missing"}})
	if err != nil {
		t.Fatal(err)
	}
	if final.Content != "handled the read error" {
		t.Fatalf("final = %q", final.Content)
	}
	if len(toolResults) != 1 {
		t.Fatalf("tool results = %q", toolResults)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(toolResults[0]), &decoded); err != nil {
		t.Fatalf("tool result is not JSON: %q", toolResults[0])
	}
	if _, ok := decoded["error"]; !ok {
		t.Fatalf("tool result lacks error key: %q", toolResults[0])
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
		{Role: "assistant", Content: "", ToolCalls: []toolCall{{ID: "c1", Type: "function"}}},
		{Role: "tool", Content: `{"path":"f"}`, ToolCallID: "c1", Name: "write"},
		{Role: "assistant", Content: "done"},
	}
	for _, m := range msgs {
		if err := tr.append(m); err != nil {
			t.Fatal(err)
		}
	}
	tr.close()

	loaded, err := loadTranscript(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded) != len(msgs) {
		t.Fatalf("loaded %d messages", len(loaded))
	}
	for i := range msgs {
		if loaded[i].Role != msgs[i].Role || loaded[i].Content != msgs[i].Content ||
			loaded[i].ToolCallID != msgs[i].ToolCallID || loaded[i].Name != msgs[i].Name {
			t.Fatalf("msg %d = %+v, want %+v", i, loaded[i], msgs[i])
		}
		if len(loaded[i].ToolCalls) != len(msgs[i].ToolCalls) {
			t.Fatalf("msg %d tool_calls = %+v", i, loaded[i].ToolCalls)
		}
	}
}

func TestLoopEndToEndViaTranscript(t *testing.T) {
	// Full stack: loop + transcript file + tools, as main() wires them.
	root := t.TempDir()
	responses := []string{
		assistantJSON("", call("c1", "find", map[string]string{"glob": "*.txt"})),
		assistantJSON("all done"),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		n := 0
		for _, m := range req.Messages {
			if m.Role == "tool" {
				n++
			}
		}
		if n >= len(responses) {
			fmt.Fprint(w, assistantJSON("done"))
			return
		}
		fmt.Fprint(w, responses[n])
	}))
	defer srv.Close()

	writeFile(t, root, "a.txt", "one\n")
	writeFile(t, root, "b.txt", "two\n")

	tr, err := newTranscript(filepath.Join(root, ".quoll", "t.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	l := newTestLoop(t, srv, root)
	l.OnAppend = func(m message) { _ = tr.append(m) }
	userMsg := message{Role: "user", Content: "list txt files"}
	if err := tr.append(userMsg); err != nil { // main() persists the user turn too
		t.Fatal(err)
	}
	final, err := l.Run(context.Background(), []message{userMsg})
	if err != nil {
		t.Fatal(err)
	}
	tr.close()
	if final.Content != "all done" {
		t.Fatalf("final = %q", final.Content)
	}

	loaded, err := loadTranscript(filepath.Join(root, ".quoll", "t.jsonl"))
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

package main

import (
	"context"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hybridgroup/yzma/pkg/llama"
)

// TestEngineSmoke exercises the real in-process engine. It is skipped unless
// QUOLL_TEST_LIB (llama.cpp shared libs) and QUOLL_TEST_MODEL (a Qwen3.5 GGUF)
// are set, so CI and offline unit tests never need native assets or weights.
func TestEngineSmoke(t *testing.T) {
	lib := os.Getenv("QUOLL_TEST_LIB")
	model := os.Getenv("QUOLL_TEST_MODEL")
	if lib == "" || model == "" {
		t.Skip("set QUOLL_TEST_LIB and QUOLL_TEST_MODEL to run the real engine smoke test")
	}
	eng, err := newEngine(loadConfig{LibDir: lib, ModelPath: model, GPU: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	msgs := []message{
		{Role: "system", Content: defaultPersona},
		{Role: "user", Content: "Reply with the single word OK."},
	}
	reasoning, text, err := eng.Generate(context.Background(), requestConfig{
		Thinking: false, MaxTokens: 128, Seed: 1, Tools: toolSchemas,
	}, msgs)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if reasoning != "" {
		t.Errorf("thinking off should produce no reasoning, got %q", reasoning)
	}
	if text == "" {
		t.Fatal("Generate returned an empty answer")
	}
	if !utf8.ValidString(text) {
		t.Fatalf("Generate returned invalid UTF-8: %q", text)
	}
	if strings.ContainsAny(text, "\x00") {
		t.Fatalf("Generate returned a NUL byte: %q", text)
	}
}

// TestEngineGenerateBudgetExhaustion verifies that a tiny output-token budget
// exits with an error rather than reporting normal completion (PRD-embedded §3).
func TestEngineGenerateBudgetExhaustion(t *testing.T) {
	lib := os.Getenv("QUOLL_TEST_LIB")
	model := os.Getenv("QUOLL_TEST_MODEL")
	if lib == "" || model == "" {
		t.Skip("set QUOLL_TEST_LIB and QUOLL_TEST_MODEL to run the real engine smoke test")
	}
	eng, err := newEngine(loadConfig{LibDir: lib, ModelPath: model, GPU: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	_, _, err = eng.Generate(context.Background(), requestConfig{
		Thinking: false, MaxTokens: 1, Seed: 1, Tools: toolSchemas,
	}, []message{
		{Role: "system", Content: defaultPersona},
		{Role: "user", Content: "Write a very long story about quolls."},
	})
	if err == nil {
		t.Fatal("a one-token budget should not complete normally")
	}
	if !strings.Contains(err.Error(), "generation limit") && !strings.Contains(err.Error(), "context limit") {
		t.Fatalf("want a budget error, got %v", err)
	}
}

// TestEngineSummary exercises the real backend registry: with QUOLL_TEST_LIB
// set to a llama.cpp lib dir it asserts the summary names a GPU device when
// the host has one, and always reports CPU for -gpu=false. Skipped without
// native libs, like the engine smoke tests.
func TestEngineSummary(t *testing.T) {
	lib := os.Getenv("QUOLL_TEST_LIB")
	if lib == "" {
		t.Skip("set QUOLL_TEST_LIB to run the backend-summary test")
	}
	if err := llama.Load(lib); err != nil {
		t.Fatal(err)
	}
	defer llama.Close()
	if err := llama.Init(); err != nil {
		t.Fatal(err)
	}
	if s := engineSummary(false); s != "CPU (-gpu=false)" {
		t.Fatalf("gpu=false summary = %q, want CPU (-gpu=false)", s)
	}
	s := engineSummary(true)
	t.Logf("gpu=true summary: %s", s)
	if llama.SupportsGpuOffload() && strings.HasPrefix(s, "CPU (") {
		t.Fatalf("host supports GPU offload but summary = %q", s)
	}
	if !llama.SupportsGpuOffload() && !strings.HasPrefix(s, "CPU (") {
		t.Fatalf("host lacks GPU offload but summary = %q", s)
	}
}

func TestValidateEngineAssets(t *testing.T) {
	if err := validateEngineAssets("", "m.gguf"); err == nil {
		t.Fatal("empty lib dir should fail")
	}
	if err := validateEngineAssets("/tmp/lib", ""); err == nil {
		t.Fatal("empty model path should fail")
	}
	if err := validateEngineAssets("/tmp/lib", "m.gguf"); err != nil {
		t.Fatalf("valid paths should pass: %v", err)
	}
}

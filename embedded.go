package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/hybridgroup/yzma/pkg/llama"
)

// The engine drives llama.cpp in-process through yzma (purego/libffi over
// pinned shared libraries): no cgo, no server, no subprocess, no network at
// run time. Weights and native libraries must be present on disk; missing or
// incompatible assets fail locally with a useful error (PRD-embedded §1).

const (
	engineNCtx      = 8192 // context window (tokens)
	engineMaxTokens = 2048 // default output-token budget per turn
)

type engineConfig struct {
	Thinking  bool
	MaxTokens int
	Seed      uint32
	GPU       bool
	Tools     []toolDef
}

// engine owns one model/context. All model-format knowledge lives in the
// adapter; the engine only renders, samples and decodes.
type engine struct {
	adapter   *qwenAdapter
	vocab     llama.Vocab
	model     llama.Model
	lctx      llama.Context
	maxTokens int
	seed      uint32
}

// validateEngineAssets checks that the required local assets were provided.
// A bundled release sets both; a source build requires -lib and -model. The
// actual load/compat check happens in newEngine (llama.cpp validates the GGUF).
func validateEngineAssets(libDir, modelPath string) error {
	if libDir == "" {
		return fmt.Errorf("no llama.cpp library dir: use -lib or QUOLL_LIB")
	}
	if modelPath == "" {
		return fmt.Errorf("no model checkpoint: use -model or QUOLL_MODEL")
	}
	return nil
}

// newEngine loads and validates the native runtime and GGUF checkpoint.
func newEngine(libDir, modelPath string, cfg engineConfig) (*engine, error) {
	if err := validateEngineAssets(libDir, modelPath); err != nil {
		return nil, err
	}
	if info, err := os.Stat(libDir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("llama.cpp library directory unavailable: %s", libDir)
	}
	if info, err := os.Stat(modelPath); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("model file unavailable: %s", modelPath)
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = engineMaxTokens
	}
	if err := llama.Load(libDir); err != nil {
		return nil, fmt.Errorf("load llama.cpp libraries from %s: %w", libDir, err)
	}
	llama.LogSet(llama.LogSilent())
	if err := llama.Init(); err != nil {
		llama.Close()
		return nil, fmt.Errorf("init llama: %w", err)
	}
	// One stderr line names the compute backend the run will actually use, so
	// a silent CPU fallback is visible; QUOLL_VERBOSE=1 adds llama.cpp's full
	// system report.
	fmt.Fprintf(os.Stderr, "engine: %s\n", engineSummary(cfg.GPU))
	if os.Getenv("QUOLL_VERBOSE") != "" {
		if info := llama.PrintSystemInfo(); info != "" {
			fmt.Fprint(os.Stderr, info)
		}
	}

	mp := llama.ModelDefaultParams()
	mp.NGpuLayers = 99 // GPU offload by default; llama.cpp falls back to CPU
	if !cfg.GPU {      // -gpu=false: keep every layer on the CPU
		mp.NGpuLayers = 0
	}
	model, err := llama.ModelLoadFromFile(modelPath, mp)
	if (err != nil || model == 0) && cfg.GPU {
		// A model too big for VRAM is the common failure, and llama.cpp does
		// not auto-reduce offloaded layers: retry once on the CPU rather than
		// hard-failing a run that would otherwise work.
		gerr := err
		mp.NGpuLayers = 0
		model, err = llama.ModelLoadFromFile(modelPath, mp)
		if err == nil && model != 0 {
			fmt.Fprint(os.Stderr, "engine: CPU (GPU load failed; continuing without offload)\n")
		} else if gerr != nil {
			err = gerr // report the GPU attempt's error, the more telling one
		}
	}
	if err != nil || model == 0 {
		llama.Close()
		return nil, fmt.Errorf("load model %s: %v", modelPath, err)
	}
	tmpl := llama.ModelChatTemplate(model, "")
	if !strings.Contains(tmpl, toolFnHead) || !strings.Contains(tmpl, "<tool_response>") || !strings.Contains(tmpl, chatStart) || !strings.Contains(tmpl, thinkOpen[:len(thinkOpen)-1]) {
		_ = llama.ModelFree(model)
		llama.Close()
		return nil, fmt.Errorf("model %s does not advertise the supported Qwen3.5 tool format", modelPath)
	}
	vocab := llama.ModelGetVocab(model)
	cp := llama.ContextDefaultParams()
	cp.NCtx = engineNCtx
	lctx, err := llama.InitFromModel(model, cp)
	if err != nil {
		_ = llama.ModelFree(model)
		llama.Close()
		return nil, fmt.Errorf("init model context: %w", err)
	}
	return &engine{
		adapter:   &qwenAdapter{Tools: cfg.Tools, Thinking: cfg.Thinking},
		vocab:     vocab,
		model:     model,
		lctx:      lctx,
		maxTokens: cfg.MaxTokens,
		seed:      cfg.Seed,
	}, nil
}

// engineSummary names the compute backend a run will generate on, so a
// silent fallback is visible on stderr: "Metal (Apple M4 Pro)",
// "CUDA0 (NVIDIA GeForce RTX 3060)", or "CPU (...)" when no GPU device
// exists. Call it only after llama Load + Init registered the backends.
func engineSummary(gpuRequested bool) string {
	if !gpuRequested {
		return "CPU (-gpu=false)"
	}
	if !llama.SupportsGpuOffload() {
		return "CPU (no usable GPU device)"
	}
	dev := llama.GGMLBackendDeviceByType(llama.GGMLBackendDeviceTypeGPU)
	if dev == 0 {
		dev = llama.GGMLBackendDeviceByType(llama.GGMLBackendDeviceTypeIGPU)
	}
	if dev == 0 {
		return "CPU (no usable GPU device)"
	}
	name, desc := llama.GGMLBackendDeviceName(dev), llama.GGMLBackendDeviceDescription(dev)
	if desc != "" && desc != name {
		return name + " (" + desc + ")"
	}
	return name
}

func (e *engine) Close() {
	_ = llama.Free(e.lctx)
	_ = llama.ModelFree(e.model)
	llama.Close()
}

// Generate renders msgs through the Qwen3.5 adapter and runs one inference
// pass, returning the model's reasoning (inside <think>, may be empty) and
// its answer text. Re-prefill is used each turn: the transcript is the only
// session state, which also makes resume byte-identical (PRD-embedded §4).
func (e *engine) Generate(ctx context.Context, msgs []message) (reasoning, text string, err error) {
	prompt, prefill := e.adapter.render(msgs)
	mem, err := llama.GetMemory(e.lctx)
	if err != nil {
		return "", "", fmt.Errorf("get model memory: %w", err)
	}
	if err := llama.MemoryClear(mem, true); err != nil {
		return "", "", fmt.Errorf("clear model memory: %w", err)
	}
	tokens := llama.Tokenize(e.vocab, prompt+prefill, true, true)
	budget := min(e.maxTokens, int(llama.NCtx(e.lctx))-len(tokens))
	if budget <= 0 {
		return "", "", fmt.Errorf("context limit reached: prompt is %d tokens (n_ctx %d)", len(tokens), llama.NCtx(e.lctx))
	}
	turn := 0
	for _, m := range msgs {
		if m.Role == "assistant" {
			turn++
		}
	}
	out, err := e.sample(ctx, tokens, budget, e.seed+uint32(turn))
	if err != nil {
		return "", "", err
	}
	return e.adapter.extract(out)
}

// sample decodes the prompt in batches, then generates up to budget tokens
// using the fixed, recorded sampling settings from the spike. It checks ctx
// each token so an interrupted run exits with an error (PRD-embedded §3).
func (e *engine) sample(ctx context.Context, prompt []llama.Token, budget int, seed uint32) (string, error) {
	for start := 0; start < len(prompt); {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		end := min(start+int(llama.NBatch(e.lctx)), len(prompt))
		if err := decode(e.lctx, prompt[start:end]); err != nil {
			return "", err
		}
		start = end
	}
	s := llama.SamplerChainInit(llama.SamplerChainDefaultParams())
	defer llama.SamplerFree(s)
	for _, step := range []llama.Sampler{
		llama.SamplerInitPenalties(llama.VocabNTokens(e.vocab), 64, 1, 0, 1.5),
		llama.SamplerInitTopK(20),
		llama.SamplerInitTopP(0.95, 1),
		llama.SamplerInitTemp(0.3),
		llama.SamplerInitDist(seed),
	} {
		llama.SamplerChainAdd(s, step)
	}
	var out strings.Builder
	buf := make([]byte, 256)
	for i := 0; i < budget; i++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		tok := llama.SamplerSample(s, e.lctx, -1)
		if llama.VocabIsEOG(e.vocab, tok) {
			return out.String(), nil
		}
		n := llama.TokenToPiece(e.vocab, tok, buf, 0, true)
		if n < 0 {
			buf = make([]byte, -n)
			n = llama.TokenToPiece(e.vocab, tok, buf, 0, true)
		}
		if n < 0 || int(n) > len(buf) {
			return "", fmt.Errorf("could not decode sampled token")
		}
		out.Write(buf[:n])
		if err := decode(e.lctx, []llama.Token{tok}); err != nil {
			return "", fmt.Errorf("after %d generated tokens: %w", i+1, err)
		}
	}
	return "", fmt.Errorf("generation limit reached (%d tokens, no end-of-turn token)", budget)
}

func decode(lctx llama.Context, tokens []llama.Token) error {
	status, err := llama.Decode(lctx, llama.BatchGetOne(tokens))
	if err != nil || status != 0 {
		return fmt.Errorf("decode status %d: %v", status, err)
	}
	return nil
}

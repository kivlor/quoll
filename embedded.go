package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/hybridgroup/yzma/pkg/llama"
)

// The engine drives llama.cpp in-process through yzma (purego/libffi over
// pinned shared libraries): no cgo, no server, no subprocess, no network at
// run time. Weights and native libraries must be present on disk; missing or
// incompatible assets fail locally with a useful error (PRD-embedded §1).

const (
	engineNCtx      = 8192 // context window (tokens)
	engineMaxTokens = 8192 // default output-token budget per turn (quoll-2b is tuned and evaluated at this budget)
)

// loadConfig identifies the engine a process must load: lib dir, model
// checkpoint, GPU offload and context size. It is stable for the lifetime of
// one loaded engine and keys the warm-model daemon (a different -model or
// -gpu gets its own daemon), so every field participates in the socket digest.
type loadConfig struct {
	LibDir    string
	ModelPath string
	GPU       bool
	NCtx      int // context window (tokens); 0 = engineNCtx
}

// requestConfig varies per Generate call and travels with each request: the
// daemon rebuilds the adapter and sampler chain from it, so thinking mode,
// token budget, seed and tool schemas stay client-owned (PLAN §protocol).
type requestConfig struct {
	Thinking  bool
	MaxTokens int
	Seed      uint32
	Tools     []toolDef
}

// engine owns one model/context. All model-format knowledge lives in the
// adapter, which is rebuilt per request from requestConfig; the engine only
// renders, samples and decodes.
type engine struct {
	vocab   llama.Vocab
	model   llama.Model
	lctx    llama.Context
	summary string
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

// newEngine loads and validates the native runtime and GGUF checkpoint
// once; per-request state (thinking, budget, seed, tools) arrives with each
// Generate call instead (PLAN M1).
func newEngine(lc loadConfig) (*engine, error) {
	if err := validateEngineAssets(lc.LibDir, lc.ModelPath); err != nil {
		return nil, err
	}
	if lc.NCtx <= 0 {
		lc.NCtx = engineNCtx
	}
	if info, err := os.Stat(lc.LibDir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("llama.cpp library directory unavailable: %s", lc.LibDir)
	}
	if info, err := os.Stat(lc.ModelPath); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("model file unavailable: %s", lc.ModelPath)
	}
	if err := llama.Load(lc.LibDir); err != nil {
		return nil, fmt.Errorf("load llama.cpp libraries from %s: %w", lc.LibDir, err)
	}
	llama.LogSet(llama.LogSilent())
	if err := llama.Init(); err != nil {
		llama.Close()
		return nil, fmt.Errorf("init llama: %w", err)
	}
	// The engine line is quiet by default: QUOLL_VERBOSE=1 prints it (plus
	// llama.cpp's full system report) so the compute backend is checkable
	// without appearing on every invocation's stderr. A failed GPU load below
	// still warns unconditionally — a degraded compute path is never silent.
	summary := engineSummary(lc.GPU)
	if os.Getenv("QUOLL_VERBOSE") != "" {
		fmt.Fprintf(os.Stderr, "engine: %s\n", summary)
		if info := llama.PrintSystemInfo(); info != "" {
			fmt.Fprint(os.Stderr, info)
		}
	}

	mp := llama.ModelDefaultParams()
	mp.NGpuLayers = 99 // GPU offload by default; llama.cpp falls back to CPU
	if !lc.GPU {       // -gpu=false: keep every layer on the CPU
		mp.NGpuLayers = 0
	}
	model, err := llama.ModelLoadFromFile(lc.ModelPath, mp)
	if (err != nil || model == 0) && lc.GPU {
		// A model too big for VRAM is the common failure, and llama.cpp does
		// not auto-reduce offloaded layers: retry once on the CPU rather than
		// hard-failing a run that would otherwise work.
		gerr := err
		mp.NGpuLayers = 0
		model, err = llama.ModelLoadFromFile(lc.ModelPath, mp)
		if err == nil && model != 0 {
			summary = "CPU (GPU load failed; continuing without offload)"
			fmt.Fprintf(os.Stderr, "engine: %s\n", summary)
		} else if gerr != nil {
			err = gerr // report the GPU attempt's error, the more telling one
		}
	}
	if err != nil || model == 0 {
		llama.Close()
		return nil, fmt.Errorf("load model %s: %v", lc.ModelPath, err)
	}
	tmpl := llama.ModelChatTemplate(model, "")
	if !strings.Contains(tmpl, toolFnHead) || !strings.Contains(tmpl, "<tool_response>") || !strings.Contains(tmpl, chatStart) || !strings.Contains(tmpl, thinkOpen[:len(thinkOpen)-1]) {
		_ = llama.ModelFree(model)
		llama.Close()
		return nil, fmt.Errorf("model %s does not advertise the supported Qwen3.5 tool format", lc.ModelPath)
	}
	vocab := llama.ModelGetVocab(model)
	cp := llama.ContextDefaultParams()
	cp.NCtx = uint32(lc.NCtx)
	lctx, err := llama.InitFromModel(model, cp)
	if err != nil {
		_ = llama.ModelFree(model)
		llama.Close()
		return nil, fmt.Errorf("init model context: %w", err)
	}
	return &engine{vocab: vocab, model: model, lctx: lctx, summary: summary}, nil
}

// Summary names the compute backend this engine generates on; the daemon
// reports it in the hello handshake so every client can print its engine:
// line without paying any load cost.
func (e *engine) Summary() string { return e.summary }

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
func (e *engine) Generate(ctx context.Context, rc requestConfig, msgs []message) (reasoning, text string, err error) {
	// The adapter and token budget are per-request state (PLAN M1): one warm
	// engine serves clients with different thinking modes, seeds and tools.
	adapter := &qwenAdapter{Tools: rc.Tools, Thinking: rc.Thinking}
	maxTokens := rc.MaxTokens
	if maxTokens <= 0 {
		maxTokens = engineMaxTokens
	}
	prompt, prefill := adapter.render(msgs)
	mem, err := llama.GetMemory(e.lctx)
	if err != nil {
		return "", "", fmt.Errorf("get model memory: %w", err)
	}
	if err := llama.MemoryClear(mem, true); err != nil {
		return "", "", fmt.Errorf("clear model memory: %w", err)
	}
	tokens := llama.Tokenize(e.vocab, prompt+prefill, true, true)
	budget := min(maxTokens, int(llama.NCtx(e.lctx))-len(tokens))
	if budget <= 0 {
		return "", "", fmt.Errorf("context limit reached: prompt is %d tokens (n_ctx %d)", len(tokens), llama.NCtx(e.lctx))
	}
	turn := 0
	for _, m := range msgs {
		if m.Role == "assistant" {
			turn++
		}
	}
	out, tm, err := e.sample(ctx, tokens, budget, rc.Seed+uint32(turn))
	if err != nil {
		return "", "", err
	}
	reportTiming(tm)
	return adapter.extract(out)
}

// genTiming is the per-turn prefill/decode breakdown QUOLL_TIMING=1 prints:
// prefill rate is the number to check when a warm run feels slow — the daemon
// removes the load cost, never the re-prefill (the transcript is the only
// session state, so every turn decodes the full prompt again).
type genTiming struct {
	prefillTok int
	prefill    time.Duration
	genTok     int
	gen        time.Duration
}

func reportTiming(tm genTiming) {
	if os.Getenv("QUOLL_TIMING") == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "gen: prefill %d tok in %s (%s), decode %d tok in %s (%s)\n",
		tm.prefillTok, tm.prefill, rate(tm.prefillTok, tm.prefill),
		tm.genTok, tm.gen, rate(tm.genTok, tm.gen))
}

func rate(n int, d time.Duration) string {
	if n <= 0 || d <= 0 {
		return "?"
	}
	return fmt.Sprintf("%.0f tok/s", float64(n)*float64(time.Second)/float64(d))
}

// sample decodes the prompt in batches, then generates up to budget tokens
// using the fixed, recorded sampling settings from the spike. It checks ctx
// each token so an interrupted run exits with an error (PRD-embedded §3),
// and records the prefill/decode split for QUOLL_TIMING=1.
func (e *engine) sample(ctx context.Context, prompt []llama.Token, budget int, seed uint32) (string, genTiming, error) {
	var tm genTiming
	t0 := time.Now()
	for start := 0; start < len(prompt); {
		if err := ctx.Err(); err != nil {
			return "", tm, err
		}
		end := min(start+int(llama.NBatch(e.lctx)), len(prompt))
		if err := decode(e.lctx, prompt[start:end]); err != nil {
			return "", tm, err
		}
		start = end
	}
	// Metal (and CUDA) compute is asynchronous: llama_decode only enqueues,
	// and the first logits read pays the real GPU work. Synchronize here so
	// the prefill/decode split is measured where the compute actually happens.
	if err := llama.Synchronize(e.lctx); err != nil {
		return "", tm, fmt.Errorf("synchronize: %w", err)
	}
	tm.prefillTok, tm.prefill = len(prompt), time.Since(t0)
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
	t0 = time.Now()
	for i := 0; i < budget; i++ {
		if err := ctx.Err(); err != nil {
			return "", tm, err
		}
		tok := llama.SamplerSample(s, e.lctx, -1)
		if llama.VocabIsEOG(e.vocab, tok) {
			tm.genTok, tm.gen = i+1, time.Since(t0)
			return out.String(), tm, nil
		}
		n := llama.TokenToPiece(e.vocab, tok, buf, 0, true)
		if n < 0 {
			buf = make([]byte, -n)
			n = llama.TokenToPiece(e.vocab, tok, buf, 0, true)
		}
		if n < 0 || int(n) > len(buf) {
			return "", tm, fmt.Errorf("could not decode sampled token")
		}
		out.Write(buf[:n])
		if err := decode(e.lctx, []llama.Token{tok}); err != nil {
			tm.genTok, tm.gen = i+1, time.Since(t0)
			return "", tm, fmt.Errorf("after %d generated tokens: %w", i+1, err)
		}
	}
	tm.genTok, tm.gen = budget, time.Since(t0)
	return "", tm, fmt.Errorf("generation limit reached (%d tokens, no end-of-turn token)", budget)
}

func decode(lctx llama.Context, tokens []llama.Token) error {
	status, err := llama.Decode(lctx, llama.BatchGetOne(tokens))
	if err != nil || status != 0 {
		return fmt.Errorf("decode status %d: %v", status, err)
	}
	return nil
}

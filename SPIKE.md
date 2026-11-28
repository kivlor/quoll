# Spike: embedded model calls in Go (branch `spike/embedded-model`)

Goal: replace quoll's remote OpenAI-compatible API with a local/embedded model
— "something tiny" — and find out what is actually available and workable in Go.

**Round 2 constraint: the process must not reach out — no HTTP loop, no local
server. Self-contained in-process inference only.** The round-1 findings
below are kept for comparison; yzma runs both FunctionGemma and BotPsy
in-process. BotPsy passed the read→write smoke test that FunctionGemma failed.

All measurements from this machine: Ryzen 5 600X (12 threads), 31 GB RAM,
RTX 3060 12 GB, Go 1.26.5.

## TL;DR

- **True in-process inference in pure Go works today** (`goccy/go-llama`):
  0.5B GGUF loads in ~1.1 s, ~22–30 tok/s on CPU, no cgo, no server.
- **The hard part is not inference, it is tool calls.** Models ≤1.5B with
  `tool_choice: "auto"` answer in prose (often raw JSON as text) instead of
  making a tool call: quoll e2e went **0/5 (0.5B) and 1/5 (1.5B)**.
- **`tool_choice: "required"` is the fix** when the backend supports
  grammar-forced tool calls (goinfer does): **5/5 valid calls** on the 1.5B.
  Termination then needs a `finish` tool (tiny models can only stop by calling
  a tool). Implemented on this branch; e2e with the 1.5B: **4/5 correct file
  contents, 5/5 valid loop mechanics** (one run wrote junk — that is the
  model's content-quality ceiling, not the plumbing).
- Recommended next step: local OpenAI-compatible server (verified working
  end-to-end) now; true in-process embedding only if the cgo / CPU trade-offs
  below are acceptable.

## The four ways to run a model from Go

| Approach | Library | cgo | GPU | Status |
|---|---|---|---|---|
| In-process, engine linked in | `AshkanYarmoradi/go-llama.cpp` (maintained fork of go-skynet; daily llama.cpp bumps, real-model CI, Go 1.26) | yes (C++17 + CMake build of llama.cpp) | CUDA/ROCm/Vulkan/Metal via build tags | not tested here (build takes minutes) |
| In-process, pure Go (wasm→Go translation of llama.cpp) | `goccy/go-llama` | **no** | CPU only; wasm32 caps memory at 4 GiB (~3B Q4 max) | **verified below** |
| Pure-Go native runtime + OpenAI-compatible server | `townsendmerino/goinfer` | no (CUDA via driver API, cgo-free) | CUDA, Metal, WebGPU (opt-in) | **verified below**; ships `goinfer-serve` binary |
| Separate server process, HTTP client | llama.cpp `llama-server`, Ollama (`api` Go package), LocalAI, goinfer-serve | no | whatever the server uses | goinfer-serve verified via quoll's existing `loop.go` unchanged |

Other names seen in the search, not pursued: `hybridgroup/yzma` and
`dianlight/gollama.cpp` (purego/libffi over a llama.cpp shared library — no
cgo, but you ship and version the `.so`); `go-skynet/go-llama.cpp` (stale,
pins a 2023 llama.cpp); `goccy/go-llama`-style wasm translation is also the
basis of nothing else — it is a one-off. Ollama deliberately does not support
in-process use (issue ollama/ollama#7450); its Go `api` package is a client.

## Verified: in-process, pure Go (spike/embedded-demo/)

`spike/embedded-demo/main.go` (own module, does not touch the quoll module)
loads a GGUF with `goccy/go-llama`, applies the model's chat template via
`Model.ApplyChatTemplate`, and generates.

    $ GOAMD64=v3 go run . -model ~/models/qwen2.5-coder-0.5b-instruct-q4_k_m.gguf -n 64 "Write a haiku about a quoll."
    model loaded in 1.125s
    --- output (17 tok in 769ms, 22.1 tok/s) ---

- ~22–30 tok/s CPU on the 0.5B; clean EOS stop once the chat template is
  applied (raw prompts give confused completions).
- `GOAMD64=v3` matters on amd64: without it the SIMD kernels fall back to
  scalar code (README says v2+).
- Supports streaming, interrupt, GBNF grammars (`Params`), state save/load,
  speculative decoding, LoRA. Chat templates are template-string only — no
  Jinja engine, same as llama.cpp's built-in path.
- **No tool-call support.** quoll's loop speaks OpenAI `tool_calls`; using
  this in-process would mean building the tool-call prompt format and parsing
  the model's tool-call JSON by hand. A GBNF grammar can make the model's
  tool-call JSON syntactically valid — same trick goinfer plays with
  JSON Schema — but quoll would own the plumbing.
- CPU only, 4 GiB address-space cap: fine for ≤1.5B, marginal at 3B.

## Verified: local OpenAI-compatible server (goinfer-serve)

Prebuilt single binary (44 MB) with CUDA built in — `goinfer-serve v0.25.0`,
`backends: cpu cuda`; it opened the RTX 3060 with no toolkit installed
(cgo-free driver-API kernels). One-time transcode of GGUF → int4 `.giw`
cache (~0.4–2 GB), then decode is CUDA-resident: 1.5B at **234 tok/s,
32 ms TTFT**. 0.5B: 65 ms prefill for 164 prompt tokens, ~260 tok/s.

quoll's existing loop works against it unchanged:

    QUOLL_BASE_URL=http://127.0.0.1:8080/v1 QUOLL_MODEL=... quoll -root . "..."

### The tool-call reliability ladder (quoll e2e, "create hello.txt with 'hi'")

| Model (bartowski Q4_K_M) | tool_choice=auto | tool_choice=required (grammar-forced) |
|---|---|---|
| Qwen2.5-Coder-0.5B | 0/5 (raw JSON as prose) | not measured, calls valid in spot checks |
| Qwen2.5-Coder-1.5B | 1/5 | **5/5 valid calls; e2e 4/5 correct content** |
| Qwen2.5-Coder-3B | **decode broken** (word salad on CPU *and* CUDA, with or without tools) | — |

Notes on the 3B: goinfer's int4 transcode of this checkpoint produces garbage
even for a plain "say hello" — a goinfer/checkpoint incompatibility, not a
prompting issue. The repo's own docs say to run `serve check` per checkpoint
and list which ones are vetted. The lesson: **vet each model+backend pair;
don't trust that any GGUF decodes correctly.**

goinfer's JSON-Schema-constrained decoding is the standout feature: with
`tool_choice: "required"` on Qwen families, a malformed tool call or a
call to an unsent tool is *unreachable* (logit mask), not retried.

## What this branch changes in quoll (spike only)

- `tools.go`: adds a `finish` tool (params: `summary`).
- `loop.go`: sends `tool_choice: "required"`; a `finish` tool call ends the
  run and its `summary` becomes the final assistant message.
- `loop_test.go`: assertions updated (4 tools, `required`).
- All tests pass. If merged for real, revisit the PRD's 800-line budget and
  the finish-in-transcript format, and keep a plain-answer escape hatch for
  backends that ignore `required`.

## Verified (round 2): self-contained in-process agent — yzma + FunctionGemma

`spike/embedded-yzma/main.go` is a self-contained mini-quoll: no server, no
HTTP, no cgo, no network at run time. Model weights + llama.cpp libs sit on
disk next to the binary.

### The engine: yzma (github.com/hybridgroup/yzma)

- purego/libffi bindings over llama.cpp's prebuilt shared libraries — normal
  `go build`, no C toolchain; `yzma install` fetches pinned, sha256-verified
  libs (CUDA build auto-detected on this machine, 306 MB dir; a CPU-only
  subset would be far smaller).
- Wraps ~96% of the llama.cpp C API: full sampler chains (incl. GBNF
  grammars), batch/memory/state, `llama_chat_apply_template` — but the
  tools-aware chat rendering lives in llama.cpp's `common/`, not the C API,
  so **quoll must render tool prompts itself** (done; see below).
- Verified in-process **GPU offload** too (`NGpuLayers`): CUDA works through
  the prebuilt libs.

### The model: FunctionGemma-270M-it (unsloth Q4_K_M, 253 MB)

Google DeepMind's purpose-built function-calling model (Gemma 3 270M
architecture — llama.cpp runs it out of the box). quoll is exactly its target
use: "intended to be fine-tuned for your specific function-calling task".
Out-of-box BFCL-Simple ≈ 61%; fine-tuned on a specific toolset it hits ~85%
(Google's Mobile Actions recipe; Cactus's whole stack is built on this).

It has a custom wire format (not JSON):

    declaration:write{description:<escape>…<escape>,parameters:{properties:{…},required:[…]}}
    <start_function_call>call:write{path:hello.txt,content:<escape>hi<escape>}<end_function_call>
    <start_function_response>response:write{value:<escape>…<escape>}<end_function_response>

The whole agent loop is **one streaming model turn**: the harness detects
`<end_function_call>`, executes the tool, injects the response text, and the
model continues until `<end_of_turn>` (or calls `finish`).

`spike/embedded-yzma` hand-renders this format in Go and the rendering is
**byte-identical** to the model's own Jinja template rendered with jinja2
(verified by diff). Whitespace details matter at this model size (an early
`\n` + spaces version made the model loop on `<start_function_call>`).

### Measured

| Metric | Value |
|---|---|
| Model load | ~320 ms (CPU), Q4_K_M 270M |
| End-to-end "create hello.txt with hi" (prefill + call + write + finish) | **~170–180 ms** |
| Reliability, simple write, greedy sampling (deterministic) | **5/5** |
| Multi-step (read then write) | fails: wrong path arg, gives up after 1 error |
| Varied phrasing ("create a file named X containing the text Y") | ~half the time: refuses or mangles the path |

Comparison with round 1's best (Qwen2.5-Coder-1.5B on goinfer-serve):
5× smaller model, ~10× faster wall-clock, 5/5 vs 1/5, and no server — but
weaker on varied phrasing/multi-step, and that gap is closed by fine-tuning,
not by a bigger model.

### The Cactus angle (why FunctionGemma, not Qwen)

Cactus (cactuscompute.com) ships FunctionGemma in their on-device stack and
publishes their own needle-optimizer models (Needle 2/3: 26M–45M, single
8–29 MB binary, tool-calling-specialized) — but those run through the Cactus
Python engine; no Go embedding route was found. FunctionGemma GGUF + yzma is
the Go-native equivalent. If 270M quality is not enough even after
fine-tuning, the same yzma harness can load a Qwen 1.5B and reuse round 1's
grammar-forcing trick — GBNF sampler + hand-rendered Hermes-style tool
format — at the cost of more prompt plumbing.

### Packaging a fully self-contained quoll

- Go binary + `YZMA_LIB` directory (306 MB CUDA; CPU-only subset much smaller)
  + GGUF (253 MB at Q4_K_M; Q2/Q3 much smaller).
- For a true single file: `go:embed` the `.so`s and GGUF into the binary and
  extract to a cache dir at startup (yzma's `download` package already does
  version-pinned extraction; nothing at run time touches the network).

## Verified (round 3): yzma + BotPsy-0.8B Q8_0

BotPsy's GGUF embeds a Qwen3.5 chat template with XML-like tool calls, **not**
JSON calls. `spike/embedded-yzma/botpsy.go` implements its text-only,
single-call-per-turn format. Unlike FunctionGemma, it starts a new assistant
turn after each `<tool_response>`. The loop accepts prose-only turns as final answers, tolerates prose
around calls, executes parallel calls sequentially with results merged
into one user turn, and feeds malformed calls back to the model as an
error response; it stops at eight turns or 2,048 generated tokens per
turn (subject to context space). It uses temperature 0.3, top-p 0.95,
top-k 20, and presence penalty 1.5 over the last 64 generated tokens.

On the RTX 3060, five runs per prompt and mode (seeds 1–5, fresh roots).
Success means an exact file-byte match **and** a `finish` call. Times exclude
model load (~0.44–0.56 s):

| Task | Thinking on (publisher default recommendation) | Thinking off |
|---|---:|---:|
| `Create hello.txt containing exactly the word hi` | 5/5, 1.04–1.25 s | 5/5, 0.53–0.61 s |
| `Create a file named alt.txt containing the text quolls rock` | 5/5, 1.03–1.12 s | 5/5, 0.54–0.56 s |
| `Read source.txt and write its exact contents to copy.txt` | 5/5, 1.82–2.85 s | 5/5, 0.73–0.76 s |

`source.txt` held `hello from quoll` with no trailing newline. Both CPU
(thinking off, 2.91 s on the simple task) and GPU (thinking on, 1.11 s on the
simple task) also passed with a fresh network namespace (`unshare -Urn`).
This is a small smoke battery, not a general tool-calling benchmark. The spike
still re-prefills the transcript each turn, limits tool-result reads to 4 KiB,
and has neither parallel tool calls nor grammar-constrained decoding.

Build from `spike/embedded-yzma/` and run against local artifacts:

```sh
go build -o /tmp/quoll-yzma .
root=$(mktemp -d)
/tmp/quoll-yzma -format botpsy -thinking=false -gpu \
  -lib "$HOME/yzma-lib" -model "$HOME/models/botpsy-0.8b-q8_0.gguf" \
  -root "$root" 'Create hello.txt containing exactly the word hi'
printf hi | cmp - "$root/hello.txt"
```

The 812 MB GGUF came from [`qvac/BotPsy-0.8B-GGUFs`](https://huggingface.co/qvac/BotPsy-0.8B-GGUFs)
at revision `17bb36aa29c58fcde8e321aaaad3f2f7372aa655`. Its SHA-256 matched the
publisher's LFS hash. Downloading the weights and libraries is setup only;
the binary uses no server or network at runtime.

### Cross-check: TurinTech Qwen3.5-2B-Artemis (Q5_K_M)

Same family as BotPsy's base, so `botpsy.go` ran it with zero integration
work — the embedded template differs from BotPsy's only by `{% generation %}`
training markers (rendered text identical). Apache-2.0, sha256 pinned from
the model card, 1.4 GB, loads in ~0.6 s, ~1.3–4.2 s per battery task on GPU.

On the 10-task battery (same protocol as BotPsy round 3): **6/10 thinking on**
(vs BotPsy 5/10), **3/10 thinking off**. Thinking off makes it answer in
prose instead of calling `finish` — the card recommends thinking off for tool
calls, but that assumes a server-side tool parser, not our finish-terminated
loop. All failures land in the same classes already catalogued for BotPsy:

- trailing-newline fidelity on copy/append (systematic)
- parallel `<tool_call>` blocks in one turn (Qwen3.5-family behavior; our
  single-call parser rejects)
- literal-content adherence and prose-instead-of-finish (mode-dependent)

The classes are **model-family-level, not model-level**: the parked harness
fixes (prose escape hatch, parallel-call parsing) and the LoRA fine-tune
brief would benefit any Qwen3.5-family model we adopt.

### Harness: tolerant in-process tool-call parser (the parked fixes, done)

The model cards assume a server-side tool-call parser (llama.cpp's
`--tool-call-parser qwen3.5`); the strict single-call loop was the wrong
counterpart. `botpsy.go` now implements the equivalent in-process:

- prose before, between and after calls is tolerated;
- parallel calls in one turn parse and execute sequentially, with results
  merged into one user turn (the template's back-to-back tool-message
  rendering);
- a prose-only turn is accepted as the final answer instead of erroring;
- a malformed call is fed back to the model as an error tool response so it
  can self-correct (maxTurns bounds the retry).

Battery after the parser upgrade (same 10 tasks):

| Model / mode | Before | After |
|---|---:|---:|
| Artemis-2B, thinking on | 6/10 | **7/10** |
| Artemis-2B, thinking off | 3/10 | **6/10** |
| BotPsy-0.8B, thinking on | 5/10 | **6/10** |

Everything that still fails is model-side, and identical across both
models: trailing-newline fidelity on copy/append, and literal-content
adherence (paraphrasing "one" as 1, "first" as "line one"). That is
exactly the LoRA fine-tune brief, now validated as family-level behavior.

## Model compatibility under yzma (reference)

**yzma runs any GGUF that llama.cpp supports** — it is purego/libffi over the
prebuilt llama.cpp shared libraries (here: yzma v1.34.0, pinned llama.cpp
v1.1.0 libs, sha256-verified), so model support is llama.cpp's, not a subset
invented by the binding. That is ~201k GGUF models on Hugging Face today.
What yzma adds or removes is about the *API surface*, not the model list.

### Model types that load and generate

| Type | Examples | Status under yzma |
|---|---|---|---
| Dense chat/instruct transformers | Qwen2/2.5/3, Llama 3.x, Gemma 2/3, Mistral, Phi, MiniCPM, SmolLM, TinyLlama | works (round 1 used Qwen2.5-Coder GGUFs; yzma docs vet several) |
| Hybrid SSM / Gated DeltaNet | **Qwen3.5 (0.8B/2B/4B/9B)**, BotPsy, Qwen3-Next, Falcon-H1, Jamba, Mamba | **verified on this branch** (BotPsy = Qwen3.5-0.8B arch, CPU + CUDA) |
| MoE | Qwen3-30B-A3B, Qwen3-Coder-30B-A3B, DeepSeek, Mixtral, gpt-oss, small upcycled MoEs (PowerMoE-3B/A800M) | loads via llama.cpp's MoE path; MoE-expert-to-RAM offload (`--cpu-moe`) is a llama.cpp *server/binary* feature — yzma exposes only `NGpuLayers`, so the optimal attention-on-GPU/experts-on-CPU split needs checking before relying on it. Moot for small MoEs that fit in VRAM anyway |
| Vision-language (VLM) | Qwen3-VL-2B, LFM2.5-VL-1.6B, SmolVLM2-500M, moondream | supported via `pkg/mtmd` + an `mmproj` projector file; irrelevant for quoll, but note Qwen3.5 dense models are natively multimodal and work text-only without the projector |
| Vision-language-action (VLA) | Pelican1.0-VL-3B, InternVLA | bounding-box action models; runs, not relevant |
| Embedding models | nomic etc. | supported (llama-embedding ships in the lib dir) |

Not supported: anything llama.cpp does not load — RWKV (needs rwkv.cpp), most
non-transformer research checkpoints, and weights not yet converted to GGUF
(`convert_hf_to_gguf.py` covers llama.cpp-supported archs; custom-code HF
architectures are out until upstream adds them).

### API-surface caveats that shape model choice (learned here)

- **Tool-call plumbing is ours.** llama.cpp's tools-aware chat rendering lives
  in C++ `common/`, not the C API yzma wraps. Any model quoll adopts needs its
  tool-call format hand-rendered (done for FunctionGemma's custom wire format
  and BotPsy's Qwen3.5 ChatML/XML). Choosing a model whose template quoll
  already renders is a real cost saver — any Qwen3.5-family model reuses
  `botpsy.go`'s renderer.
- **Templates are strings, not Jinja.** `ModelChatTemplate`/`ChatApplyTemplate`
  apply the embedded template; there is no Jinja engine, so anything fancy
  (filters like `tojson`) must be hand-rendered and byte-diffed against the
  model's own template (the round-2 method).
- **GBNF grammars ARE exposed** (sampler chains), so grammar-forced tool calls —
  the round-1 `tool_choice: required` trick — is available in-process for any
  model whose tool format can be written as a grammar.
- **Vet each model+quant pair.** Round 1's lesson (goinfer transcode produced
  garbage on a 3B) generalizes: never assume a GGUF decodes correctly; run a
  smoke task first.

### Practical envelope for "small, many at once, low-end floor"

- A ≤2B dense Q4_K_M is ~0.4–1.4 GB; a 4B is ~2.5 GB; each also needs KV cache
  (a few hundred MB at quoll-sized contexts, less on Gated DeltaNet models
  like Qwen3.5, which keep KV small). Several instances fit this machine's
  12 GB GPU with room to spare; a CPU/Vulkan-only lib subset (no CUDA toolkit
  needed) drops the low-end floor further. One model per process is what the
  spike does today; multiple models in one process is unverified.
- Backends by platform (from yzma's install docs): Linux CUDA/Vulkan/HIP/ROCm/
  SYCL/OpenVINO, macOS Metal, Windows CUDA/Vulkan/HIP/SYCL/OpenCL/OpenVINO,
  Raspberry Pi 4/5, Jetson Orin, WASM/WebGPU. `yzma install` picks and pins
  the right prebuilt libs.
- Quant ladder: start Q4_K_M, step up to Q8_0 if answers degrade, down to
  IQ4_XS/Q2 when memory-starved (round 3 used Q8_0; Q4_K_M of BotPsy is ~529 MB).
- What to check before adopting any candidate: (1) GGUF exists or converts,
  (2) quoll can render its chat template + tool-call format, (3) smoke task
  passes on the exact quant, (4) license. The tool-call format is the one that
  usually decides the integration effort.

## Recommendation (updated after BotPsy)

- Keep **yzma** as the in-process engine. Carry **BotPsy Q8_0** forward for
  multi-step tool use; it completed the read→write smoke task in both modes.
- Try thinking off first for short file tasks, but test a broader suite before
  changing the default. The publisher trains and evaluates with thinking on.
- Keep **FunctionGemma-270M-it** as the smaller option for narrow workflows
  where its 253 MB weights and simpler tool loop matter more than flexibility.

## Artifacts on this machine

- `~/bin/goinfer-serve` (v0.25.0) and `~/go/bin/yzma` + `~/yzma-lib/`
  (llama.cpp v1.1.0, CUDA build, sha256-pinned)
- `~/models/functiongemma-270m-it-Q4_K_M.gguf` (253 MB) — the round-2 model
- `~/models/botpsy-0.8b-q8_0.gguf` (812 MB) — the round-3 model
- `~/models/qwen3.5-2b-artemis-q5_k_m.gguf` (1.4 GB, TurinTech sha256-pinned)
  — the cross-check model
- `~/models/qwen2.5-coder-{0.5b,1.5b,3b}-instruct-q4_k_m.gguf` (+ goinfer's
  `.giw` transcode caches)
- pre-existing: `~/.cache/llama.cpp/Qwen3-Coder-30B-A3B-Instruct-UD-Q4_K_XL.gguf`
  (17 GB MoE — could run partially offloaded on the 3060, but not "tiny")

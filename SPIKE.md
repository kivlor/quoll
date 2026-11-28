# Spike: embedded model calls in Go (branch `spike/embedded-model`)

Goal: replace quoll's remote OpenAI-compatible API with a local/embedded model
— "something tiny" — and find out what is actually available and workable in Go.

**Round 2 constraint: the process must not reach out — no HTTP loop, no local
server. Self-contained in-process inference only.** The round-1 findings
below are kept for comparison; the self-contained route is yzma +
FunctionGemma, verified in round 2 (see the last two sections).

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

## Recommendation (updated for the no-network constraint)

1. **Route**: yzma (purego over llama.cpp) as the in-process engine.
2. **Model**: FunctionGemma-270M-it for the tool loop — self-contained,
   deterministic, ~170 ms agent turns on CPU. quoll owns the FunctionGemma
   wire-format rendering (spike code is a working reference).
3. **Reliability plan**: the 270M is reliable only on the exact task shapes it
   was trained for — budget a fine-tune on quoll's four tools (find/read/
   write/finish) with Google's published recipe before treating it as
   production-ready; until then expect BFCL-Simple-class quality (~60% on
   varied phrasing, ~100% on templated/repeated tasks).
4. **Escape hatch**: same harness, bigger GGUF (Qwen 1.5B–7B) if fine-tuning
   is off the table; grammar-sampler forcing replaces goinfer's
   `tool_choice: required` in-process.

## Artifacts on this machine

- `~/bin/goinfer-serve` (v0.25.0) and `~/go/bin/yzma` + `~/yzma-lib/`
  (llama.cpp v1.1.0, CUDA build, sha256-pinned)
- `~/models/functiongemma-270m-it-Q4_K_M.gguf` (253 MB) — the round-2 model
- `~/models/qwen2.5-coder-{0.5b,1.5b,3b}-instruct-q4_k_m.gguf` (+ goinfer's
  `.giw` transcode caches)
- pre-existing: `~/.cache/llama.cpp/Qwen3-Coder-30B-A3B-Instruct-UD-Q4_K_XL.gguf`
  (17 GB MoE — could run partially offloaded on the 3060, but not "tiny")

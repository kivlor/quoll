# Spike: embedded model calls in Go (branch `spike/embedded-model`)

Goal: replace quoll's remote OpenAI-compatible API with a local/embedded model
— "something tiny" — and find out what is actually available and workable in Go.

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

## Recommendation

1. **Now:** run a local OpenAI-compatible server and keep quoll's HTTP loop.
   goinfer-serve is verified end-to-end on this machine (CUDA, fast, grammar
   tool calls); llama.cpp `llama-server` is the more conservative
   every-GGUF-works alternative (not installed here today — would need a
   build or release download to test).
2. **Model size:** 1.5B is the practical floor for quoll's tool loop; 0.5B is
   unusable, 1.5B is right at the edge (≈80% content correctness). A 7B Q4
   (~4.7 GB) fits entirely in this GPU's 12 GB and is the size class
   goinfer's own docs measured as agent-capable. "Tiny" should probably mean
   "fits on the 3060", not "0.5B".
3. **True in-process embedding** is only worth it if quoll must ship as one
   self-contained binary with no daemon: cgo route (`AshkanYarmoradi/
   go-llama.cpp`) for GPU, `goccy/go-llama` for pure-Go CPU with ≤1.5B, and
   in both cases quoll must own tool-call prompting/parsing (GBNF grammar to
   keep the JSON valid).

## Artifacts on this machine

- `~/bin/goinfer-serve` (v0.25.0)
- `~/models/qwen2.5-coder-{0.5b,1.5b,3b}-instruct-q4_k_m.gguf` (+ goinfer's
  `.giw` transcode caches)
- pre-existing: `~/.cache/llama.cpp/Qwen3-Coder-30B-A3B-Instruct-UD-Q4_K_XL.gguf`
  (17 GB MoE — could run partially offloaded on the 3060, but not "tiny")

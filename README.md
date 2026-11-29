<p align="center">
  <img src="assets/banner.png" alt="quoll" width="800">
</p>

# quoll

A self-contained coding agent in Go: one binary, three tools (`find`, `read`,
`write`), an embedded local model, and no server. The `quoll` process loads a
Qwen3.5-family GGUF, generates a turn in-process (yzma/llama.cpp via purego,
no cgo, no network), executes any tool calls, and feeds the results back until
it answers — jailed inside one root directory.

## Install

The CLI resolves the llama.cpp lib dir in this order: the `-lib` flag,
`QUOLL_LIB` / `YZMA_LIB` env vars, `lib/` beside the executable, then libs
embedded in the binary itself, extracted to
`~/.cache/quoll/lib-<manifest-digest>` and SHA-256-verified on first run.
The model still comes from `-model` / `QUOLL_MODEL` / `model.gguf` beside
the executable.

For a source build you need Go 1.26+, a llama.cpp v1.1.0 CUDA lib dir
(`yzma install --lib ./lib --processor cuda-13`), and a compatible
Qwen3.5-family GGUF locally:

    make build            # self-contained binary, embedded CPU+CUDA libs (~300M)

Hosts with the NVIDIA driver and CUDA 13 runtime (`libcudart.so.13`,
`libcublas`) offload with `-gpu`; everyone else runs CPU-only from the same
binary.

## Usage

    quoll -lib ./lib -model ./model.gguf -root . \
        "find the TODO comments in *.go files and collect them into TODOS.md"

The model path and library dir can also come from `QUOLL_MODEL` / `QUOLL_LIB`
(or `YZMA_LIB`). Flags: `-root`, `-lib`, `-model`, `-max-steps`, `-max-tool`,
`-max-tokens`, `-session`, `-thinking`, `-seed`, `-gpu`, `-version`. Prompt
comes from the trailing arguments or stdin (heredoc-friendly).

Each run is saved as JSONL under `.quoll/`; resume with `-session <file>`, and
running with `-session <file>` and no prompt replays the last answer.
`read` returns raw text, preserving line endings and surrounding whitespace.
Check the resulting files: normal completion does not verify the model’s claims.

## Adapter

All Qwen3.5-family wire-format knowledge (ChatML turns, `<think>` reasoning,
XML tool calls) lives in `adapter.go`. The same adapter and executable run any
checkpoint whose format matches this family subset — e.g. BotPsy-0.8B and
Qwen3.5-2B-Artemis — without code changes. Model-format details stay out of
the tool implementations and the transcript schema. See `embedded.go` for the
in-process engine and `loop.go` for the turn/tool loop.

## Build & test

    make test       # offline unit tests (fake generator; no model needed)
    make lint       # go vet + gofmt
    go test -race -count=1 ./...   # race detector needs CGO_ENABLED=1

An engine smoke test gated on `QUOLL_TEST_LIB` + `QUOLL_TEST_MODEL` loads a
real checkpoint; model-driven acceptance tasks are described in the release
gate of PRD-embedded.md.

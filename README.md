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

macOS (Apple Silicon) or Linux (amd64), one curl:

    curl -fsSL https://raw.githubusercontent.com/kivlor/quoll/main/scripts/install.sh | sh

That drops a single ~300 MB binary in `~/.local/bin` — the llama.cpp shared
libraries (CPU backends, plus CUDA on Linux / Metal on macOS) are embedded in
it and extract to `~/.cache/quoll/lib-<digest>` on first run, SHA-256-verified.
`QUOLL_BINDIR` and `QUOLL_VERSION` override the install dir and release tag.
Prefer a tarball? Grab `quoll-<os>-<arch>.tar.gz` from
[releases](https://github.com/kivlor/quoll/releases).

You also need a model: download a Qwen3.5-family GGUF checkpoint (e.g.
BotPsy-0.8B or Qwen3.5-2B-Artemis) and pass it with `-model`. The CLI checks
the chat template and rejects checkpoints outside the supported family.

## Usage

    quoll -model ./model.gguf -root . \
        "find the TODO comments in *.go files and collect them into TODOS.md"

Flags: `-root`, `-lib`, `-model`, `-max-steps`, `-max-tool`, `-max-tokens`,
`-session`, `-thinking`, `-seed`, `-gpu`, `-version`. Prompt comes from the
trailing arguments or stdin (heredoc-friendly). The model path can also come
from `QUOLL_MODEL`.

GPU offloading: `-gpu` uses CUDA 13 on Linux hosts with an NVIDIA driver
(`libcudart.so.13`, `libcublas`) and Metal on macOS. Everyone else — or any
host without the matching runtime — runs CPU-only from the same binary.

Each run is saved as JSONL under `.quoll/`; resume with `-session <file>`, and
running with `-session <file>` and no prompt replays the last answer.
`read` returns raw text, preserving line endings and surrounding whitespace.
Check the resulting files: normal completion does not verify the model's claims.

## How it works

The CLI resolves the llama.cpp lib dir in this order: the `-lib` flag,
`QUOLL_LIB` / `YZMA_LIB` env vars, `lib/` beside the executable, then libs
embedded in the binary itself. The model resolves via `-model` / `QUOLL_MODEL`
/ `model.gguf` beside the executable.

All Qwen3.5-family wire-format knowledge (ChatML turns, `<think>` reasoning,
XML tool calls) lives in `adapter.go`. The same adapter and executable run any
checkpoint whose format matches this family subset — e.g. BotPsy-0.8B and
Qwen3.5-2B-Artemis — without code changes. Model-format details stay out of
the tool implementations and the transcript schema. See `embedded.go` for the
in-process engine and `loop.go` for the turn/tool loop.

## Build from source

Go 1.26+, a llama.cpp lib dir from yzma (`go install
github.com/hybridgroup/yzma@latest`), and a compatible GGUF locally:

    yzma install --lib ./lib --processor cuda-13   # linux/amd64
    yzma install --lib ./lib --processor metal     # darwin/arm64
    make build                                     # self-contained binary in dist/

Tag pushes (`v*`) run `.github/workflows/release.yml`, which builds both
platforms and publishes release tarballs.

## Build & test

    make test       # offline unit tests (fake generator; no model needed)
    make lint       # go vet + gofmt
    go test -race -count=1 ./...   # race detector needs CGO_ENABLED=1

An engine smoke test gated on `QUOLL_TEST_LIB` + `QUOLL_TEST_MODEL` loads a
real checkpoint; model-driven acceptance tasks are described in the release
gate of PRD-embedded.md.

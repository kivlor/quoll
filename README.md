<p align="center">
  <img src="assets/banner.png" alt="quoll" width="800">
</p>

# quoll

A self-contained coding agent in Go: one binary, three tools (`find`, `read`,
`write`), an embedded local model, and no network. A tiny local daemon keeps
the loaded model warm between runs (idle exit, auto-respawn). The `quoll`
process loads a
Qwen3.5-family GGUF — by default quoll-2b, its own fine-tuned checkpoint for
the jailed tool loop — generates a turn in-process (yzma/llama.cpp via purego,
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

You also need a model, and quoll fetches one for you: on first run it offers
the default checkpoint — [quoll-2b](https://huggingface.co/kivlor/quoll-2b)
(Q4_K_M, ~1.3 GB), a Qwen3.5-2B fine-tune trained on graded quoll tool-loop
trajectories — into `~/.quoll/models/`, and every later run uses it
automatically. Prefer your own Qwen3.5-family GGUF (e.g. BotPsy-0.8B or
Qwen3.5-2B-Artemis)? Pass
it with `-model`. The CLI checks the chat template and rejects checkpoints
outside the supported family.

## Usage

    quoll -model ./model.gguf -root . \
        "find the TODO comments in *.go files and collect them into TODOS.md"

Flags: `-root`, `-lib`, `-model`, `-max-steps`, `-max-tool`, `-max-tokens`,
`-session`, `-thinking`, `-seed`, `-gpu`, `-daemon-idle`, `-no-daemon`,
`-serve`, `-version`. Thinking mode is off by default: the quoll-2b
checkpoint is tuned for non-thinking mode, so `-thinking` exists to turn it
back on (or to run other Qwen3.5-family checkpoints that benefit from it).
Prompt comes from the
trailing arguments or stdin (heredoc-friendly); with neither, quoll exits
with an error instead of waiting for you to type one at a terminal. The
model path can also come from `QUOLL_MODEL`.

A small spinner on terminal stderr shows that quoll is working while the model
loads and runs. It clears before the answer or an error; redirected stderr and
`TERM=dumb` stay quiet, and stdout contains only the answer.

To prevent retry loops, a run stops after three consecutive tool-call errors
of the same category, even if the bad names or paths change. A successful tool
call resets the counter; a different error category starts a new streak.
The final error is saved to the session before stopping. `-max-steps` remains
an overall limit, including runs with alternating error categories.

Runs without a model: interactive ones offer the default download, while
non-interactive ones exit with the exact pre-install command instead of a
prompt. Set `QUOLL_AUTO_MODEL=1` to let quoll download the default without
asking, and `QUOLL_MODEL_URL` to point it at a different checkpoint or quant.

GPU offloading is the default: quoll offloads every model layer to the GPU —
Metal on macOS, CUDA 13 on Linux hosts with an NVIDIA driver
(`libcudart.so.13`, `libcublas`). A host without a usable device — or a model
too big for its VRAM — falls back to CPU automatically, and `-gpu=false`
forces CPU-only. The engine line is quiet by default: `QUOLL_VERBOSE=1`
prints it (e.g. `engine: Metal (Apple M4 Pro)`) together with llama.cpp's
full system report, so the compute backend is checkable without cluttering
every run. A failed GPU model load still warns unconditionally — a
degraded compute path is never silent. Set `QUOLL_TIMING=1` for a per-turn
prefill/decode token-rate line — with the daemon it is appended to
`~/.quoll/daemon-<digest>.log`.

## Warm model daemon

Loading ~1.3 GB of weights into llama.cpp dominates time-to-first-token, so a
normal run no longer pays it: it connects to a warm-model daemon that stays
resident between invocations and shares one loaded engine across every
`quoll` call. The first run spawns it detached
(`~/.quoll/daemon-<digest>.sock`, the digest covering lib dir, model, GPU and
context size — a different `-model` or `-gpu` gets its own daemon), the run
proceeds over that socket, and the daemon exits by itself after 10 minutes
idle. Parallel quolls with the same model queue on the one engine instead of
each pinning their own copy of the weights. The daemon is a stateless
text-in/text-out service: tools, the jail and the transcript never leave the
client process.

If the daemon cannot be spawned or dialed — a crashed daemon, a failed
spawn, a 30 s readiness timeout — the run falls back to loading the engine
in-process, exactly as before, and the next run respawns it. A version
mismatch (a leftover daemon from an older quoll) is retired automatically:
the client SIGTERMs it, the daemon unlinks its socket, and a fresh one takes
over.

Opt out with `-no-daemon` or `QUOLL_DAEMON=0` to load the model in-process
every run. `-daemon-idle` / `QUOLL_DAEMON_IDLE` tune the idle timeout (e.g.
`-daemon-idle 1h`), and `~/.quoll/daemon-<digest>.log` collects the daemon's
output. Ctrl-C during a run cancels the in-flight generation on the daemon
too, not just the client. `quoll -serve` runs the daemon role directly —
normally you never need it.

Each run is saved as JSONL under `~/.quoll/sessions/`, named
`<workspace>-<timestamp>-<pid>.jsonl` so runs from different projects stay
tellable apart; resume with `-session <file>`, and running with
`-session <file>` and no prompt replays the last answer.
`read` returns raw text, preserving line endings and surrounding whitespace.
Check the resulting files: normal completion does not verify the model's claims.

## How it works

The CLI resolves the llama.cpp lib dir in this order: the `-lib` flag,
`QUOLL_LIB` / `YZMA_LIB` env vars, `lib/` beside the executable, then libs
embedded in the binary itself. The model resolves via `-model` / `QUOLL_MODEL`
/ `model.gguf` beside the executable, then the default cached in
`~/.quoll/models/`, downloaded on demand — interactive runs ask first; the
download streams to a `.part` file, gets GGUF-magic-checked, and is published
by an atomic rename, so a partial download is never used.

All Qwen3.5-family wire-format knowledge (ChatML turns, `<think>` reasoning,
XML tool calls) lives in `adapter.go`. The same adapter and executable run any
checkpoint whose format matches this family subset — e.g. BotPsy-0.8B and
Qwen3.5-2B-Artemis — without code changes. Model-format details stay out of
the tool implementations and the transcript schema. See `embedded.go` for the
in-process engine, `loop.go` for the turn/tool loop, and `daemon.go` /
`rpc.go` / `spawn.go` for the warm-model daemon.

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

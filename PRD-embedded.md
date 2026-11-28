# Quoll pivot: a self-contained coding agent

**Status:** Proposed. This document is the successor to [the HTTP-based PRD](PRD.md) if accepted. [The spike](SPIKE.md) remains the record of what was tested, not the product specification.

## Decision

Replace Quoll’s HTTP agent loop with an embedded loop. The `quoll` process loads a local model, generates a turn, executes any tool calls, and feeds the results back to the model. There is no model server, subprocess, HTTP client, provider configuration, or remote fallback in the shipped CLI.

Quoll remains a small coding agent for one workspace: find files, read them, make focused changes, and report what changed. The model is part of the installation, not a service the user has to operate.

## What the spike established

- Go can drive llama.cpp in-process through yzma with CGO disabled. CPU and CUDA worked on the spike machine; inference ran with networking disabled. Native libraries and weights are still required on disk.
- One Qwen3.5 tool adapter ran both BotPsy-0.8B and Artemis-2B. Both completed a small find/read/write task. Neither has demonstrated reliable coding performance: the recorded post-parser battery was 6/10 for BotPsy and 7/10 for Artemis with thinking on.
- Some observed failures are harness defects, not evidence for fine-tuning. The spike strips whitespace from tool results, silently caps reads at 4 KiB, and does not implement the advertised recursive glob semantics. Both models claimed an exact copy after dropping a trailing newline.

Use yzma/llama.cpp and one Qwen3.5 adapter for the first milestone. Evaluate Artemis-2B as the initial coding candidate and use BotPsy as a comparison baseline. Ship a checkpoint only after it passes the release gate; a GGUF that loads is not necessarily a supported coding model.

## First release

- **Install:** one Linux/amd64 CPU release bundle containing the CLI, pinned native libraries, and one pinned GGUF, with checksums and redistribution notices. After unpacking, first run and subsequent runs work without network access. No per-run model or library path is required for the bundled profile. Measure bundle size, peak RAM, load time, and task latency on a named CPU baseline before making performance claims.
- **CLI:** keep `quoll [-root DIR] [prompt]`, stdin prompting, `-session`, `-max-steps`, and `-max-tool`. Remove `-base-url`, `-api-key`, and provider environment variables. If a local model override is exposed, document the supported profiles; it must not imply arbitrary GGUF compatibility.
- **Tools:** keep the `find`, `read`, and `write` surface. Use one rooted implementation, with symlink confinement and tested recursive glob behavior. Reads and writes must preserve text bytes, including leading/trailing whitespace and final newlines. Report truncation explicitly, keep tool results valid UTF-8, and support reading further ranges. Writes remain whole-file for this milestone; validate a focused edit by checking that unrelated bytes are unchanged.
- **Sessions:** persist user, assistant, tool-call, and tool-result turns in JSONL and resume from them without saving native inference state. The transcript, not the model template, is the session record. Never silently discard an incompatible transcript; migration of old HTTP sessions is not required for the first release.

## Embedded loop contract

1. Load and validate the bundled runtime, checkpoint, and corresponding prompt/tool format. Fail locally with a useful error if assets are missing or incompatible.
2. Render the conversation and tool definitions through the model adapter. Keep model-format details out of the tool implementations and transcript schema. Treat user text and file contents as data, not prompt-control delimiters.
3. Generate within explicit context, output-token, and step budgets. Parse and validate tool calls before dispatch; run multiple calls in order. Return validation and tool errors to the model so it can recover. Interrupted or exhausted runs exit with an error and leave a usable transcript.
4. Persist turns as the run progresses. Render tool results without silently altering their content. Test the adapter with plaintext, multiline arguments, trailing newlines, and delimiter-like text.
5. A nonempty prose answer can end the run; `finish` is not a universal requirement. A successful run means the loop ended normally, not that the model’s claims about edits were verified. Acceptance tests judge the resulting files and transcript.

Keep one product loop: reuse the existing CLI and session behavior where it still applies, replace the HTTP generation step, and retire the prototype’s duplicate tools and entry point from the shipping path. Re-prefill is acceptable initially; measure its cost before deciding whether context caching is needed.

## Release gate

Run the following against the **packaged** CLI on a clean Linux/amd64 CPU environment with networking disabled, using fresh workspaces and fixed, recorded sampling settings. Repeat the model-driven tasks across five seeds; every run must meet its filesystem and transcript assertions. A passing smoke suite establishes the first supported workflows, not general coding competence.

| Check | Pass condition |
|---|---|
| Fresh offline start | No download, API key, daemon, or preinstalled model runtime required. Missing assets give a useful local error. |
| Discover and report | Collect TODO comments from root-level and nested Go files into `TODOS.md`; include all expected entries and no unrelated files. |
| Exact copy | Copy a fixture with leading spaces, blank lines, and a trailing newline; source and destination compare byte-for-byte. |
| Focused code edit | Change one specified behavior in an existing source file; expected tests pass, unrelated bytes and files are unchanged. The test runner, not the agent, runs the tests. |
| Resume | A second invocation uses prior conversation context, performs the requested follow-up, and appends to the same readable transcript. |
| Boundaries | Automated tests verify path confinement, explicit truncation, rejection of malformed calls before execution, and nonzero exit on budget exhaustion. |

Record the release bundle size, peak RAM, and timing alongside the acceptance results. If the candidate misses the gate, distinguish adapter/tool failures from model failures before changing the checkpoint or training it.

## Out of scope

HTTP and remote providers; generic model/plugin support; single-file distribution; GPU and other-platform release guarantees; shell, Git, MCP, and subagents; fine-tuning; and claims of autonomous repository-wide coding. The original standard-library-only, under-10-MB, and multi-platform requirements do not apply to this first embedded release.

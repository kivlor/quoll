# PRD: quoll — a minimal agent harness in Go

## Summary

quoll is a single-binary agent harness that can find, read, and write files
using an LLM with tool calling. It speaks the OpenAI-compatible chat
completions API, keeps an in-memory loop, and ends when the model stops
calling tools. Think "pi's little sibling": one file of loop, three tools,
no dependencies.

## Goals

- One static binary, no third-party Go dependencies (standard library only).
- Agent loop: user prompt → model → tool calls → tool results → model → …
  until the model replies without tool calls.
- Exactly three tools: `find`, `read`, `write`.
- Works against any OpenAI-compatible endpoint (vLLM, llama.cpp server,
  LM Studio, OpenRouter, OpenAI).
- Rooted: all file access is jailed under one root directory.
- Session transcript persisted to disk as JSONL after every turn.

## Non-goals (v1)

- No shell/exec tool. No git. No MCP. No sub-agents. No UI (beyond stdout).
- No streaming output (optional stretch, see §10).
- No provider-specific features beyond tool calling.

## 1. CLI

```
quoll [flags] [prompt]
```

Flags (defaults in parentheses):

| Flag         | Meaning                                      | Default              |
|--------------|----------------------------------------------|----------------------|
| `-root`      | Jail root for all file tools                 | current directory    |
| `-model`     | Model name sent to the API                   | env `QUOLL_MODEL`    |
| `-base-url`  | API base URL                                 | env `QUOLL_BASE_URL` or `https://api.openai.com/v1` |
| `-api-key`   | Bearer token                                 | env `QUOLL_API_KEY` or `OPENAI_API_KEY` |
| `-max-steps` | Max model turns per run                      | 40                   |
| `-max-tool`  | Max bytes of any single tool result          | 20000                |
| `-session`   | Resume a saved session (JSONL path)          | none                 |

Behavior:

- With a prompt argument: run one agentic turn set, print the final answer,
  exit 0. Transcript saved to `.quoll/<timestamp>-<pid>.jsonl`.
- With `-session <file>`: load prior transcript, append the new prompt
  (or, if no prompt, replay and exit after printing the last assistant
  message), continue the loop.
- With no prompt: read stdin as the prompt (heredoc-friendly).
- Missing/invalid config → non-zero exit with a clear one-line error.
- `--version`, `-h` supported.

## 2. Agent loop

1. Build `messages = [system, user]` (or loaded transcript + new user msg).
2. POST `POST {base-url}/chat/completions` with `tools` and `tool_choice: "auto"`.
3. If the response has `tool_calls`: for each call, in order, execute the
   matching tool and append one assistant message (verbatim from the API,
   including the `tool_calls` array) followed by one tool message per call
   with `tool_call_id` set.
4. Loop back to step 2.
5. If the response has no `tool_calls`: print its `content` to stdout, append
   it to the transcript, and stop. That is the final answer.

Loop budget and failure rules:

- Stop with an error if `max-steps` model turns are exhausted; the error
  says so explicitly (this is a runaway guard, not a success state).
- Network/4xx/5xx errors: retry up to 3 times with exponential backoff
  (1s, 2s, 4s), then fail with the response body in the error.
- If the model emits an unknown tool name, append a tool result containing
  `error: unknown tool <name>` and continue the loop (do not crash).
- A tool error is data, not a crash: return a JSON object with an `error`
  key to the model and let it recover.

## 3. Tools

The model may call multiple tools per turn; execute in the order given.

### find

```json
{ "name": "find",
  "parameters": { "type": "object", "properties": {
      "glob":  { "type": "string" },
      "grep":  { "type": "string" },
      "limit": { "type": "integer" } },
    "required": [] } }
```

- `glob` (optional): shell-style pattern (e.g. `**/*.go`) matched against
  root-relative paths. Empty/omitted = all files.
- `grep` (optional, mutually exclusive with `glob`... if both given, treat
  it as an error in the result): case-insensitive substring match on file
  contents; on match, list the file path plus the 1-based line number and
  trimmed text of the first 5 matching lines per file.
- `limit` (default 50, hard cap 200): max paths returned.
- Output: newline-separated root-relative paths (plus match lines when
  grepping). Truncated results end with a line:
  `... N more (use a narrower glob)`.
- Skips hidden dirs/files (leading `.`), binary-looking files (contains a
  NUL byte in the first 8192 bytes) when grepping, and anything not under
  root (symlinks escaping root are not followed).

### read

```json
{ "name": "read",
  "parameters": { "type": "object", "properties": {
      "path":   { "type": "string" },
      "offset": { "type": "integer" },
      "limit":  { "type": "integer" } },
    "required": ["path"] } }
```

- `path` is root-relative. Absolute paths and `..` that escapes root are
  rejected (see §4).
- Default: lines 1–2000. `offset` (1-based line) and `limit` (line count)
  narrow that. Hard cap: 5000 lines or 200 KB returned, whichever first.
- Output format: `   12: line contents` (4-wide right-aligned line numbers)
  so the model can cite line numbers when editing.
- Missing file → tool error JSON.

### write

```json
{ "name": "write",
  "parameters": { "type": "object", "properties": {
      "path":    { "type": "string" },
      "content": { "type": "string" } },
    "required": ["path", "content"] } }
```

- Always overwrites whole files; creates parent dirs (`MkdirAll`).
- Refuses to touch anything that resolves outside root (see §4).
- Returns `{"path": "<path>", "bytes": <n>}` on success.
- v1 keeps it whole-file: no append, no diff/patch mode.

## 4. Path jail (security invariants)

- A path is safe iff `filepath.Clean(join(root, path))` still has `root`
  as a prefix AND no component of the cleaned path is `..`.
- Windows: apply the same logic with filepath; drive-absolute paths
  (`C:\...`) are always rejected.
- Reject symlinked files whose target leaves root (evaluate with
  `filepath.EvalAliases`-equivalent: `filepath.EvalSymlinks` on the joined
  path before use).
- All three tools share one `jail(root)` resolver; unit-test it directly.

## 5. System prompt (embedded string, editable via `-system` flag)

You are quoll, a small coding agent working inside one directory (your root).
You find, read, and write files to complete the user's task.
Rules:
- Prefer `find` to locate files, `read` before editing anything, and
  `write` with the complete new file content.
- Paths are relative to the root. You cannot leave the root.
- Make changes minimal and consistent with existing file style.
- When you are done, reply with a short summary of what you did.

## 6. Tool-result hygiene

- Every tool result is truncated to `max-tool` bytes before being appended
  to messages, with a trailing marker: `\n... [truncated at N bytes]`.
- Truncation must not produce invalid UTF-8 (cut on a rune boundary).

## 7. Transcript format (JSONL)

One JSON object per line: `{ts, role, content?, tool_calls?, tool_call_id?,
name?}` — i.e., enough to reconstruct the full `messages` array on resume.
Written (append + fsync-less flush is fine) after every turn so a crash
loses nothing.

## 8. Non-functional requirements

- Go 1.22+, standard library only (`net/http`, `encoding/json`,
  `path/filepath`, `flag`, `bufio`). No Cobra, no SDKs, no config files.
- Cross-compile targets: linux/amd64, linux/arm64, darwin/arm64,
  windows/amd64. CGO disabled; binary < 10 MB.
- `make build test lint cross` in the Makefile; CI via a single GitHub
  Actions workflow running test + vet.
- Total implementation target: ≤ 800 lines of Go (excluding tests).

## 9. Repo layout

```
quoll/
  main.go        // flags, stdin/stdout, top-level flow
  loop.go        // agent loop, HTTP client, retries
  tools.go       // tool schemas + dispatch
  find.go        // find: walk, glob, grep
  rw.go          // read/write
  jail.go        // path jail
  transcript.go  // JSONL load/save
  jail_test.go tools_test.go loop_test.go
  README.md      // 20 lines max: what, build, example
  go.mod
```

## 10. Testing

- Unit: jail resolver (the big table: `..`, absolute, symlink escape, root
  itself, empty path), truncation on rune boundaries, find glob/grep on a
  temp fixture tree.
- Loop: against an httptest server that serves canned chat-completions
  responses — one that answers directly, one that calls write then read,
  one that retries (500 then 200), one that exhausts max-steps.
- Acceptance (definition of done): run against a real local endpoint
  (e.g. llama.cpp server), prompt "find the TODO comments in *.go files and
  collect them into TODOS.md", and it does so inside max-steps, jailed,
  transcript saved, final answer printed.

## 11. Future (explicitly out of scope for v1)

- `exec` tool with an allowlist, `patch`/diff-based edits, streaming output,
  tool-choice pinning, MCP, multiple roots, resumable sessions across
  machines.

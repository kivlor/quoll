<p align="center">
  <img src="assets/banner.png" alt="quoll" width="800">
</p>

# quoll

A minimal agent harness in Go: one binary, three tools (`find`, `read`,
`write`), works against any OpenAI-compatible endpoint, standard library
only. The model loops — prompt → tool calls → results → … — until it
answers, jailed inside one root directory.

## Build & test

    make build   # or: go build -o quoll .
    make test    # loop tests run against a canned OpenAI-shaped httptest server

## Example

    quoll -model gpt-4o-mini -base-url http://localhost:8080/v1 \
        "find the TODO comments in *.go files and collect them into TODOS.md"

Config via flags (`-root`, `-model`, `-base-url`, `-api-key`,
`-max-steps`, `-max-tool`, `-session`, `-system`) or env
(`QUOLL_MODEL`, `QUOLL_BASE_URL`, `QUOLL_API_KEY`, `OPENAI_API_KEY`).
Each run is saved as JSONL under `.quoll/`; resume with
`-session <file>` (no prompt replays the last answer).

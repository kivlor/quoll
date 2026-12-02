.PHONY: build test lint bench bench-diff clean

# Self-contained binary: purego/libffi over llama.cpp (CPU backends, plus
# CUDA on Linux / Metal on macOS), no cgo, no network. The staged libs embed
# into the binary and extract to ~/.cache/quoll on first run. LIBSRC must be a
# yzma v1.34.0 install (`yzma install --lib ./lib --processor cuda-13` on
# linux/amd64, `--processor metal` on darwin/arm64). Linux hosts without an
# NVIDIA driver / CUDA 13 runtime fall back to CPU from the same binary.
# Set VERSION=<tag> to stamp a release version into the binary.
LIBSRC ?= $(CURDIR)/lib

build:
	VERSION=$(VERSION) ./scripts/build-embedded.sh $(LIBSRC) dist/quoll

test:
	go test ./...

lint:
	go vet ./...
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "gofmt needed: $$files"; exit 1; fi

# Benchmark the current ./quoll against the task suite. LABEL is required
# (names the run in bench/results/); TASKS selects a subset, FLAGS passes
# anything through to quoll (e.g. FLAGS="-seed 7 -thinking=false").
# Uses the repo-root ./quoll as-is; build it first with `make build` or
# `go build -o quoll .`.
bench:
	@test -n "$(LABEL)" || { echo 'usage: make bench LABEL=<run-name> [TASKS=a,b] [FLAGS=...]'; exit 2; }
	@test -x ./quoll || { echo './quoll is missing: run `go build -o quoll .` first'; exit 2; }
	scripts/bench.py $(LABEL) $(if $(TASKS),--tasks $(TASKS)) $(FLAGS)

# Compare two recorded runs, e.g.:
#   make bench-diff A=bench/results/20261201-091753-baseline.json B=<new>.json
bench-diff:
	@test -n "$(A)" && test -n "$(B)" || { echo 'usage: make bench-diff A=<run1.json> B=<run2.json>'; exit 2; }
	scripts/bench-diff.py $(A) $(B)

clean:
	rm -rf quoll dist
	./scripts/unstage-libs.sh

#!/bin/sh
# Build a self-contained quoll binary with embedded llama.cpp libraries.
# The staged libs are unstaged again on success or failure.
#
# Usage: build-embedded.sh cpu|cuda SRC_DIR OUTPUT
set -eu

profile=${1:-}
src=${2:-}
out=${3:-}
if [ -z "$profile" ] || [ -z "$src" ] || [ -z "$out" ]; then
	echo "usage: $0 cpu|cuda SRC_DIR OUTPUT" >&2
	exit 2
fi

./scripts/stage-libs.sh "$profile" "$src"
trap './scripts/unstage-libs.sh' EXIT INT TERM
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$out" .
echo "built $out ($profile profile)"

#!/bin/sh
# Build the self-contained quoll binary with embedded llama.cpp libraries.
# The staged libs are unstaged again on success or failure. Set VERSION to
# stamp it into the binary (e.g. VERSION=v0.3.0 from a release tag).
#
# Usage: build-embedded.sh SRC_DIR OUTPUT
set -eu

src=${1:-}
out=${2:-}
if [ -z "$src" ] || [ -z "$out" ]; then
	echo "usage: $0 SRC_DIR OUTPUT" >&2
	exit 2
fi

./scripts/stage-libs.sh "$src"
trap './scripts/unstage-libs.sh' EXIT INT TERM
ldflags="-s -w"
if [ -n "${VERSION:-}" ]; then
	ldflags="$ldflags -X main.version=$VERSION"
fi
CGO_ENABLED=0 go build -trimpath -ldflags="$ldflags" -o "$out" .
echo "built $out (embedded CPU+CUDA/Metal libs${VERSION:+, version $VERSION})"

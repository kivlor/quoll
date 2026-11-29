#!/bin/sh
# Stage llama.cpp shared libraries for go:embed into the quoll binary and
# write a SHA-256 MANIFEST the runtime checks during extraction.
#
# Usage: stage-libs.sh cpu|cuda SRC_DIR
#
# SRC_DIR must be a yzma v1.34.0 install (llama.cpp v1.1.0), e.g.
#   yzma install --lib ./lib                 (CPU)
#   yzma install --lib ./lib --processor cuda-13
set -eu

profile=${1:-}
src=${2:-}
dst=embedded/lib

case "$profile" in
cpu | cuda) ;;
*)
	echo "usage: $0 cpu|cuda SRC_DIR" >&2
	exit 2
	;;
esac
if [ ! -d "$src" ]; then
	echo "missing llama.cpp lib dir: $src" >&2
	echo "stage one with: yzma install --lib $src [--processor cuda-13]" >&2
	exit 1
fi

find "$dst" -type f ! -name .gitkeep -delete

# The loader opens libggml.so / libggml-base.so / libllama.so, and libllama.so
# links against the libggml SONAMEs, so both names must exist. go:embed
# cannot carry symlinks, so each name becomes a full content copy.
for name in libggml.so libggml.so.1 libggml-base.so libggml-base.so.1 libllama.so; do
	cp -L "$src/$name" "$dst/$name"
done

# Every CPU backend variant: ggml load-all picks the best match for the host.
cp -L "$src"/libggml-cpu-*.so "$dst/"

if [ "$profile" = cuda ]; then
	# Resolves libcudart.so.13 / libcublas.so.13 from the host system.
	cp -L "$src/libggml-cuda.so" "$dst/libggml-cuda.so"
fi

# sha256sum-compatible digest manifest, written only after hashing so the
# manifest file itself is never a candidate. Extraction skips it.
cd "$dst"
manifest=$(find . -type f ! -name .gitkeep ! -name 'MANIFEST*' | sed 's|^\./||' | sort | xargs sha256sum)
printf '%s\n' "$manifest" >MANIFEST
echo "staged $(grep -c . MANIFEST) files ($(du -ch . | tail -1 | cut -f1)) into $dst ($profile)"

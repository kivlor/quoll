#!/bin/sh
# Stage llama.cpp shared libraries (CPU backends + CUDA on Linux, Metal on
# macOS) for go:embed into the quoll binary and write a SHA-256 MANIFEST the
# runtime checks during extraction.
#
# Usage: stage-libs.sh SRC_DIR
#
# SRC_DIR must be a yzma v1.34.0 install (llama.cpp v1.1.0), e.g.
#   yzma install --lib ./lib --processor cuda-13   # linux/amd64
#   yzma install --lib ./lib --processor metal     # darwin/arm64
set -eu

src=${1:-}
dst=embedded/lib

if [ ! -d "$src" ]; then
	echo "missing llama.cpp lib dir: $src" >&2
	echo "stage one with: yzma install --lib $src --processor cuda-13 (linux) or metal (macOS)" >&2
	exit 1
fi

find "$dst" -type f ! -name .gitkeep -delete

# A yzma install is per-OS: shared objects on Linux, dylibs on macOS.
ext=.so
if [ -e "$src/libggml.dylib" ]; then
	ext=.dylib
fi

# The loader opens libggml / libggml-base / libllama, and libllama links
# against the libggml SONAMEs, so both names must exist. go:embed cannot
# carry symlinks, so each name becomes a full content copy.
for name in libggml libggml-base libllama; do
	cp -L "$src/$name$ext" "$dst/$name$ext"
done

# Linux libllama.so links against the versioned libggml SONAMEs, so the .so.1
# names must exist next to the plain ones.
if [ "$ext" = .so ]; then
	for name in libggml.so.1 libggml-base.so.1; do
		if [ -e "$src/$name" ]; then
			cp -L "$src/$name" "$dst/$name"
		fi
	done
fi

# Every CPU backend variant: ggml load-all picks the best match for the host,
# and CPU remains the fallback when no GPU runtime exists.
for f in "$src"/libggml-cpu*"$ext"; do
	if [ -f "$f" ]; then
		cp -L "$f" "$dst/$(basename "$f")"
	fi
done

# GPU backend, if the install carries one. Linux resolves libcudart.so.13 /
# libcublas.so.13 from the host system; macOS Metal needs no extra runtime.
if [ -f "$src/libggml-cuda.so" ]; then
	cp -L "$src/libggml-cuda.so" "$dst/libggml-cuda.so"
fi
if [ -f "$src/libggml-metal.dylib" ]; then
	cp -L "$src/libggml-metal.dylib" "$dst/libggml-metal.dylib"
fi

# llama.cpp Metal builds that do not embed the kernel library load a
# default.metallib from the lib dir instead.
if [ -f "$src/default.metallib" ]; then
	cp -L "$src/default.metallib" "$dst/default.metallib"
fi

# sha256sum-compatible digest manifest, written only after hashing so the
# manifest file itself is never a candidate. Extraction skips it. macOS has no
# sha256sum, so fall back to shasum there.
if command -v sha256sum >/dev/null 2>&1; then
	sha_cmd="sha256sum"
else
	sha_cmd="shasum -a 256"
fi
cd "$dst"
# shellcheck disable=SC2086 # sha_cmd is a word list on purpose
manifest=$(find . -type f ! -name .gitkeep ! -name 'MANIFEST*' | sed 's|^\./||' | sort | xargs $sha_cmd)
printf '%s\n' "$manifest" >MANIFEST
echo "staged $(grep -c . MANIFEST) files ($(du -ch . | tail -1 | cut -f1)) into $dst"

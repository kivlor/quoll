.PHONY: build test lint clean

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

clean:
	rm -rf quoll dist
	./scripts/unstage-libs.sh

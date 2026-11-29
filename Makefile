.PHONY: build test lint cross build-cpu build-cuda clean

# Bundled CPU profile: purego/libffi over llama.cpp, no cgo, no network.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o quoll .

test:
	go test ./...

lint:
	go vet ./...
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then echo "gofmt needed: $$files"; exit 1; fi

# The first release guarantees one platform: Linux/amd64 CPU (PRD-embedded).
cross:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o dist/quoll-linux-amd64 .

# Embedded-lib profiles: stage llama.cpp libs from LIBSRC (a yzma v1.1.0
# install, e.g. `yzma install --lib ./lib [--processor cuda-13]`), build a
# self-contained binary that extracts them to ~/.cache/quoll on first run,
# then unstage. CUDA additionally needs the CUDA 13 runtime on the host.
LIBSRC ?= $(CURDIR)/lib

build-cpu:
	./scripts/build-embedded.sh cpu $(LIBSRC) dist/quoll-cpu

build-cuda:
	./scripts/build-embedded.sh cuda $(LIBSRC) dist/quoll-cuda

clean:
	rm -rf quoll dist
	./scripts/unstage-libs.sh

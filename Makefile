.PHONY: build test lint cross clean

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

clean:
	rm -rf quoll dist

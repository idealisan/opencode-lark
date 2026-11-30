.PHONY: build clean vet

# Pure-Go build: no bun, no Node.js, no CGO. One static binary.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o opencode-lark ./cmd/opencode-lark

vet:
	CGO_ENABLED=0 go vet ./...

clean:
	rm -f opencode-lark

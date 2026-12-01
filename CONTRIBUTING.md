# Contributing to opencode-lark (Go)

Thanks for your interest in contributing. This repository contains the **Go implementation**; see [README.md](README.md) for usage and [GO.md](GO.md) for technical notes. The original TypeScript/Bun implementation is preserved on the `legacy-js` branch and is no longer developed.

## Prerequisites

- **Go 1.27+**
- **opencode** installed locally (`opencode serve` should answer on port 4096), or let the bridge start it for you
- A **Feishu/Lark app** with App ID and App Secret (long-connection WebSocket mode)

## Dev setup

```bash
git clone https://github.com/idealisan/opencode-lark.git
cd opencode-lark
go mod download

# Configure via the wizard (recommended)
go run ./cmd/opencode-lark init

# Or set environment variables directly
export FEISHU_APP_ID=cli_xxx
export FEISHU_APP_SECRET=xxx
export OPENCODE_SERVER_PASSWORD=xxx
```

## Running locally

Start opencode in one terminal if you are not using the supervisor:

```bash
opencode serve --port 4096
```

Run the bridge in another:

```bash
go run ./cmd/opencode-lark
```

## Build and checks

```bash
make build          # static single binary ./opencode-lark
make vet            # go vet ./...
go build ./...      # compile every package
gofmt -w cmd/ internal/
```

`make build` uses `CGO_ENABLED=0` and `-trimpath -ldflags="-s -w"` so the result is a statically linked binary with no external runtime dependencies.

## Cross-compilation

The release workflow covers all platforms; locally you can reproduce any target:

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o opencode-lark.exe ./cmd/opencode-lark
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build -o opencode-lark-darwin-arm64 ./cmd/opencode-lark
CGO_ENABLED=0 GOOS=linux   GOARCH=arm   GOARM=7 go build -o opencode-lark-linux-armv7 ./cmd/opencode-lark
```

`internal/supervisor` has platform-specific files (`process_unix.go` / `process_windows.go`). If you add OS-specific behavior, keep that split and verify all seven targets compile.

## Code style

- Standard Go formatting (`gofmt`) and naming conventions.
- Keep packages focused: `internal/opencode` owns agent I/O, `internal/feishu` owns chat I/O, `internal/handler` only wires them.
- Prefer small interfaces over concrete coupling when adding a new agent or chat platform.
- Log through the `logging.Logger`, never `fmt.Println`.

## Submitting a PR

1. Fork and branch: `git checkout -b feat/your-feature`
2. Make focused commits.
3. Run `gofmt -w cmd/ internal/`, `make vet` and `make build`; all must pass.
4. Cross-compile at least the platform you changed if touching platform code.
5. Push and open a PR against the `main` branch.
6. Describe what changed and why, and link related issues.

## Reporting bugs

Open an issue with:

- Expected vs. actual behavior
- Logs (they go to stderr; use `LOG_LEVEL=debug` or `LOG_FORMAT=json`)
- OS, architecture, Go version and opencode version
- Minimal reproduction steps

## Releasing

Push a `v*` tag. `.github/workflows/release.yml` builds seven Go binaries and publishes them as a GitHub Release with sha256 checksums. The original JS source bundle is no longer built on `main`; it is available on the `legacy-js` branch.

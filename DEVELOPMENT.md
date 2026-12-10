# Development

Developer guide for the Go MCP servers. For installation and usage see [`README.md`](./README.md).

## Requirements
- Go 1.24+
- Vendored modules are included (`go work vendor`).
- Docker (optional) for the containerized build/test targets.

## Workspace Layout
```
./go.work                # Multi-module workspace for core + examples
./core                   # Shared runtime, config, logging, registration helpers
./cmd/<server>           # Individual server binaries (go.mod per server)
./examples/<server>      # Embedding demos for each implemented server
./docs/parity.md         # Parity matrix and limitations
./Makefile               # Install/uninstall targets, Docker dev image + unit test wrapper
```

## Build any server
```bash
# From the golang directory; do not emit binaries into the repo
go build -o /dev/null ./cmd/<server>
go build -o /dev/null ./cmd/...
go build -o /dev/null ./examples/...
```

To install built binaries, use `make install` / `make uninstall` (see [`README.md`](./README.md#installation)).

## Run from source
```bash
go run ./examples/<server>

go build -o /tmp/fetch-mcp ./cmd/fetch-mcp
/tmp/fetch-mcp --ignore-robots-txt

DISABLE_THOUGHT_LOGGING=true go run ./cmd/sequential-thinking-mcp
```

Build into a temporary location such as `/tmp`, never into the repo.

## Testing
```bash
# Local tests (match project conventions)
go test -p=1 -count=1 -cover ./...

# Single package / single test
go test -p=1 -count=1 -cover ./core/pkg/tools/git
go test -p=1 -count=1 ./core/pkg/tools/git -run 'TestSuiteName/TestMethod' -v

# Or via Docker helper
make dev-image
make unit-tests
make build-servers      # or build-examples
```

## Contributing
- Keep `docs/parity.md` updated when behavior diverges from upstream references.
- Favor stdlib and minimal dependencies; after changing deps run `go mod tidy` then `go work vendor`.
- Follow project test conventions (`go test -p=1 -count=1 -cover ./...`), and document intentional gaps.
- A new server needs `cmd/<server>/README.md`, an `examples/<server>` directory, and a section in `docs/parity.md`.

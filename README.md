# Go MCP Servers (Experimental)

> ⚠️ Experimental ports of the reference MCP servers. APIs and transports may change; verify behavior against [`docs/parity.md`](./docs/parity.md) before relying on them.

## What's in this repo
- Go-native equivalents of the reference MCP servers (Everything, Filesystem, Fetch, Git, Memory, Sequential Thinking, Time), plus a Go-original read-only Kubernetes server.
- Each server ships as a standalone binary (`cmd/<server>`) and as an embeddable package with examples under [`examples/`](./examples).
- Feature parity and known gaps are tracked in [`docs/parity.md`](./docs/parity.md).

## Servers

| Server (binary) | Description | Docs |
| --- | --- | --- |
| `everything-mcp` | Demo tools/resources/prompts; stdio, SSE and Streamable HTTP transports | [README](./cmd/everything-mcp/README.md) · [parity](./docs/parity.md#🌐-everything-server) |
| `fetch-mcp` | HTTP client with robots.txt enforcement, readability → markdown pipeline, proxy support | [README](./cmd/fetch-mcp/README.md) · [parity](./docs/parity.md#🌐-fetch-server) |
| `fs-mcp` | Sandboxed read/write/edit/search tools, ripgrep-inspired `grep` (RE2 + PCRE2), text/JSON output, `--ai-mode` | [README](./cmd/fs-mcp/README.md) · [parity](./docs/parity.md#📁-filesystem-server) |
| `memory-mcp` | JSONL-backed knowledge graph store with create/read/search/delete tools | [README](./cmd/memory-mcp/README.md) · [parity](./docs/parity.md#🧠-memory-server) |
| `sequential-thinking-mcp` | In-memory thought history tools | [README](./cmd/sequential-thinking-mcp/README.md) · [parity](./docs/parity.md#🧠-sequential-thinking-server) |
| `time-mcp` | Current time and timezone conversion | [README](./cmd/time-mcp/README.md) · [parity](./docs/parity.md#⏰-time-server) |
| `git-mcp` | Pure-Go git tools (status, diff, add, commit, reset, log, branch, checkout, show) with optional repository restriction and flag-injection protection | [README](./cmd/git-mcp/README.md) · [parity](./docs/parity.md#🗂️-git-server) |
| `k8s-mcp` | Read-only cluster inspection over stdio or Streamable HTTP using your kubeconfig; HTTP is loopback by default and needs a bearer token off-loopback | [README](./cmd/k8s-mcp/README.md) · [parity](./docs/parity.md#☸️-kubernetes-server) · [architecture](./docs/architecture/k8s-mcp.md) |

All servers listed above are implemented, documented, and have embedding examples under [`examples/`](./examples).

## Installation

Requires Go 1.24+. Binaries are named after the subdirectories of `cmd/` (e.g. `git-mcp`, `sequential-thinking-mcp`), built in a temporary directory (never inside the repo) and copied to the install directory.

```bash
make list                                    # show available servers and the install directory

make install                                 # all servers -> $HOME/.local/bin
make install SERVERS="git-mcp time-mcp"     # only the selected servers (at least one required)
make install BINDIR=/usr/local/bin SUDO=sudo # custom directory (SUDO only if it is not writable)
```

- `BINDIR` defaults to `$HOME/.local/bin`. It is created if missing, and a hint is printed if it is not in your `PATH`, for example:
  ```bash
  echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.zshrc   # or ~/.bashrc
  ```
- `SERVERS` defaults to `all`; unknown names and an empty value are rejected.

### Uninstallation

```bash
make uninstall                               # remove all installed servers
make uninstall SERVERS=fetch-mcp             # remove only the selected servers
```

Use the same `BINDIR` (and `SUDO`) you installed with. Only `BINDIR/<server>` is removed, and servers that are not installed are reported and skipped.

## Usage

Servers speak MCP over stdio by default (`everything-mcp` and `k8s-mcp` also offer HTTP transports); register the installed binary in your MCP client, e.g. `claude mcp add time -- time-mcp`. Installation, configuration, the exact tools each server provides, and client/Inspector setup are documented per server:

- [`everything-mcp`](./cmd/everything-mcp/README.md) – protocol test/demo server
- [`fetch-mcp`](./cmd/fetch-mcp/README.md) – web page fetching as markdown
- [`fs-mcp`](./cmd/fs-mcp/README.md) – sandboxed filesystem access
- [`git-mcp`](./cmd/git-mcp/README.md) – Git repository tools
- [`k8s-mcp`](./cmd/k8s-mcp/README.md) – read-only Kubernetes inspection
- [`memory-mcp`](./cmd/memory-mcp/README.md) – knowledge-graph memory
- [`sequential-thinking-mcp`](./cmd/sequential-thinking-mcp/README.md) – structured step-by-step reasoning
- [`time-mcp`](./cmd/time-mcp/README.md) – current time and timezone conversion

## Development

Building from source, workspace layout, running examples, tests and contribution rules are in [`DEVELOPMENT.md`](./DEVELOPMENT.md).

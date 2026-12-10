# Memory MCP Server (`memory-mcp`)

An MCP server that gives an LLM persistent memory across conversations, as a simple **knowledge graph** stored in a local JSONL file. It mirrors the reference TypeScript implementation.

## What it provides

The graph consists of:
- **Entities** — named nodes with a type (e.g. `John_Smith`, `person`).
- **Relations** — directed, active-voice links between entities (e.g. `John_Smith works_at Acme`).
- **Observations** — atomic facts attached to an entity (e.g. "Prefers dark mode").

### Tools

| Tool | Description |
|------|-------------|
| `create_entities` | Create multiple new entities (name, type, observations) |
| `create_relations` | Create multiple new relations (`from`, `to`, `relationType`) |
| `add_observations` | Add observations to existing entities |
| `delete_entities` | Delete entities and all their relations |
| `delete_observations` | Delete specific observations from entities |
| `delete_relations` | Delete specific relations |
| `read_graph` | Return the entire knowledge graph |
| `search_nodes` | Search entity names, types and observations for a text query |
| `open_nodes` | Return specific entities by name |

Data is stored one JSON record per line in a `.jsonl` file; a legacy `.json` file is migrated automatically.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=memory-mcp                  # -> $HOME/.local/bin/memory-mcp
make install SERVERS=memory-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/memory-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=memory-mcp                # use the same BINDIR/SUDO as for install
```

## Configuration

| Flag | Short | Env Var | Default |
|------|-------|---------|---------|
| `--memory-file-path` | `-m` | `MEMORY_FILE_PATH` | `memory.jsonl` in the **executable's directory** |

> ⚠️ When installed with `make install`, the default location is next to the binary (`~/.local/bin/memory.jsonl`). Set an explicit path to keep the data in a proper place (and to keep it when you uninstall/reinstall), e.g. `~/.local/share/mcp-memory/memory.jsonl`. `make uninstall` removes only the binary, never the data file.

## Usage

```bash
memory-mcp                                              # default file next to the binary
memory-mcp --memory-file-path ~/.local/share/mcp-memory/memory.jsonl
MEMORY_FILE_PATH=/tmp/mcp-memory.jsonl memory-mcp
```

## MCP client configuration

Register the installed binary with your MCP client. Using the bare name relies on `PATH`; GUI clients (e.g. Claude Desktop) often do not inherit your shell `PATH`, so use the absolute path (e.g. `/Users/you/.local/bin/memory-mcp`) there.

Claude Code:
```bash
claude mcp add memory -- memory-mcp --memory-file-path /path/to/memory.jsonl
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop):
```json
{
  "mcpServers": {
    "memory": {
      "command": "memory-mcp",
      "args": ["--memory-file-path", "/path/to/memory.jsonl"]
    }
  }
}
```

Or via the environment: `"env": {"MEMORY_FILE_PATH": "/path/to/memory.jsonl"}` (Claude Code: `claude mcp add memory -e MEMORY_FILE_PATH=/path/to/memory.jsonl -- memory-mcp`).

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector memory-mcp
```

## Examples

See [`examples/memory-mcp`](../../examples/memory-mcp) for a demo of interacting with this server using the Go MCP SDK.

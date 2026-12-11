# Sequential Thinking MCP Server (`sequential-thinking-mcp`)

An MCP server that gives an LLM a scratchpad for dynamic, reflective problem-solving. It stores no external state beyond the in-memory thought history of the running process; it does not "think" itself, it structures the model's own reasoning steps. Go port of the reference implementation.

## What it provides

### Tool: `sequentialthinking`

Walks through a problem step by step, allowing revision and branching.

| Input | Type | Required | Description |
|-------|------|----------|-------------|
| `thought` | string | yes | The current thinking step |
| `nextThoughtNeeded` | boolean | yes | Whether another thought step is needed |
| `thoughtNumber` | integer | yes | Current thought number |
| `totalThoughts` | integer | yes | Estimated total thoughts needed (may be adjusted up or down) |
| `isRevision` | boolean | no | Whether this thought revises previous thinking |
| `revisesThought` | integer | no | Which thought number is being reconsidered |
| `branchFromThought` | integer | no | Thought number at which a branch starts |
| `branchId` | string | no | Identifier of the branch |
| `needsMoreThoughts` | boolean | no | Set when the estimate was too low |

The response is JSON with `thoughtNumber`, `totalThoughts`, `nextThoughtNeeded`, `branches` (known branch IDs) and `thoughtHistoryLength`. Good for: breaking down complex problems, planning with room for revision, analysis that may need course correction, tasks where the full scope is unclear at the start, and filtering out irrelevant information over several steps.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=sequential-thinking-mcp                  # -> $HOME/.local/bin/sequential-thinking-mcp
make install SERVERS=sequential-thinking-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/sequential-thinking-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=sequential-thinking-mcp                # use the same BINDIR/SUDO as for install
```

## Configuration

| Env Var | Description |
|---------|-------------|
| `DISABLE_THOUGHT_LOGGING` | Set to `true` to stop logging each thought to standard error |

No command-line flags (other than `--help`).

## Usage

```bash
sequential-thinking-mcp
DISABLE_THOUGHT_LOGGING=true sequential-thinking-mcp
```

## MCP client configuration

Register the installed binary with your MCP client. Using the bare name relies on `PATH`; GUI clients (e.g. Claude Desktop) often do not inherit your shell `PATH`, so use the absolute path (e.g. `/Users/you/.local/bin/sequential-thinking-mcp`) there.

Claude Code:
```bash
claude mcp add sequential-thinking -- sequential-thinking-mcp
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop):
```json
{
  "mcpServers": {
    "sequential-thinking": {
      "command": "sequential-thinking-mcp",
      "args": []
    }
  }
}
```

To suppress thought logging: add `"env": {"DISABLE_THOUGHT_LOGGING": "true"}` (Claude Code: `claude mcp add sequential-thinking -e DISABLE_THOUGHT_LOGGING=true -- sequential-thinking-mcp`).

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector sequential-thinking-mcp
```

## Examples

See [`examples/sequential-thinking-mcp`](../../examples/sequential-thinking-mcp) for a demo of interacting with this server using the Go MCP SDK.

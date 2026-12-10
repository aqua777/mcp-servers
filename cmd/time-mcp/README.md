# Time MCP Server (`time-mcp`)

An MCP server that gives an LLM reliable access to the current time and timezone conversion. Go port of the reference Time server; timezone data is embedded in the binary, so it works without system tzdata.

## What it provides

### Tools

| Tool | Parameters | Description |
|------|------------|-------------|
| `get_current_time` | `timezone` (IANA name, e.g. `America/New_York`, `Europe/London`) | Current time in the given timezone (datetime, day of week, DST flag) |
| `convert_time` | `source_timezone`, `time` (`HH:MM`, 24-hour), `target_timezone` | Converts a time of day from one timezone to another; returns source and target times (with day of week and DST flag) and the time difference |

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=time-mcp                  # -> $HOME/.local/bin/time-mcp
make install SERVERS=time-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/time-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=time-mcp                # use the same BINDIR/SUDO as for install
```

## Configuration

None. The server takes no flags or environment variables.

## Usage

```bash
time-mcp
```

Example prompts once registered: "What time is it in Tokyo?", "When it is 09:30 in London, what time is it in Los Angeles?".

## MCP client configuration

Register the installed binary with your MCP client. Using the bare name relies on `PATH`; GUI clients (e.g. Claude Desktop) often do not inherit your shell `PATH`, so use the absolute path (e.g. `/Users/you/.local/bin/time-mcp`) there.

Claude Code:
```bash
claude mcp add time -- time-mcp
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop):
```json
{
  "mcpServers": {
    "time": {
      "command": "time-mcp",
      "args": []
    }
  }
}
```

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector time-mcp
```

## Examples

See [`examples/time-mcp`](../../examples/time-mcp) for a demo of interacting with this server using the Go MCP SDK.

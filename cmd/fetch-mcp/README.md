# Fetch MCP Server (`fetch-mcp`)

An MCP server that lets an LLM retrieve web pages. It fetches a URL and returns the content as clean markdown, respecting `robots.txt` by default.

## What it provides

### Tool: `fetch`

Fetches a URL from the internet and returns its content.

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| `url` | string | (required) | URL to fetch |
| `max_length` | integer | `5000` | Maximum number of characters to return |
| `start_index` | integer | `0` | Start the output at this character offset (use to page through long content) |
| `raw` | boolean | `false` | Return the actual HTML content without simplification (skips markdown conversion) |

Behaviour:
- HTML pages are passed through readability extraction and converted to markdown (unless `raw` is set).
- Before fetching on behalf of the model, the server checks the site's `robots.txt` and refuses disallowed URLs (unless `--ignore-robots-txt` is set).
- Long content is chunked: when output is truncated the response tells the model which `start_index` to use to continue.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=fetch-mcp                  # -> $HOME/.local/bin/fetch-mcp
make install SERVERS=fetch-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/fetch-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=fetch-mcp                # use the same BINDIR/SUDO as for install
```

## Configuration

| Flag | Description |
|------|-------------|
| `--user-agent` | Override the default User-Agent header |
| `--ignore-robots-txt` | Skip robots.txt compliance checks |
| `--proxy-url` | Route all requests through this HTTP/HTTPS proxy |

## Usage

```bash
fetch-mcp                                           # robots.txt enforced
fetch-mcp --ignore-robots-txt
fetch-mcp --proxy-url "http://proxy.example.com:8080"
fetch-mcp --user-agent "MyBot/1.0"
```

The server speaks MCP over stdio; normally an MCP client starts it for you.

## MCP client configuration

Register the installed binary with your MCP client. Using the bare name relies on `PATH`; GUI clients (e.g. Claude Desktop) often do not inherit your shell `PATH`, so use the absolute path (e.g. `/Users/you/.local/bin/fetch-mcp`) there.

Claude Code:
```bash
claude mcp add fetch -- fetch-mcp
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop):
```json
{
  "mcpServers": {
    "fetch": {
      "command": "fetch-mcp",
      "args": []
    }
  }
}
```

With flags, add them to `args`, e.g. `"args": ["--proxy-url", "http://proxy.example.com:8080"]`, or on the command line: `claude mcp add fetch -- fetch-mcp --ignore-robots-txt`.

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector fetch-mcp
```

## Examples

See [`examples/fetch-mcp`](../../examples/fetch-mcp) for a demo of interacting with this server using the Go MCP SDK.

# Everything MCP Server (Go)

This is a Go port of the reference "Everything" MCP server. It attempts to exercise various features of the MCP protocol including tools, resources, prompts, and server-side notifications (simulated logging/resource updates).

## Usage

You can run the server using different transports by passing an argument to the binary.

### STDIO (Default)
```bash
go build -o /tmp/everything-mcp .
/tmp/everything-mcp
# or explicitly:
/tmp/everything-mcp stdio
```

### SSE Transport
Starts an HTTP server on port `3001` serving SSE on `/sse` and receiving messages on `/message`.
```bash
/tmp/everything-mcp sse
```

### Streamable HTTP Transport
Starts an HTTP server on port `3001` serving the Streamable HTTP transport on `/mcp`.
```bash
/tmp/everything-mcp streamableHttp
```

## Features Demonstrated
* **Tools**: `echo`, `get-env`, `get-sum`, `get-tiny-image`, `get-annotated-message`, `get-structured-content`
* **Prompts**: `simple-prompt`, `args-prompt`
* **Resources**: Demonstrates `demo://resource/dynamic/text/{id}` and `demo://resource/dynamic/blob/{id}` URI templates logic
* **Server Notifications**: Background goroutines that simulate logging messages and resource updates.

## IDE Configuration

Add to your `mcp_config.json` (Windsurf) or `claude_desktop_config.json` (Claude Desktop / Claude Code):

**stdio transport (recommended for IDE use):**

```json
{
  "mcpServers": {
    "everything": {
      "command": "/tmp/everything-mcp",
      "args": ["stdio"]
    }
  }
}
```

**SSE transport** (starts HTTP server on port `3001`):

```json
{
  "mcpServers": {
    "everything": {
      "command": "/tmp/everything-mcp",
      "args": ["sse"]
    }
  }
}
```

**Streamable HTTP transport** (starts HTTP server on port `3001`):

```json
{
  "mcpServers": {
    "everything": {
      "command": "/tmp/everything-mcp",
      "args": ["streamableHttp"]
    }
  }
}
```

## Installation

```bash
go install github.com/aqua777/mcp-servers/cmd/everything-mcp@latest
```

## Build

```bash
go build -o /tmp/everything-mcp ./cmd/everything-mcp
```

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector /tmp/everything-mcp
```

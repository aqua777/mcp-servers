# Everything MCP Server (`everything-mcp`)

A Go port of the reference "Everything" MCP server: a **test/demo server** for MCP client developers. It is not useful for real work; it exists to exercise protocol features (tools, resources, sampling, elicitation, roots) and all three transports.

## What it provides

### Tools

| Tool | Description |
|------|-------------|
| `echo` | Echoes back the provided `message` |
| `get-sum` | Returns the sum of two numbers (`a`, `b`) |
| `get-env` | Returns all environment variables of the server process as a JSON string (⚠️ may expose secrets; use only for testing) |
| `get-tiny-image` | Returns a tiny PNG (the MCP logo) between two text blocks, demonstrating image content |
| `get-annotated-message` | Returns a message of `messageType` `error`, `success` or `debug`, optionally with an image (`includeImage`), demonstrating annotated content |
| `get-structured-content` | Returns weather data (temperature, conditions, humidity) as JSON for `location` `New York`, `Chicago` or `Los Angeles` |
| `gzip-file-as-resource` | Gzip-compresses data fetched from a `data` URL or data URI and returns it under the given `name`, either as an embedded `resource` or a `resourceLink`. Limited by the fetch size/time/domain settings below |
| `get-roots-list` | Lists the MCP roots provided by the client (demonstrates the roots capability; reports when the client has none) |
| `trigger-elicitation-request` | Asks the client for user input (name, boolean, integer) via MCP elicitation; reports if the client does not support it |
| `trigger-sampling-request` | Asks the client to run an LLM completion for a `prompt` (optional `maxTokens`) via MCP sampling |

### Prompts

| Prompt | Description |
|--------|-------------|
| `simple-prompt` | A prompt without arguments |
| `args-prompt` | A prompt with a required `city` and an optional `state` argument |

### Resources

- Resource templates `demo://resource/dynamic/text/{id}` (plain text) and `demo://resource/dynamic/blob/{id}` (binary), where `id` is a positive integer; other ids are rejected as not found.
- Resources created by `gzip-file-as-resource`.
- Resource subscriptions are supported.

### Notifications

Once a client session starts sending requests, the server emits simulated notifications every 5 seconds until the session ends: random-level log messages (delivered once the client sets a logging level) and `resources/updated` for `demo://resource/dynamic/text/1`.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=everything-mcp                  # -> $HOME/.local/bin/everything-mcp
make install SERVERS=everything-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/everything-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=everything-mcp                # use the same BINDIR/SUDO as for install
```

## Configuration

The transport is selected with a positional argument:

| Argument | Transport | Endpoint |
|----------|-----------|----------|
| `stdio` (default) | stdio | spawned by the MCP client |
| `sse` | SSE | `http://localhost:3001/sse` (messages on `/message`) |
| `streamableHttp` | Streamable HTTP | `http://localhost:3001/mcp` |

The HTTP transports listen on port **3001** by default (`--port` / `PORT`) and send permissive CORS headers; do not expose them beyond localhost. An unknown transport name is a startup error.

Flags (each also available as an environment variable):

| Flag | Env Var | Default | Description |
|------|---------|---------|-------------|
| `--port`, `-p` | `PORT` | `3001` | Listen port for the `sse` / `streamableHttp` transports |
| `--gzip-max-fetch-size` | `GZIP_MAX_FETCH_SIZE` | `10485760` | Maximum bytes fetched |
| `--gzip-max-fetch-time-millis` | `GZIP_MAX_FETCH_TIME_MILLIS` | `30000` | Fetch timeout in milliseconds |
| `--gzip-allowed-domains` | `GZIP_ALLOWED_DOMAINS` | (empty) | Comma-separated domain allowlist for fetched URLs |


## Usage

```bash
everything-mcp                 # stdio (default)
everything-mcp stdio
everything-mcp sse             # SSE on :3001
everything-mcp streamableHttp  # Streamable HTTP on :3001
everything-mcp streamableHttp --port 8123   # custom port
```

## MCP client configuration

Register the installed binary with your MCP client. Using the bare name relies on `PATH`; GUI clients (e.g. Claude Desktop) often do not inherit your shell `PATH`, so use the absolute path (e.g. `/Users/you/.local/bin/everything-mcp`) there.

Claude Code:
```bash
claude mcp add everything -- everything-mcp stdio
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop):
```json
{
  "mcpServers": {
    "everything": {
      "command": "everything-mcp",
      "args": ["stdio"]
    }
  }
}
```

For the HTTP transports, start the server first (`everything-mcp streamableHttp`) and point the client at `http://localhost:3001/mcp` (or `http://localhost:3001/sse` for SSE):

```bash
claude mcp add --transport http everything http://localhost:3001/mcp
```

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector everything-mcp
```

For the HTTP transports, start the server and connect the Inspector to the URL above.

## Examples

See [`examples/everything-mcp`](../../examples/everything-mcp) for a demo of interacting with this server using the Go MCP SDK.

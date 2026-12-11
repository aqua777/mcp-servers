# Git MCP Server (Golang)

A Go implementation of the Git MCP Server, mirroring the reference Python implementation. Provides tools to read, search, and manipulate Git repositories via Large Language Models.

## Features

- **Full Git workflow** via MCP tools: status, diff, add, commit, reset, log, branches, checkout, show
- **Dual output formats** - All read operations support both text (Git CLI style) and JSON (structured metadata)
- **AI-first mode** - Optimized defaults for AI consumption: JSON output + structured errors
- **Advanced diff controls** - Toggle line-level changes, limit file count, get context before/after
- **File filtering** - `.gitignore`-aware filtering + include/exclude glob patterns on all file-listing tools
- **Enhanced metadata** - Ahead/behind computation, detached HEAD detection, untracked file types
- **Security** - Repository path restriction with symlink-safe validation, flag-injection protection
- **Pure-Go** implementation using [go-git](https://github.com/go-git/go-git) — no system `git` binary required

## Configuration

| Flag | Short | Env Var | Description |
|------|-------|---------|-------------|
| `--repository` | `-r` | `GIT_REPOSITORY` | Restrict all operations to a specific repository path. When set, any `repo_path` argument outside this directory is rejected. |
| `--output` | `-o` | `GIT_OUTPUT_FORMAT` | Default output format: `text` or `json` (default: `text`) |
| `--ai-mode` | `-a` | `GIT_AI_MODE` | Enable AI-first mode: defaults to JSON output and structured error responses |

## Tools Exposed

| Tool | Description |
|------|-------------|
| `git_status` | Shows the working tree status |
| `git_diff_unstaged` | Shows unstaged changes in the working directory |
| `git_diff_staged` | Shows changes staged for commit |
| `git_diff` | Shows differences between branches or commits |
| `git_commit` | Records staged changes to the repository |
| `git_add` | Adds file contents to the staging area |
| `git_reset` | Unstages all staged changes (mixed reset) |
| `git_log` | Shows commit logs with optional date filtering |
| `git_create_branch` | Creates a new branch from an optional base branch |
| `git_checkout` | Switches branches |
| `git_show` | Shows the contents of a commit (metadata + diff) |
| `git_branch` | Lists branches (local/remote/all) with optional contains/not-contains filters |

### Tool Parameters

All read-only tools support a `format` parameter to override the server default:

```json
{
  "repo_path": "/path/to/repo",
  "format": "json"  // or "text"
}
```

**Diff operations** (`git_diff_unstaged`, `git_diff_staged`, `git_diff`, `git_show`) support additional parameters:

- **`include_diff_content`** (boolean, default: `true`) - When `false`, returns file-level metadata only (path, status, additions, deletions) without line-by-line changes. Useful for getting an overview of large diffs.
- **`max_files`** (integer, default: `0` = unlimited) - Limits the number of files included in the diff. When truncated, the response includes `"truncated": true`.
- **`context_lines`** (integer, default: `3`) - Number of context lines around changes in unified diff format.

Example:
```json
{
  "repo_path": "/path/to/repo",
  "format": "json",
  "include_diff_content": false,
  "max_files": 10
}
```

### File Filtering

The tools `git_status`, `git_diff_unstaged`, `git_diff_staged`, `git_diff`, and `git_show` support file filtering parameters:

| Parameter | Type | Default | Description |
|---|---|---|---|
| `include_patterns` | `string[]` | `[]` | Glob patterns — only files matching **at least one** pattern appear in results (e.g. `["*.go", "**/*.ts"]`) |
| `exclude_patterns` | `string[]` | `[]` | Glob patterns — files matching **any** pattern are removed from results (e.g. `["vendor/**", "*.log"]`) |
| `no_gitignore` | `boolean` | `false` | When `true`, disables `.gitignore`-based filtering |

**Filter logic** (applied in order):
1. `.gitignore` patterns are applied first (unless `no_gitignore: true`)
2. If `include_patterns` is set, files must match at least one pattern to pass
3. If `exclude_patterns` is set, files matching any pattern are removed

**Note on `git_status` and `.gitignore`**: go-git's status engine suppresses gitignored files before they reach the filter layer, so gitignored files will not appear in status output regardless of `no_gitignore`. The `no_gitignore` flag primarily affects the interaction between the gitignore layer and `include_patterns`/`exclude_patterns`.

Glob patterns use [doublestar](https://github.com/bmatcuk/doublestar) syntax — `**` matches across directory boundaries.

Example — show only Go source changes, excluding tests:
```json
{
  "repo_path": "/path/to/repo",
  "format": "json",
  "include_patterns": ["**/*.go"],
  "exclude_patterns": ["**/*_test.go"]
}
```

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=git-mcp                  # -> $HOME/.local/bin/git-mcp
make install SERVERS=git-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/git-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=git-mcp                # use the same BINDIR/SUDO as for install
```

## Usage

```bash
git-mcp                                  # unrestricted: any repo_path is accepted
git-mcp --repository /path/to/my/repo    # restricted to one repository
git-mcp --ai-mode                        # JSON output + structured errors
git-mcp --output json                    # default output format
GIT_REPOSITORY=/path/to/my/repo GIT_AI_MODE=true git-mcp   # via environment
```

Every tool takes a `repo_path`; with `--repository` set, paths outside that repository (after symlink resolution) are rejected. No system `git` binary is needed.

## MCP client configuration

Claude Code:
```bash
claude mcp add git -- git-mcp --ai-mode --repository /path/to/my/repo
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop). GUI clients often do not inherit your shell `PATH`, so use the absolute path to the binary (e.g. `/Users/you/.local/bin/git-mcp`):
```json
{
  "mcpServers": {
    "git": {
      "command": "git-mcp",
      "args": ["--ai-mode", "--repository", "/path/to/my/repo"]
    }
  }
}
```

Use `"args": []` for unrestricted access, or set `"env": {"GIT_REPOSITORY": "/path/to/my/repo"}` instead of the flag. `--ai-mode` is recommended for LLM clients.

## MCP Inspector

```bash
npx @modelcontextprotocol/inspector git-mcp
```

## Examples

See [`../../examples/git-mcp`](../../examples/git-mcp) for a demo of interacting with this server using the Go MCP SDK.

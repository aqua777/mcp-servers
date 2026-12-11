# Kubernetes MCP Server (Golang)

A read-only Kubernetes MCP server served over stdio or Streamable HTTP. It lets an AI agent inspect pods, events, logs, rollouts and metrics of the cluster selected by your kubeconfig, without a shell and without any ability to change the cluster. See [`docs/architecture/k8s-mcp.md`](../../docs/architecture/k8s-mcp.md) for the design.

## Features

- **Read-only by construction** - no write tools exist, and the client-go transport rejects every non-`GET` request before it leaves the process.
- **Your identity, your permissions** - all connection details (server, CA, client certs, tokens, proxy, impersonation, exec credential plugins such as `aws` / `gke-gcloud-auth-plugin`) come from the standard kubeconfig; there are no flags for them.
- **Switchable context** - `k8s_use_context` changes the active context in memory only; the kubeconfig file is never written.
- **Secrets are never read** - `Secret` objects are refused without contacting the API server; Pod specs return secret references by name only.
- **Bounded output** - log and non-log output are capped, with an explicit truncation marker.
- **Two transports** - stdio (spawned by the agent) or Streamable HTTP at `/mcp` (started by you first), with a bearer token and per-session context state.
- **Compact output** - responses are token-efficient text by default (tab-separated tables, curated Pod/Node summaries, cleaned YAML, grouped events); JSON on request with `format=json`. `--ai-mode` adds structured (JSON) errors.

## Configuration

| Flag | Short | Env Var | Description |
|------|-------|---------|-------------|
| `--kubeconfig` | | `KUBECONFIG` (standard loading rules, including colon-separated lists) | Explicit kubeconfig path, as `kubectl --kubeconfig` |
| `--context` | | `K8S_CONTEXT` | Initial context (default: kubeconfig `current-context`) |
| `--allowed-contexts` | | `K8S_ALLOWED_CONTEXTS` | Restrict which contexts may be active or switched to; repeatable or comma-separated |
| `--allowed-namespaces` | | `K8S_ALLOWED_NAMESPACES` | Restrict reads to these namespaces; repeatable or comma-separated. Cluster-scoped kinds (other than namespaces) and `all_namespaces` are refused |
| `--output` | `-o` | `K8S_OUTPUT_FORMAT` | Default output format: `text` or `json` (default `text`) |
| `--ai-mode` | `-a` | `K8S_AI_MODE` | Structured (JSON) errors; output stays compact text |
| `--request-timeout` | | `K8S_REQUEST_TIMEOUT` | Timeout per API call, Go duration, e.g. `30s`, `1m` (default `30s`) |
| `--default-tail-lines` | | | Log lines returned when `tail_lines` is omitted, positive integer (default `200`) |
| `--max-log-bytes` | | | Log output cap, positive integer bytes (default `262144`) |
| `--max-output-bytes` | | | Non-log output cap, positive integer bytes (default `262144`) |
| `--transport` | | `K8S_TRANSPORT` | `stdio` (default) or `http`; anything else is a startup error |
| `--listen` | | `K8S_LISTEN` | HTTP bind address, HTTP mode only (default `127.0.0.1:8080`) |
| `--auth-token` | | `K8S_MCP_AUTH_TOKEN` | Bearer token required on `/mcp`, HTTP mode only. Mandatory when `--listen` is not loopback |
| `--session-timeout` | | `K8S_SESSION_TIMEOUT` | Idle MCP session expiry, Go duration such as `90s` or `2h`, HTTP mode only (default `30m`) |

Numeric flags are validated only when provided: an explicit zero or negative value, or `--output yaml`, is a startup error. Positional arguments are rejected. `klog` output from client-go goes to stderr; stdout carries only MCP frames. SIGINT and SIGTERM stop the server (in HTTP mode: graceful shutdown, then open streams are closed).

The four HTTP flags are ignored with a warning on stderr when `--transport stdio` is used.

## Tools Exposed

| Tool | Description |
|------|-------------|
| `k8s_list_contexts` | Lists kubeconfig contexts, marking the active and allowed ones |
| `k8s_use_context` | Switches the active context (in memory only; the one stateful tool) |
| `k8s_api_resources` | Discovers resource kinds, short names and scope as grouped lines (`apps/v1 namespaced: deployments (deploy), ...`); `name_contains` filter; incomplete discovery is reported once; the default hides kinds without get/list and collapses large groups (use `api_group` / `name_contains` to expand) |
| `k8s_get_resources` | Lists or gets any resource kind (`output`: `summary` or `full`); `problems_only=true` (pods only) lists just unhealthy pods (not ready, failed, or restarted within the last hour) with the reason, most restarts first; `limit` caps rows (default 50, `-1` = all); not combinable with `name`, `continue` or `output=full` |
| `k8s_describe` | Object plus its events and owned children one level down; for a Node, also an Allocated section (requests and limits against allocatable, pod count) and a Pods on node section (`node_pods`, default 15, `-1` = all; lines show `req cpu` / `req mem`, the pod requests, not usage) |
| `k8s_get_logs` | Container logs for a `pod`, a `workload` (`deployment/web`, unhealthy pods first, `max_pods`) or a `label_selector`; `all_containers`, `previous`, `tail_lines`, `since`, `timestamps`, `max_line_bytes` (default 400), server-side `grep` (`ignore_case`, `invert`); no `follow` |
| `k8s_get_events` | Events, optionally for one object or warnings only; newest `limit` (default 100); grouped by message with counts and first/last seen unless an object is given or `group_by=none` |
| `k8s_top` | Pod or node CPU/memory usage from the metrics API, sorted (`sort_by` cpu\|memory\|name, plus `pressure` for nodes: highest of CPU% and MEM% of allocatable), `limit` (default 25, `-1` = all), one row per pod (`containers=true` for per container), with percentages of requests, limits and node allocatable; node tables state a shared domain suffix once in a `NAME: suffix "..." stripped` line |
| `k8s_rollout_status` | Rollout verdict for a Deployment, StatefulSet or DaemonSet |
| `k8s_service_check` | Why a Service does or does not reach pods: EndpointSlices, matching pods and readiness reasons, port checks, verdict OK / DEGRADED / BROKEN with findings; when the selector matches no pods, info findings name near misses (pods matching all but one selector label) and labels no pod carries |

Every tool except `k8s_use_context` is annotated `readOnlyHint: true`. Every response carries the active context and cluster.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=k8s-mcp                  # -> $HOME/.local/bin/k8s-mcp
make install SERVERS=k8s-mcp BINDIR=/usr/local/bin SUDO=sudo   # custom location
```

`BINDIR` defaults to `$HOME/.local/bin`; it is created if missing and a hint is printed if it is not in your `PATH`. See the [top-level README](../../README.md#installation) for details.

Alternatively, with the Go toolchain only: `go install github.com/aqua777/mcp-servers/cmd/k8s-mcp@latest` (installs into `$(go env GOBIN)` or `$(go env GOPATH)/bin`).

### Uninstallation

```bash
make uninstall SERVERS=k8s-mcp                # use the same BINDIR/SUDO as for install
```

## Usage

Prerequisite: a working kubeconfig (`~/.kube/config` or `KUBECONFIG`) for the cluster you want to inspect.

```bash
k8s-mcp --ai-mode                                  # current kubeconfig context
k8s-mcp --kubeconfig ~/.kube/config --context staging --allowed-namespaces web,api
```

### MCP client configuration (stdio)

```bash
# Claude Code: the agent spawns the server
claude mcp add k8s -- k8s-mcp --ai-mode
```

`mcp_config.json` (Windsurf) / `claude_desktop_config.json` (Claude Desktop); GUI clients often do not inherit your shell `PATH`, so use the absolute path to the binary:
```json
{
  "mcpServers": {
    "k8s": { "command": "k8s-mcp", "args": ["--ai-mode"] }
  }
}
```

### MCP Inspector

```bash
npx @modelcontextprotocol/inspector k8s-mcp --ai-mode
```

### HTTP mode

Start the server first, then point the agent at it:

```bash
# Prefer the environment variable: see the security notes below
K8S_MCP_AUTH_TOKEN=s3cret k8s-mcp --transport http --listen 127.0.0.1:8080 --ai-mode

# Register with Claude Code (http: the agent connects to the running server)
claude mcp add --transport http k8s http://127.0.0.1:8080/mcp --header "Authorization: Bearer s3cret"
```

The endpoint is `/mcp`; `GET /healthz` answers `200 ok` without authentication and is meant for liveness probes. Each MCP session gets its own server instance, so `k8s_use_context` in one session never affects another. Sessions idle for longer than `--session-timeout` are closed.

### HTTP security notes

- **Loopback by default.** `--listen` defaults to `127.0.0.1:8080`. On a loopback bind the token is optional, but requests whose `Host` header is not loopback are rejected (DNS-rebinding protection).
- **Non-loopback needs a token.** Binding to anything else (for example `0.0.0.0:8080`) without `--auth-token` / `K8S_MCP_AUTH_TOKEN` is a startup error. A request without a matching `Authorization: Bearer <token>` header gets `401`; the comparison is constant-time.
- **Token in the process list.** A value passed as `--auth-token` on the command line is visible to other local users in the process list (`ps`). Prefer the `K8S_MCP_AUTH_TOKEN` environment variable.
- **No TLS.** The server speaks plain HTTP and the token travels in clear text. Do not expose it directly; terminate TLS in a reverse proxy (nginx, Caddy, an ingress) in front of it.
- **Whoever can reach the port acts with your kubeconfig identity** (read-only, but with your read permissions). Keep it on loopback unless you need otherwise.
- Not supported: SSE transport, CORS, rate limiting, multiple tokens.

## Operation log

In HTTP mode the server writes one line to **stdout** for every tool call, so you can watch what an agent does from the terminal that runs the server. Diagnostics (startup line, errors) stay on stderr.

```
time=2026-12-10T16:42:07.113+01:00 level=INFO msg="k8s operation" session=3fa9c1d2 tool=k8s_get_resources context=prod-eu kind=pods namespace=payments label_selector="app=web" outcome=ok duration=41.2ms
time=2026-12-10T16:42:09.870+01:00 level=WARN msg="k8s operation" session=3fa9c1d2 tool=k8s_get_logs context=prod-eu pod=web-7d9f namespace=payments container=app previous=true tail_lines=100 outcome=error duration=18ms
```

What is logged: a short tag of the MCP session (a hash, not the session ID), the tool, the active context, the target arguments of the call (kind, name, namespace, selectors, pod, container, limits and similar), the outcome (`ok`, or `error` at WARN level) and the duration. Values are length-capped and cannot inject extra lines. Label and field selector values whose key looks secret-bearing (for example `password=...`) are shown as `***`.

What is not logged: results, log contents, error messages, `continue` tokens, the bearer token, the cluster URL, the kubeconfig user, the session ID, and non-tool requests (`initialize`, `tools/list`, health checks, rejected `401` requests).

There is no flag for it: it is always on in HTTP mode. In stdio mode nothing is logged, because stdout carries the MCP protocol frames.

## Permissions notes

The server can do exactly what the kubeconfig identity can read. Use a read-only user or role for incident work; `--allowed-contexts` and `--allowed-namespaces` add a further client-side restriction but do not replace RBAC. Pod `env[].value` literals are returned unredacted.

## Testing

Unit tests cover flag and environment mapping, validation, positional argument rejection, klog redirection, and HTTP mode (bearer auth, Host guard, per-session isolation, session expiry, graceful shutdown with an open stream). Exec-plugin credential flow, real TLS to a live API server, signal-driven shutdown of the real process and real exposure on non-loopback interfaces are verified manually.

```bash
go test -p=1 -count=1 -cover ./cmd/k8s-mcp ./core/pkg/tools/k8s
```

The example client talks to either transport: set `K8S_MCP_URL` (and optionally `K8S_MCP_TOKEN`, sent as a bearer token) to connect to a running HTTP server; otherwise it spawns the server over stdio.

See also [`examples/k8s-mcp`](../../examples/k8s-mcp) and [`docs/parity.md`](../../docs/parity.md).

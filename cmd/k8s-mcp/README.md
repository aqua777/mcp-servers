# Kubernetes MCP Server (Golang)

A read-only Kubernetes MCP server served over stdio. It lets an AI agent inspect pods, events, logs, rollouts and metrics of the cluster selected by your kubeconfig, without a shell and without any ability to change the cluster. HTTP transport is deferred to a follow-up sprint (see [`docs/architecture/k8s-mcp.md`](../../docs/architecture/k8s-mcp.md)).

## Features

- **Read-only by construction** - no write tools exist, and the client-go transport rejects every non-`GET` request before it leaves the process.
- **Your identity, your permissions** - all connection details (server, CA, client certs, tokens, proxy, impersonation, exec credential plugins such as `aws` / `gke-gcloud-auth-plugin`) come from the standard kubeconfig; there are no flags for them.
- **Switchable context** - `k8s_use_context` changes the active context in memory only; the kubeconfig file is never written.
- **Secrets are never read** - `Secret` objects are refused without contacting the API server; Pod specs return secret references by name only.
- **Bounded output** - log and non-log output are capped, with an explicit truncation marker.
- **Dual output formats** - text or JSON; `--ai-mode` defaults to JSON and structured errors.

## Configuration

| Flag | Short | Env Var | Description |
|------|-------|---------|-------------|
| `--kubeconfig` | | `KUBECONFIG` (standard loading rules, including colon-separated lists) | Explicit kubeconfig path, as `kubectl --kubeconfig` |
| `--context` | | `K8S_CONTEXT` | Initial context (default: kubeconfig `current-context`) |
| `--allowed-contexts` | | `K8S_ALLOWED_CONTEXTS` | Restrict which contexts may be active or switched to; repeatable or comma-separated |
| `--allowed-namespaces` | | `K8S_ALLOWED_NAMESPACES` | Restrict reads to these namespaces; repeatable or comma-separated. Cluster-scoped kinds (other than namespaces) and `all_namespaces` are refused |
| `--output` | `-o` | `K8S_OUTPUT_FORMAT` | Default output format: `text` or `json` (default `text`) |
| `--ai-mode` | `-a` | `K8S_AI_MODE` | JSON output and structured errors by default |
| `--request-timeout` | | `K8S_REQUEST_TIMEOUT` | Timeout per API call, Go duration, e.g. `30s`, `1m` (default `30s`) |
| `--default-tail-lines` | | | Log lines returned when `tail_lines` is omitted, positive integer (default `200`) |
| `--max-log-bytes` | | | Log output cap, positive integer bytes (default `262144`) |
| `--max-output-bytes` | | | Non-log output cap, positive integer bytes (default `262144`) |

Numeric flags are validated only when provided: an explicit zero or negative value, or `--output yaml`, is a startup error. Positional arguments are rejected. `klog` output from client-go goes to stderr; stdout carries only MCP frames. SIGINT and SIGTERM stop the server.

## Tools Exposed

| Tool | Description |
|------|-------------|
| `k8s_list_contexts` | Lists kubeconfig contexts, marking the active and allowed ones |
| `k8s_use_context` | Switches the active context (in memory only; the one stateful tool) |
| `k8s_api_resources` | Discovers resource kinds, short names and scope |
| `k8s_get_resources` | Lists or gets any resource kind (`output`: `summary` or `full`) |
| `k8s_describe` | Object plus its events and owned children one level down |
| `k8s_get_logs` | Container logs (`previous`, `tail_lines`, `since`; no `follow`) |
| `k8s_get_events` | Events, optionally for one object or warnings only |
| `k8s_top` | Pod or node CPU/memory usage from the metrics API |
| `k8s_rollout_status` | Rollout verdict for a Deployment, StatefulSet or DaemonSet |

Every tool except `k8s_use_context` is annotated `readOnlyHint: true`. Every response carries the active context and cluster.

## Usage

```bash
go build -o /tmp/k8s-mcp ./cmd/k8s-mcp
/tmp/k8s-mcp --ai-mode
/tmp/k8s-mcp --kubeconfig ~/.kube/config --context staging --allowed-namespaces web,api

# Register with Claude Code
claude mcp add k8s -- /tmp/k8s-mcp --ai-mode
```

## Permissions notes

The server can do exactly what the kubeconfig identity can read. Use a read-only user or role for incident work; `--allowed-contexts` and `--allowed-namespaces` add a further client-side restriction but do not replace RBAC. Pod `env[].value` literals are returned unredacted.

## Testing

Unit tests cover flag and environment mapping, validation, positional argument rejection and klog redirection. Exec-plugin credential flow, real TLS to a live API server and signal-driven shutdown are verified manually.

```bash
go test -p=1 -count=1 -cover ./cmd/k8s-mcp ./core/pkg/tools/k8s
```

See also [`examples/k8s-mcp`](../../examples/k8s-mcp) and [`docs/parity.md`](../../docs/parity.md).

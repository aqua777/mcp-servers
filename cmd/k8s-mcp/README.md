# Kubernetes MCP Server (`k8s-mcp`)

A read-only MCP server that gives an AI agent kubectl-like inspection of a Kubernetes cluster. It is Go-only (there is no reference implementation), serves **Streamable HTTP** at `/mcp` (no stdio), and uses your kubeconfig.

## What it provides

Every tool requires `verbosity`: `minimal`, `standard` or `full`.

| Tool | Description |
|------|-------------|
| `api_versions` | API group/versions served by the cluster (TSV) |
| `api_resources` | API resources, filterable by `apiGroup`, `namespaced`, `verbs` (TSV) |
| `get` | A list as TSV (`labelSelector`, `fieldSelector`, `limit`, at most 1000 rows) or one object by `name` as YAML |
| `describe` | One object as structured YAML: summary header, object, owner references, pod container statuses, events. `standard` is a summary, `full` is the complete object (see [describe output](#describe-output)) |
| `explain` | Resource schema or a dotted `fieldPath` from the OpenAPI v3 document (YAML) |
| `logs` | Pod logs as text, at most 1 MiB; `container` (required for multi-container pods), `previous`, `tailLines`, `sinceSeconds`, `timestamps` |
| `top` | Node or pod CPU/memory from `metrics.k8s.io` (TSV); needs metrics-server |

Namespaced resources need `namespace` (or `allNamespaces` for lists); the kubeconfig namespace is never used. Secret `data`/`stringData` values are always redacted. Pod logs are returned verbatim and may contain secrets.

## describe output

`describe` returns structured YAML whose size depends on `verbosity`:

- `minimal`: identity and owner references only.
- `standard`: a **summary**, not the whole object. It has a `summary` header, a trimmed `object`, `ownerReferences`, `containerStatuses` (Pods) and `events`.
- `full`: the **complete object** (managedFields and the last-applied annotation are still removed, Secret values are still redacted), with complete container status entries and events.

The `standard` summary is built from two kind-agnostic mechanisms, with no per-kind field mapping:

1. `summary` is an ordered list of single-key maps, one per column of the object's server-side Table (the columns `kubectl get -o wide` shows, and the declared printer columns for CRDs), in the server's column order, without the `Name` column. Cells are strings.

   ```yaml
   summary:
   - Ready: 3/3
   - Age: 41d
   - Containers: app,sidecar
   ```

2. `object` is trimmed: every `annotations` map is removed at every depth, and maps and lists nested deeper than `MaxDescribeDepth` (3, counted in map keys from the root; lists add no depth) are replaced by `<N fields>` or `<N items>` placeholders (for example `containers: <7 items>`). Scalars, empty maps and empty lists are kept. For Pods, `object.status.containerStatuses` and `initContainerStatuses` are omitted because the top-level `containerStatuses` block carries them; `status.ephemeralContainerStatuses` stays in `object` (the block does not render it) and is subject to the depth cap.

Consequences: a Pod's `resources.limits` and `valueFrom` show as placeholders, a CRD field literally named `annotations` is dropped, and wide shallow content is not shortened. Use `verbosity=full` for the complete object.

`standard` makes one extra API request (the Table of the object, selected by `metadata.name`). If it fails (aggregated API without Table support, missing `list` permission, no or several matching rows, a row for another object), `describe` still succeeds, omits `summary` and adds a content block `# warning: summary unavailable: <reason>`. A cancelled or timed-out request fails the call. `minimal` and `full` make no Table request.

### Measuring the reduction on a real cluster

This is a manual step, not part of the tests.

1. Start `k8s-mcp --kubeconfig <file> --context <ctx> --listen 127.0.0.1:8080`.
2. With any MCP client (for example the MCP Inspector), call `describe` with `resource=deployments`, `name=<deployment>`, `namespace=<ns>` at `full` and at `standard`.
3. Count the lines of the first content block of each result (`wc -l`) and compare. The estimate for a Deployment with 7 containers and 8 volumes is about 300 lines down to roughly 60-80; record the actual counts.
4. Repeat for one Pod, one CRD instance and one Secret; confirm the Secret shows only `<redacted>` values.
5. Note any `# warning: summary unavailable` blocks and their reason.

## Installation

From the repository root (requires Go 1.24+):

```bash
make install SERVERS=k8s-mcp
```

or `go install github.com/aqua777/mcp-servers/cmd/k8s-mcp@latest`.

## Usage

```bash
k8s-mcp --kubeconfig ~/.kube/config --context dev --listen 127.0.0.1:8080
```

| Flag | Environment | Default | Description |
|------|-------------|---------|-------------|
| `--kubeconfig` | `K8S_MCP_KUBECONFIG` | `$KUBECONFIG`, then `~/.kube/config` | Kubeconfig file |
| `--context` | `K8S_MCP_CONTEXT` | current-context | Kube context |
| `--listen` | `K8S_MCP_LISTEN` | `127.0.0.1:8080` | `host:port` to bind; the endpoint is `http://<listen>/mcp` |

The endpoint has no authentication. A non-loopback `--listen` logs a warning and exposes cluster read access (including logs) to the network.

## Logging

All server output goes to **stdout** as logfmt, one line per entry, in a single format. Every line starts with the same two fields:

| Field | Meaning |
|-------|---------|
| `ts` | UTC time, millisecond precision (for an operation line: when the request was received) |
| `level` | `INFO` normal operation; `WARN` something needs attention but the server continues (a non-loopback bind, a forced close at shutdown, a failed tool call); `ERROR` a fault of the server itself (fatal exit, failure to build a session) |

Lifecycle lines then carry `event="..."`:

```
ts=2026-12-11T18:45:36.123Z level=INFO event="serving MCP Streamable HTTP on http://127.0.0.1:9090/mcp"
ts=2026-12-11T18:50:02.481Z level=INFO event="shutting down: stopping the MCP server"
ts=2026-12-11T18:50:02.483Z level=INFO event="server stopped"
```

A fatal startup error is logged as `level=ERROR event="fatal: ..."` and the process exits with status 1.

### Shutdown

Ctrl-C or SIGTERM stops the server: open MCP streams are ended and tool calls still running are cancelled (their clients see an error), then the server waits up to 5 seconds for connections to close and closes any that remain. This is a normal exit (status 0) that logs the two INFO lines above; a forced close adds a `level=WARN` line saying so, not an error.

### Operation log

Every tool call also produces one line, written after the call completes. It is `INFO` when the call succeeded and `WARN` when it failed.

```
ts=2026-12-11T18:40:01.123Z level=INFO op=get namespace=kube-system resource=pods labelSelector="app=web" limit=5 verbosity=standard duration=12.345ms status=OK
ts=2026-12-11T18:40:07.480Z level=WARN op=get namespace=- resource=pods verbosity=minimal duration=310µs status=FAIL error="invalid namespace scope: pods is namespaced; supply namespace or allNamespaces=true"
```

| Field | Meaning |
|-------|---------|
| `op` | Tool name (`get`, `describe`, `logs`, `explain`, `top`, `api_resources`, `api_versions`) |
| `namespace` | The namespace, `ALL` for `allNamespaces`, or `-` when the call names none (cluster-scoped resources, discovery tools) |
| `resource`, `name` | Resource type and object name; for `logs`, `resource=pod` and `name` is the pod, with `container` when given |
| search parameters | Only those supplied: `labelSelector`, `fieldSelector`, `apiGroup`, `namespaced`, `verbs`, `fieldPath`, `limit`, `tailLines`, `sinceSeconds`, `previous`, `timestamps` |
| `verbosity` | The requested verbosity |
| `duration` | From receiving the request until the handler returned its result |
| `status` | `OK`, or `FAIL` followed by `error="..."` with the error message |

Values containing whitespace, quotes, `=`, control characters or invalid UTF-8 are quoted, so each entry is exactly one line. Log lines never contain Secret data or tool output, only the request parameters and the error text. Requests rejected by the transport before reaching a tool (malformed JSON-RPC) are not logged.

Required RBAC is read access (`get`, `list`) to the inspected resources, `pods/log`, `events` and `metrics.k8s.io`.

## Example client

`examples/k8s-mcp` connects to a running server and calls `api_versions` and `get`:

```bash
cd examples && go run ./k8s-mcp --endpoint http://127.0.0.1:8080/mcp
```

See [`docs/parity.md`](../../docs/parity.md) for the comparison with kubectl.

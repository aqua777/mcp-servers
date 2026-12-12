# Kubernetes MCP Server (`k8s-mcp`)

A read-only MCP server that gives an AI agent kubectl-like inspection of a Kubernetes cluster. It is Go-only (there is no reference implementation), serves **Streamable HTTP** at `/mcp` (no stdio), and uses your kubeconfig.

## What it provides

Every tool requires `verbosity`: `minimal`, `standard` or `full`.

| Tool | Description |
|------|-------------|
| `api_versions` | API group/versions served by the cluster (TSV) |
| `api_resources` | API resources, filterable by `apiGroup`, `namespaced`, `verbs` (TSV) |
| `get` | A list as TSV (`labelSelector`, `fieldSelector`, `limit`, at most 1000 rows) or one object by `name` as YAML |
| `describe` | One object as structured YAML: summary header, object, owner references, pod containers, events. `standard` is a summary, `full` is the complete object (see [describe output](#describe-output)) |
| `explain` | Resource schema or a dotted `fieldPath` from the OpenAPI v3 document (YAML) |
| `logs` | Pod logs as text, at most 1 MiB; `container` (required for multi-container pods), `previous`, `tailLines`, `sinceSeconds`, `timestamps` |
| `top` | Node or pod CPU/memory from `metrics.k8s.io` (TSV), optional `sortBy`; needs metrics-server (see [top output](#top-output)) |

Namespaced resources need `namespace` (or `allNamespaces` for lists); the kubeconfig namespace is never used. Secret `data`/`stringData` values are always redacted. Pod logs are returned verbatim and may contain secrets.

## describe output

`describe` returns structured YAML whose size depends on `verbosity`:

- `minimal`: identity and owner references only.
- `standard`: a **summary**, not the whole object. Top-level keys appear in this fixed order, the one-glance answer first: `summary`, `object`, `ownerReferences`, `containerStatuses` (Pods), `events`. Absent keys are skipped.
- `full`: the **complete object** (managedFields and the last-applied annotation are still removed, Secret values are still redacted), with complete container status entries and every event, keys in alphabetical order.

The `standard` output has four parts. The only kind-specific code is the core v1 Pod container view (3); the rest is driven by column names or values:

1. `summary` is an ordered list of single-key maps, one per column of the object's server-side Table (the columns `kubectl get -o wide` shows, and the declared printer columns for CRDs), in the server's column order, without the `Name` column. Cells are strings.

   ```yaml
   summary:
   - Ready: 3/3
   - Age: 41d
   - Containers: app,sidecar
   ```

2. `object` is trimmed: every `annotations` map is removed at every depth, and maps and lists nested deeper than `MaxDescribeDepth` (3, counted in map keys from the root; lists add no depth) are replaced by `<N fields>` or `<N items>` placeholders (for example `containers: <7 items>`). Scalars, empty maps and empty lists are kept. For Pods, `object.spec.containers`, `initContainers`, `ephemeralContainers` and `object.status.containerStatuses`, `initContainerStatuses`, `ephemeralContainerStatuses` are omitted from `object`; the top-level `containerStatuses` list replaces them.

3. `containerStatuses` (Pods only) has one short entry per container, in the order init, regular, ephemeral. Each entry merges the container spec with its status: `name`, `image`, `type` (`init`, `sidecar` for an init container with `restartPolicy: Always`, `ephemeral`; absent for regular containers), `ready`, `restartCount`, `state`, `lastState`, `requests` and `limits`. A container without a status yet (Pending Pod) still has an entry without the status keys. `state` and `lastState` are one-line strings such as `running startedAt=2026-12-10T09:00:00Z` or `terminated reason=Error exitCode=1 finishedAt=...`; `requests` and `limits` are strings such as `cpu=100m memory=128Mi`. Args, ports, probes, env, mounts, security contexts, `containerID`, `imageID`, `started` and the state `message` are not shown; use `full`.

4. `events` are collapsed: events of the object with the same namespace, type, reason and message are one entry with `count` (the sum), `firstTimestamp` and `lastTimestamp` (the newest). At most 100 groups (the newest) are kept. `full` lists every raw event.

Consequences: a CRD field literally named `annotations` is dropped, and wide shallow content is not shortened. Use `verbosity=full` for the complete object.

`standard` makes one extra API request (the Table of the object, selected by `metadata.name`). If it fails (aggregated API without Table support, missing `list` permission, no or several matching rows, a row for another object), `describe` still succeeds, omits `summary` and adds a content block `# warning: summary unavailable: <reason>`. A cancelled or timed-out request fails the call. `minimal` and `full` make no Table request.

## top output

`top` reads `metrics.k8s.io/v1beta1`. At `standard` memory is shown in Mi (Gi from 1 Gi, Ki below 1 Mi, for example `414Mi`, `1.5Gi`); `full` shows the exact binary quantity (`423784Ki`). CPU is in millicores.

- `top nodes` at `standard` and `full` (`standard` columns: `NAME`, `CPU(cores)`, `CPU%`, `MEMORY(bytes)`, `MEMORY%`; `full` columns: `NAME`, `CPU(cores)`, `CPU%`, `MEMORY(bytes)`, `MEMORY%`, `TIMESTAMP`, `WINDOW`). Percentages are relative to node `status.allocatable` (truncated to a whole number) and need one extra node request. If allocatable cannot be read (for example Forbidden), the call still succeeds at `standard` and `full`, the percentage cells are empty and a `# warning: node allocatable unavailable: <reason>` block is added. A cancelled request or an unparsable quantity still fails the call. `minimal` makes no node request and shows no percentages or warning.
- `sortBy` (optional): `name` (default, namespace then name), `cpu` or `memory` (highest usage first; a pod's usage is the sum over its containers). Sorting happens before the 1000-row cut, so the cut keeps the heaviest rows. `sortBy` applies to lists only: it is rejected together with a `name` input, and a value other than the three is rejected, both as an invalid argument before any API call.

## get events

Listing events (a Table with the columns Last Seen, Type, Reason, Object, Message, First Seen and Count) at `standard` collapses rows with the same namespace, type, reason, object and message into one row and shows `LAST SEEN, TYPE, REASON, OBJECT, MESSAGE, FIRST SEEN, COUNT`: `COUNT` is the sum, `LAST SEEN` the smallest and `FIRST SEEN` the largest parsable age. Ages are compared from the kubectl age text, so they can be off by one display unit; counts are exact. Collapse is per page, before the row cap. `minimal` and `full` list every row.

### Measuring the reduction on a real cluster

This is a manual step, not part of the tests.

1. Start `k8s-mcp --kubeconfig <file> --context <ctx> --listen 127.0.0.1:8080`.
2. With any MCP client (for example the MCP Inspector), call `describe` on a pod of Deployment `platform-infrastructure/stargate-dev` (7 containers) at `standard` and at `full`. Count the lines of the first content block of each result (`wc -l`). Before the operator-output sprint `standard` was about 420 lines; record the actual counts. The hermetic fixture (a 10-container Pod with 12 events) goes from 540 to 127 lines, but that is a fixture figure, not a measurement of your pod; if the real pod stays above about 200 lines, the remaining cost is `status.conditions`, labels and `spec` scalars.
3. Call `top` for `nodes`, and for `pods` (`sortBy=memory`, one namespace) at `standard`; confirm Mi/Gi values and the node percentages.
4. Call `get` with `resource=events` for the namespace at `standard` and at `full`; record the row counts.
5. Also try one Deployment, one CRD instance and one Secret (the Secret shows only `<redacted>` values).
6. Note any `# warning: ` blocks (summary unavailable, node allocatable unavailable) and their reasons.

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

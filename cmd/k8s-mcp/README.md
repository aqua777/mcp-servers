# Kubernetes MCP Server (`k8s-mcp`)

A read-only MCP server that gives an AI agent kubectl-like inspection of a Kubernetes cluster. It is Go-only (there is no reference implementation), serves **Streamable HTTP** at `/mcp` (no stdio), and uses your kubeconfig.

## What it provides

Every tool requires `verbosity`: `minimal`, `standard` or `full`.

| Tool | Description |
|------|-------------|
| `api_versions` | API group/versions served by the cluster (TSV) |
| `api_resources` | API resources, filterable by `apiGroup`, `namespaced`, `verbs` (TSV) |
| `get` | A list as TSV (`labelSelector`, `fieldSelector`, `limit`, at most 1000 rows; at `standard` repeated events are collapsed, see [get events](#get-events)) or one object by `name` as YAML |
| `describe` | One object as structured YAML: summary header, object, owner references, pod containers, events. `standard` is a summary, `full` is the complete object (see [describe output](#describe-output)) |
| `explain` | Resource schema or a dotted `fieldPath` from the OpenAPI v3 document (YAML) |
| `logs` | Pod logs as text, at most 1 MiB; `container` (required for multi-container pods), `previous`, `tailLines`, `sinceSeconds`, `timestamps`; an empty result carries a warning block (see [logs output](#logs-output)) |
| `top` | Node or pod CPU/memory from `metrics.k8s.io` (TSV), ordered by `sortBy` (default `cpu`, highest first), pods capped at 100, optional `limit`; needs metrics-server (see [top output](#top-output)) |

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

2. `object` is trimmed: every `annotations` map is removed at every depth, and maps and lists nested deeper than `MaxDescribeDepth` (3, counted in map keys from the root; lists add no depth) are replaced by `<N fields>` or `<N items>` placeholders (for example `containers: <7 items>`). Scalars, empty maps and empty lists are kept. `object.metadata.ownerReferences` is removed for every kind; the top-level `ownerReferences` key is the only copy at `standard` (and at `minimal`). For Pods, `object.spec.containers`, `initContainers`, `ephemeralContainers` and `object.status.containerStatuses`, `initContainerStatuses`, `ephemeralContainerStatuses` are omitted from `object`; the top-level `containerStatuses` list replaces them. For Pods, `object.spec.volumes` is one string per volume, `<name> (<type>)`, where `<type>` is the volume's source key, for example `kube-api-access-x7k2p (projected)` or `data (emptyDir)`; the source body (`secretName`, `claimName`, `defaultMode`, `items`) is not shown. Pod templates inside workloads are not compacted: their `volumes` and `containers` are `<N items>` placeholders.

3. `containerStatuses` (Pods only) has one short entry per container, in the order init, regular, ephemeral. Each entry merges the container spec with its status: `name`, `image`, `type` (`init`, `sidecar` for an init container with `restartPolicy: Always`, `ephemeral`; absent for regular containers), `ready`, `restartCount`, `state`, `lastState`, `requests` and `limits`. A container without a status yet (Pending Pod) still has an entry without the status keys. `state` and `lastState` are one-line strings such as `running startedAt=2026-12-10T09:00:00Z` or `terminated reason=Error exitCode=1 finishedAt=...`; `requests` and `limits` are strings of `resource=quantity` pairs in alphabetical order, such as `cpu=100m ephemeral-storage=10Mi memory=128Mi`, in readable units: `memory`, `ephemeral-storage`, `storage` and `hugepages-*` as Ki/Mi/Gi (a value written as raw bytes or another unit is rounded, `22549999` is `22Mi`, `10500k` is `10Mi`; a canonical Ki, Mi, Gi, Ti, Pi or Ei value is kept as written), `cpu` as whole cores or millicores (`2`, `500m`, `1500m`; `0.5` is `500m`), and every other resource such as `nvidia.com/gpu` as its canonical quantity. A value that does not parse is shown as written. `full` keeps the spec text unchanged. Args, ports, probes, env, mounts, security contexts, `containerID`, `imageID`, `started` and the state `message` are not shown; use `full`.

4. `events` are collapsed: events of the object with the same namespace, type, reason and message are one entry with `count` (the sum), `firstTimestamp` and `lastTimestamp` (the newest). At most 100 groups (the newest) are kept. `full` lists every raw event.

Consequences: a CRD field literally named `annotations` is dropped, and wide shallow content is not shortened. Use `verbosity=full` for the complete object.

`standard` makes one extra API request (the Table of the object, selected by `metadata.name`). If it fails (aggregated API without Table support, missing `list` permission, no or several matching rows, a row for another object), `describe` still succeeds, omits `summary` and adds a content block `# warning: summary unavailable: <reason>`. A cancelled or timed-out request fails the call. `minimal` and `full` make no Table request.

## top output

`top` reads `metrics.k8s.io/v1beta1`. At `standard` memory is shown in Mi (Gi from 1 Gi, Ki below 1 Mi, for example `414Mi`, `1.5Gi`); `full` shows the exact binary quantity (`423784Ki`). CPU is in millicores.

- `top nodes` at `standard` and `full` (`standard` columns: `NAME`, `CPU(cores)`, `CPU%`, `MEMORY(bytes)`, `MEMORY%`; `full` columns: `NAME`, `CPU(cores)`, `CPU%`, `MEMORY(bytes)`, `MEMORY%`, `TIMESTAMP`, `WINDOW`). Percentages are relative to node `status.allocatable` (truncated to a whole number) and need one extra node request. If allocatable cannot be read (for example Forbidden), the call still succeeds at `standard` and `full`, the percentage cells are empty and a `# warning: node allocatable unavailable: <reason>` block is added. A cancelled request or an unparsable quantity still fails the call. `minimal` makes no node request and shows no percentages or warning.
- `top pods` columns: `minimal` `[NAMESPACE,] NAME`; `standard` `[NAMESPACE,] NAME, CPU(cores), MEMORY(bytes)`; `full` `[NAMESPACE,] NAME, CONTAINER, CPU(cores), MEMORY(bytes), TIMESTAMP, WINDOW` (one row per container). `NAMESPACE` is present only with `allNamespaces`.
- `sortBy` (optional, lists only): `cpu` (default when unset), `memory` or `name`. `cpu` and `memory` list the highest usage first (a pod's usage is the sum over its containers), ties by namespace, then name; `name` is ascending namespace, then name. The order applies to pods and nodes at every verbosity, including `minimal`, where only names are shown. The default order differs from server version 1.0.0, which listed rows by namespace and name: a client that relies on name order or parses rows by position must pass `sortBy=name`. `sortBy` is rejected together with `name` and a value other than the three is rejected, both as an invalid argument before any API call; a call with `name` and no `sortBy` is a single-object read.
- Container rows: at `full`, the container rows of each pod follow the same key as the pods (`cpu` or `memory` highest first, `name` ascending), ties by container name. With the default order the busiest container of the busiest pod comes first.
- Row cap and `limit`: a pod list (any scope) returns at most `MaxTopPods` = 100 pods, a node list at most 1000 nodes. The cut is applied after sorting, so with the default order the cap keeps the 100 heaviest pods by cpu. The cap counts pods, not rows: at `full` a capped list has one row per container. `limit` (optional, lists only) asks for fewer objects; `0` or omitted means not set. A `limit` above the cap (101 for pods, 1001 for nodes), a negative `limit`, and `limit` together with `name` are rejected as an invalid argument before any API call. When objects are dropped a block follows the table, for example `# warning: truncated: returned 100 of 2000 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name`; with `sortBy=name` it says `ordered by name` and suggests `sortBy=cpu or memory to keep the heaviest`. The metrics list is always fetched in full and sorted by the server; the cap bounds the output, not the API cost.

## get events

Listing events (a Table with the columns Last Seen, Type, Reason, Object, Message, First Seen and Count) at `standard` collapses rows with the same namespace, type, reason, object and message into one row and shows `LAST SEEN, TYPE, REASON, OBJECT, FIRST SEEN, COUNT, MESSAGE`, so the long `MESSAGE` is the last column: `COUNT` is the sum, `LAST SEEN` the smallest and `FIRST SEEN` the largest parsable age. Ages are compared from the kubectl age text, so they can be off by one display unit; counts are exact. Collapse is per page, before the row cap. `minimal` and `full` list every row; `full` keeps the server's columns and column order.

## logs output

`logs` returns the log text as the first content block. `minimal` returns only the text; `standard` and `full` add a metadata block (`standard`: `namespace`, `pod`, `container`, `bytes`, `truncated`; `full` also `previous`, `tailLines`, `sinceSeconds`, `timestamps`). A read that returns zero bytes keeps the first block empty and adds a block at every verbosity, after the metadata block, such as `# warning: no log output: container "app" of pod "web-1" wrote nothing to stdout or stderr; it may log to a file or another destination, or may not have logged yet; for a restarted container try previous=true`. With `sinceSeconds` the block names the window (`in the last 60 seconds`) and suggests a larger `sinceSeconds`; with `previous=true` it says `in its previous instance` and omits the `previous=true` hint. Output over 1 MiB is cut to the last full line with a truncation warning. Logs are application output and are not redacted.

## Tool inputs

Every property of every tool, as a client sees it in `tools/list` (descriptions are the schema text; `Required` is the schema `required` list). A test pins this set, so a changed input needs a deliberate edit.

| Tool | Property | Required | Description |
| --- | --- | --- | --- |
| `get` | `verbosity` | yes | Output detail: minimal, standard or full |
| `get` | `resource` | yes | Resource: plural, singular, kind, short name, or name.version.group |
| `get` | `name` | no | Object name; omit to list |
| `get` | `namespace` | no | Namespace (required for namespaced resources unless allNamespaces is set; must be empty for cluster-scoped) |
| `get` | `allNamespaces` | no | List across all namespaces (list only, namespaced resources) |
| `get` | `labelSelector` | no | Label selector, e.g. app=web,tier!=db (list only) |
| `get` | `fieldSelector` | no | Field selector, e.g. status.phase=Running (list only) |
| `get` | `limit` | no | Max rows (list only), at most 1000; omit for no caller limit |
| `describe` | `verbosity` | yes | Output detail: minimal, standard or full |
| `describe` | `resource` | yes | Resource: plural, singular, kind, short name, or name.version.group |
| `describe` | `name` | yes | Object name |
| `describe` | `namespace` | no | Namespace (required for namespaced resources; must be empty for cluster-scoped) |
| `logs` | `verbosity` | yes | Output detail: minimal, standard or full |
| `logs` | `namespace` | yes | Pod namespace |
| `logs` | `pod` | yes | Pod name |
| `logs` | `container` | no | Container name; required for multi-container pods |
| `logs` | `previous` | no | Logs of the previous container instance |
| `logs` | `tailLines` | no | Only the last N lines (N >= 0; omit for all) |
| `logs` | `sinceSeconds` | no | Only logs newer than N seconds (N >= 0; omit for all) |
| `logs` | `timestamps` | no | Prefix each line with its RFC3339 timestamp |
| `top` | `verbosity` | yes | Output detail: minimal, standard or full |
| `top` | `resource` | yes | nodes or pods (singular accepted) |
| `top` | `name` | no | Single node, or pod (needs namespace); omit to list; not with labelSelector, allNamespaces, sortBy or limit |
| `top` | `namespace` | no | Namespace (pods only; required with name, or use allNamespaces for a list) |
| `top` | `allNamespaces` | no | All namespaces (pods, list only) |
| `top` | `labelSelector` | no | Label selector (list only) |
| `top` | `sortBy` | no | Sort order: cpu (default), memory or name (lists only); cpu and memory list the highest first |
| `top` | `limit` | no | Max pods or nodes (list only); pods at most 100, nodes at most 1000 |
| `explain` | `verbosity` | yes | Output detail: minimal, standard or full |
| `explain` | `resource` | yes | Resource: plural, singular, kind, short name, or name.version.group |
| `explain` | `fieldPath` | no | Dotted field path, e.g. spec.containers; omit for the resource root |
| `api_resources` | `verbosity` | yes | Output detail: minimal, standard or full |
| `api_resources` | `apiGroup` | no | Only resources in this API group (e.g. apps); omit for all groups, including core (the core group cannot be selected) |
| `api_resources` | `namespaced` | no | true: namespaced only; false: cluster-scoped only; omit for both |
| `api_resources` | `verbs` | no | Only resources supporting all of these verbs (e.g. list, delete); entries must not be empty |
| `api_versions` | `verbosity` | yes | Output detail: minimal, standard or full |

The `verbosity` text is generated from the list of valid values, and the `sortBy` text names every valid value; tests fail when the text and the lists disagree. The schema has no JSON-schema `enum` for these two properties. The `api_resources` `apiGroup` filter cannot select the core group.

## Upgrading

The server builds its tool list when a session starts, so it always serves the tool descriptions and input schemas of its own version. MCP clients may cache the tool list and descriptions for the life of a connection or longer, and a cached list does not show new inputs (for example `top.limit`) or new descriptions. After upgrading the server, reconnect the MCP client or restart the client session, then check that `initialize` reports server version `1.1.0` (`ServerInfo.Version`) and that `tools/list` shows `limit` on `top`. The server advertises `tools.listChanged` but never changes its tool set while running, so it sends no list-changed notification.

## Measuring the reduction on a real cluster

This is a manual step, not part of the tests. The hermetic fixtures give only fixture figures, which the demo prints (`go test -run '^TestDemoOutput2Phase5$' -v ./core/pkg/tools/k8s`): the line counts of `describe pods` at `standard` of the operator fixture before and after the volume and `ownerReferences` compaction, and the lines and bytes of `top pods allNamespaces` over 2000 fixture pods. They are not measurements of a live pod. A live pod is expected to shrink less (estimate: `status.conditions`, labels and `spec` scalars remain); the figure of about 240 lines for the 7-container pod at `standard` with server version 1.0.0 is an estimate taken from the sprint spec, not a recorded measurement.

1. Start `k8s-mcp --kubeconfig <file> --context <ctx> --listen 127.0.0.1:8080`.
2. With any MCP client (for example the MCP Inspector), call `describe` on a pod of Deployment `platform-infrastructure/stargate-dev` at `standard`; record `wc -l` of the first content block and the lines taken by `volumes:` and `labels:`.
3. Call `top` for `pods` with `allNamespaces=true` at `standard` with `sortBy` unset: confirm the first row is the heaviest by cpu, and record the bytes and the warning. Repeat with `sortBy=memory`, `sortBy=name` and `limit=10`.
4. Call `top` for the 7-container pod at `full` and confirm the container rows follow the sort key, ties by container name.
5. Check `containerStatuses` `requests` and `limits` of the 7-container pod for readable units (no raw byte counts).
6. Call `get` with `resource=events` for the namespace at `standard`; confirm `MESSAGE` is the last column. Call `logs` of a container that prints nothing (or with `sinceSeconds=1` on a quiet one) and confirm the warning block.
7. Call `tools/list` and compare the descriptions and properties of all 7 tools with the table in [Tool inputs](#tool-inputs). After upgrading a running server, reconnect the client (see [Upgrading](#upgrading)) and confirm `limit` on `top` and server version `1.1.0`.
8. Note any `# warning: ` blocks and their reasons.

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

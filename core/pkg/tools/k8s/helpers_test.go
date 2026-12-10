package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Coverage exceptions (hard to simulate, documented per AGENTS.md):
//
//  1. buildClientSet error branches: kubernetes.NewForConfig and
//     dynamic.NewForConfig only fail for configs clientcmd never produces
//     (e.g. an invalid rate limiter), so they cannot be reached from a kubeconfig.
//  2. handler branches that handle formatter.ok marshal failures: the context
//     tools only pass JSON-encodable data. The marshal failure itself is tested
//     directly on the formatter.
//     The same applies to every other handler's formatter.ok failure branch
//     (resources, describe, logs, kinds, rollout, server): their data is always
//     JSON-encodable, so those branches and the json.MarshalIndent failures in
//     resources.go fetch cannot be reached.
//  3. The exec-plugin credential flow is covered by a stub script, but plugin
//     stderr routing to the process stderr is verified manually.
//  4. HOME override for ~/.kube/config cannot be exercised because
//     clientcmd.RecommendedHomeFile is computed once at package init; the test
//     asserts the loader targets that constant instead.
//  5. describe.go resolveObjectRequest: the resolveNamespace error branch needs
//     AllNamespaces or both namespace and all_namespaces, which this helper never
//     sets (it only passes name and namespace), so it is unreachable by design.

// recordedRequest is one request seen by the fake API server.
type recordedRequest struct {
	Method string
	Path   string
	Query  string
	Accept string
	Auth   string
}

// stubResponse is a canned reply for one request path.
type stubResponse struct {
	Status int           // 0 means 200
	Body   string        // JSON body
	Delay  time.Duration // sleep before replying
}

// fakeAPI is an httptest API server that records every request.
type fakeAPI struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []recordedRequest
	routes map[string]stubResponse // by URL path; unmatched paths get the default reply
}

// newFakeAPI starts a plain-HTTP fake API server answering GET requests with
// empty lists. Note clientcmd ignores credentials for non-TLS servers.
func newFakeAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return startFakeAPI(t, httptest.NewServer)
}

// newFakeTLSAPI is newFakeAPI over TLS; its certificate is f.Certificate().
func newFakeTLSAPI(t *testing.T) *fakeAPI {
	t.Helper()
	return startFakeAPI(t, httptest.NewTLSServer)
}

// startFakeAPI wires the recording handler into the server built by start.
func startFakeAPI(t *testing.T, start func(http.Handler) *httptest.Server) *fakeAPI {
	t.Helper()
	f := &fakeAPI{}
	f.Server = start(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, recordedRequest{
			Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery,
			Accept: r.Header.Get("Accept"), Auth: r.Header.Get("Authorization"),
		})
		route, routed := f.routes[r.URL.Path]
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if routed {
			time.Sleep(route.Delay)
			if route.Status != 0 {
				w.WriteHeader(route.Status)
			}
			_, _ = w.Write([]byte(route.Body))
			return
		}
		if r.URL.Path == "/version" {
			_, _ = w.Write([]byte(`{"major":"1","minor":"30"}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"NamespaceList","apiVersion":"v1","metadata":{},"items":[]}`))
	}))
	t.Cleanup(f.Close)
	return f
}

// requests returns a copy of the recorded requests.
func (f *fakeAPI) requests() []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedRequest(nil), f.reqs...)
}

// nonGet counts recorded requests whose method is not GET.
func (f *fakeAPI) nonGet() int {
	n := 0
	for _, r := range f.requests() {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

// testKubeconfig builds a kubeconfig with one cluster/user pair per context,
// all pointing at server and authenticating with a static token.
func testKubeconfig(server, current string, names ...string) *clientcmdapi.Config {
	cfg := clientcmdapi.NewConfig()
	cfg.CurrentContext = current
	for _, n := range names {
		cfg.Clusters["cl-"+n] = &clientcmdapi.Cluster{Server: server}
		cfg.AuthInfos["user-"+n] = &clientcmdapi.AuthInfo{Token: "tok-" + n}
		cfg.Contexts[n] = &clientcmdapi.Context{Cluster: "cl-" + n, AuthInfo: "user-" + n}
	}
	return cfg
}

// writeKubeconfig writes cfg under a fresh temp dir and returns the path.
func writeKubeconfig(t *testing.T, cfg *clientcmdapi.Config) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, clientcmd.WriteToFile(*cfg, path))
	return path
}

// mustCluster builds a kubeCluster for the options or fails the test.
func mustCluster(t *testing.T, opts Options) *kubeCluster {
	t.Helper()
	norm, err := normalizeOptions(opts)
	require.NoError(t, err)
	c, err := newCluster(norm)
	require.NoError(t, err)
	return c.(*kubeCluster)
}

// readFile returns the file contents or fails the test.
func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

// requestsTo returns the recorded requests whose path equals path.
func (f *fakeAPI) requestsTo(path string) []recordedRequest {
	var out []recordedRequest
	for _, r := range f.requests() {
		if r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

// connectClient connects an in-memory MCP client session to server.
func connectClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// callTool invokes a tool and returns the protocol-level result.
func callTool(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	require.NoError(t, err)
	return res
}

// jsonBody marshals v for use as a stubResponse body.
func jsonBody(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return string(b)
}

// apiResourceDoc builds one discovery resource entry.
func apiResourceDoc(name, kind string, namespaced bool, shorts ...string) map[string]any {
	return map[string]any{
		"name": name, "singularName": "", "kind": kind, "namespaced": namespaced,
		"shortNames": shorts, "verbs": []string{"get", "list"},
	}
}

// discoveryRoutes serves a small cluster: core (pods, secrets, events, namespaces,
// nodes), apps, events.k8s.io, metrics.k8s.io and the example.com CRD group.
func discoveryRoutes(t *testing.T) map[string]stubResponse {
	t.Helper()
	group := func(name, version string) map[string]any {
		gv := map[string]any{"groupVersion": name + "/" + version, "version": version}
		return map[string]any{"name": name, "versions": []any{gv}, "preferredVersion": gv}
	}
	list := func(gv string, rs ...map[string]any) stubResponse {
		return stubResponse{Body: jsonBody(t, map[string]any{"kind": "APIResourceList", "groupVersion": gv, "resources": rs})}
	}
	return map[string]stubResponse{
		"/api": {Body: `{"kind":"APIVersions","versions":["v1"]}`},
		"/apis": {Body: jsonBody(t, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{
			group("apps", "v1"), group("events.k8s.io", "v1"), group("discovery.k8s.io", "v1"), group("metrics.k8s.io", "v1beta1"), group("example.com", "v1"),
		}})},
		"/api/v1": list("v1",
			apiResourceDoc("pods", "Pod", true, "po"),
			apiResourceDoc("pods/log", "Pod", true),
			apiResourceDoc("secrets", "Secret", true),
			apiResourceDoc("events", "Event", true, "ev"),
			apiResourceDoc("namespaces", "Namespace", false, "ns"),
			apiResourceDoc("nodes", "Node", false, "no")),
		"/apis/apps/v1":                list("apps/v1", apiResourceDoc("deployments", "Deployment", true, "deploy")),
		"/apis/discovery.k8s.io/v1":    list("discovery.k8s.io/v1", apiResourceDoc("endpointslices", "EndpointSlice", true)),
		"/apis/events.k8s.io/v1":       list("events.k8s.io/v1", apiResourceDoc("events", "Event", true)),
		"/apis/metrics.k8s.io/v1beta1": list("metrics.k8s.io/v1beta1", apiResourceDoc("pods", "PodMetrics", true)),
		"/apis/example.com/v1":         list("example.com/v1", apiResourceDoc("widgets", "Widget", true, "wd")),
	}
}

// tableDoc builds a server-side Table body. Each row is {name, status}.
func tableDoc(t *testing.T, continueToken string, remaining *int64, cols []string, rows ...[]string) string {
	t.Helper()
	defs := make([]any, len(cols))
	for i, c := range cols {
		defs[i] = map[string]any{"name": c, "type": "string"}
	}
	outRows := make([]any, len(rows))
	for i, r := range rows {
		cells := make([]any, len(r))
		for j, c := range r {
			cells[j] = c
		}
		outRows[i] = map[string]any{"cells": cells, "object": map[string]any{
			"kind": "PartialObjectMetadata", "apiVersion": "meta.k8s.io/v1",
			"metadata": map[string]any{
				"name": r[0], "namespace": "default", "uid": "uid-" + r[0],
				"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "owner-" + r[0], "uid": "own-" + r[0]}},
			},
		}}
	}
	meta := map[string]any{}
	if continueToken != "" {
		meta["continue"] = continueToken
	}
	if remaining != nil {
		meta["remainingItemCount"] = *remaining
	}
	return jsonBody(t, map[string]any{
		"kind": "Table", "apiVersion": "meta.k8s.io/v1", "metadata": meta,
		"columnDefinitions": defs, "rows": outRows,
	})
}

// statusBody builds a metav1.Status failure body.
func statusBody(code int, reason, message string) string {
	return fmt.Sprintf(`{"kind":"Status","apiVersion":"v1","status":"Failure","message":%q,"reason":%q,"code":%d}`, message, reason, code)
}

// newRoutedCluster starts a fake API serving discoveryRoutes plus extra routes
// and returns a Cluster (contexts "a" and "b") against it.
func newRoutedCluster(t *testing.T, opts Options, extra map[string]stubResponse) (*kubeCluster, *fakeAPI) {
	t.Helper()
	api := newFakeAPI(t)
	api.routes = discoveryRoutes(t)
	maps.Copy(api.routes, extra)
	opts.Kubeconfig = writeKubeconfig(t, testKubeconfig(api.URL, "a", "a", "b"))
	return mustCluster(t, opts), api
}

// diagnosticRoutes extends discoveryRoutes with configmaps and the apps
// workload kinds, then layers extra on top.
func diagnosticRoutes(t *testing.T, extra map[string]stubResponse) map[string]stubResponse {
	t.Helper()
	routes := discoveryRoutes(t)
	routes["/api/v1"] = stubResponse{Body: jsonBody(t, map[string]any{"kind": "APIResourceList", "groupVersion": "v1", "resources": []any{
		apiResourceDoc("pods", "Pod", true, "po"),
		apiResourceDoc("pods/log", "Pod", true),
		apiResourceDoc("secrets", "Secret", true),
		apiResourceDoc("configmaps", "ConfigMap", true, "cm"),
		apiResourceDoc("services", "Service", true, "svc"),
		apiResourceDoc("events", "Event", true, "ev"),
		apiResourceDoc("namespaces", "Namespace", false, "ns"),
		apiResourceDoc("nodes", "Node", false, "no"),
	}})}
	routes["/apis/apps/v1"] = stubResponse{Body: jsonBody(t, map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
		apiResourceDoc("deployments", "Deployment", true, "deploy"),
		apiResourceDoc("replicasets", "ReplicaSet", true, "rs"),
		apiResourceDoc("statefulsets", "StatefulSet", true, "sts"),
		apiResourceDoc("daemonsets", "DaemonSet", true, "ds"),
	}})}
	maps.Copy(routes, extra)
	return routes
}

// serveTools starts a fake API with diagnosticRoutes and an MCP session over a
// server bound to it.
func serveTools(t *testing.T, opts Options, extra map[string]stubResponse) (*mcp.ClientSession, *fakeAPI) {
	t.Helper()
	api := newFakeAPI(t)
	api.routes = diagnosticRoutes(t, extra)
	opts.Kubeconfig = writeKubeconfig(t, testKubeconfig(api.URL, "a", "a"))
	norm, err := normalizeOptions(opts)
	require.NoError(t, err)
	cluster, err := newCluster(norm)
	require.NoError(t, err)
	return connectClient(t, newServerWith(cluster, newFormatter(norm), norm)), api
}

// queryOf returns the decoded query of the last request to path.
func (f *fakeAPI) queryOf(t *testing.T, path string) url.Values {
	t.Helper()
	reqs := f.requestsTo(path)
	require.NotEmpty(t, reqs, path)
	q, err := url.ParseQuery(reqs[len(reqs)-1].Query)
	require.NoError(t, err)
	return q
}

// eventDoc builds an Event for a Pod named pod. last may be empty; eventTime
// (events.k8s.io style) is used instead when only it is given.
func eventDoc(reason, typ, message, pod, last, eventTime string) map[string]any {
	doc := map[string]any{
		"metadata":       map[string]any{"name": reason + "." + pod, "namespace": "default"},
		"involvedObject": map[string]any{"kind": "Pod", "name": pod, "namespace": "default"},
		"reason":         reason, "type": typ, "message": message,
	}
	if last != "" {
		doc["lastTimestamp"] = last
	}
	if eventTime != "" {
		doc["eventTime"] = eventTime
	}
	return doc
}

// eventListBody serves events as an EventList.
func eventListBody(t *testing.T, events ...map[string]any) stubResponse {
	t.Helper()
	items := make([]any, len(events))
	for i, e := range events {
		items[i] = e
	}
	return stubResponse{Body: jsonBody(t, map[string]any{"kind": "EventList", "apiVersion": "v1", "metadata": map[string]any{}, "items": items})}
}

// listBody serves items as a list of the given kind.
func listBody(t *testing.T, kind string, items ...map[string]any) stubResponse {
	t.Helper()
	list := make([]any, len(items))
	for i, it := range items {
		list[i] = it
	}
	return stubResponse{Body: jsonBody(t, map[string]any{"kind": kind, "apiVersion": "v1", "metadata": map[string]any{}, "items": list})}
}

// objDoc builds a minimal object with an optional single owner UID.
func objDoc(kind, name, uid, ownerUID string) map[string]any {
	meta := map[string]any{"name": name, "namespace": "default", "uid": uid}
	if ownerUID != "" {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": "v1", "kind": "Owner", "name": "o", "uid": ownerUID}}
	}
	return map[string]any{"apiVersion": "v1", "kind": kind, "metadata": meta}
}

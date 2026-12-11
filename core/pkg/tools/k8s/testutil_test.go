package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/openapi"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
)

// Coverage exceptions (statements the tests cannot reach, per project policy):
//
//   - Render, FormatValue and FormatObject error returns in tool_api_resources.go,
//     tool_api_versions.go, tool_describe.go, tool_explain.go, tool_get.go,
//     tool_logs.go and tool_top.go: the inputs are built by this package
//     (equal-width TSV rows, JSON-compatible maps, objects already validated
//     by ShapeObject), so these errors cannot be provoked.
//   - tool_describe.go eventEntry ToUnstructured error: converting a typed
//     corev1.Event cannot fail.
//   - resolve.go: the final NoResourceMatch of exactMatch and the KindFor /
//     RESTMapping errors of describeResource need a RESTMapper that matches a
//     resource and then fails; the discovery-backed mapper is consistent.
//   - tool_explain.go: the recursion error returns in expand and the "nests
//     arrays or maps too deeply" hop limit need a self-nesting container
//     chain longer than maxSchemaHops; dangling and cyclic references, which
//     reach the same returns through the other callers, are tested.
//   - cluster.go newRESTCluster: see cluster_test.go.

// fakeCluster implements Cluster from client-go fakes.
type fakeCluster struct {
	disc    discovery.DiscoveryInterface
	dyn     dynamic.Interface
	core    corev1client.CoreV1Interface
	openapi openapi.Client
	tables  TableClient
}

func (c *fakeCluster) Discovery() discovery.DiscoveryInterface { return c.disc }
func (c *fakeCluster) Dynamic() dynamic.Interface              { return c.dyn }
func (c *fakeCluster) CoreV1() corev1client.CoreV1Interface    { return c.core }
func (c *fakeCluster) OpenAPIV3() openapi.Client               { return c.openapi }
func (c *fakeCluster) Tables() TableClient                     { return c.tables }

// newFakeCluster returns a fakeCluster over the given discovery client with
// empty dynamic and typed fakes.
func newFakeCluster(disc discovery.DiscoveryInterface) *fakeCluster {
	return &fakeCluster{
		disc: disc,
		dyn:  dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()),
		core: kubefake.NewSimpleClientset().CoreV1(),
	}
}

// groupsDiscovery is a fake discovery client serving a fixed ServerGroups
// result, so tests control preferred versions and failures exactly.
type groupsDiscovery struct {
	*fakediscovery.FakeDiscovery
	groups *metav1.APIGroupList
	err    error
}

func newGroupsDiscovery(groups *metav1.APIGroupList, err error) *groupsDiscovery {
	return &groupsDiscovery{
		FakeDiscovery: &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}},
		groups:        groups,
		err:           err,
	}
}

func (d *groupsDiscovery) ServerGroups() (*metav1.APIGroupList, error) {
	return d.groups, d.err
}

// apiGroup builds an APIGroup whose preferred version is the given one
// (the core group when name is empty).
func apiGroup(name, preferred string, versions ...string) metav1.APIGroup {
	g := metav1.APIGroup{Name: name}
	for _, v := range versions {
		gv := v
		if name != "" {
			gv = name + "/" + v
		}
		g.Versions = append(g.Versions, metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: v})
		if v == preferred {
			g.PreferredVersion = metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: v}
		}
	}
	return g
}

// fixtureGroups is the group list shared by the tests, listed deliberately
// out of order.
func fixtureGroups() *metav1.APIGroupList {
	return &metav1.APIGroupList{Groups: []metav1.APIGroup{
		apiGroup("metrics.k8s.io", "v1beta1", "v1beta1"),
		apiGroup("batch", "v1", "v1beta1", "v1"),
		apiGroup("", "v1", "v1"),
		apiGroup("autoscaling", "v2", "v1", "v2"),
		apiGroup("apps", "v1", "v1"),
	}}
}

// newDiscoveryServer starts an httptest API server serving /api and /apis
// discovery documents for fixtureGroups.
func newDiscoveryServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
	})
	mux.HandleFunc("/apis", func(w http.ResponseWriter, _ *http.Request) {
		list := &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}
		for _, g := range fixtureGroups().Groups {
			if g.Name != "" {
				list.Groups = append(list.Groups, g)
			}
		}
		writeJSON(w, list)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// kubeconfigYAML renders a kubeconfig with contexts dev (cluster c1) and prod
// (cluster c2); current-context is omitted when current is empty.
func kubeconfigYAML(server1, server2, current string) string {
	cfg := "apiVersion: v1\nkind: Config\n"
	if current != "" {
		cfg += "current-context: " + current + "\n"
	}
	return cfg + fmt.Sprintf(`clusters:
- name: c1
  cluster: {server: %q}
- name: c2
  cluster: {server: %q}
users:
- name: u1
  user: {token: t}
contexts:
- name: dev
  context: {cluster: c1, user: u1}
- name: prod
  context: {cluster: c2, user: u1}
`, server1, server2)
}

// writeFile writes content to name inside a fresh temp dir and returns the path.
func writeFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// connectClient connects an in-memory MCP client to srv and registers cleanup.
func connectClient(t *testing.T, srv *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverT, clientT := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(ctx, serverT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientT, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// toolNames lists the tool names exposed by the session.
func toolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	require.NoError(t, err)
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// resultText returns the text of Content[i].
func resultText(t *testing.T, res *mcp.CallToolResult, i int) string {
	t.Helper()
	require.Greater(t, len(res.Content), i)
	tc, ok := res.Content[i].(*mcp.TextContent)
	require.True(t, ok, "content %d is %T", i, res.Content[i])
	return tc.Text
}

// resourcesDiscovery is a fake discovery client serving a fixed
// ServerPreferredResources result.
type resourcesDiscovery struct {
	*fakediscovery.FakeDiscovery
	lists []*metav1.APIResourceList
	err   error
}

func newResourcesDiscovery(lists []*metav1.APIResourceList, err error) *resourcesDiscovery {
	return &resourcesDiscovery{
		FakeDiscovery: &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}},
		lists:         lists,
		err:           err,
	}
}

func (d *resourcesDiscovery) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return d.lists, d.err
}

// resourceFixture serves core, apps and the CRD group example.com, including
// a subresource that must be hidden.
func resourceFixture() []*metav1.APIResourceList {
	return []*metav1.APIResourceList{
		{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{
			{Name: "widgets", ShortNames: []string{"wd"}, Namespaced: true, Kind: "Widget", Verbs: []string{"get", "list"}, Categories: []string{"all"}},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", ShortNames: []string{"deploy"}, Namespaced: true, Kind: "Deployment", Verbs: []string{"get", "list", "delete"}},
			{Name: "deployments/scale", Namespaced: true, Kind: "Scale", Verbs: []string{"get"}},
		}},
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", ShortNames: []string{"po"}, Namespaced: true, Kind: "Pod", Verbs: []string{"get", "list", "delete"}, Categories: []string{"all"}},
			{Name: "nodes", ShortNames: []string{"no"}, Kind: "Node", Verbs: []string{"get", "list"}},
			{Name: "pods/log", Namespaced: true, Kind: "Pod", Verbs: []string{"get"}},
		}},
	}
}

// getResourceLists is the discovery content shared by the resolve and get
// tests: core, apps, events.k8s.io (same plural as core events) and the CRD
// group example.com.
func getResourceLists() []*metav1.APIResourceList {
	return []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", SingularName: "pod", ShortNames: []string{"po"}, Namespaced: true, Kind: "Pod"},
			{Name: "pods/log", Namespaced: true, Kind: "Pod"},
			{Name: "nodes", SingularName: "node", ShortNames: []string{"no"}, Kind: "Node"},
			{Name: "secrets", SingularName: "secret", Namespaced: true, Kind: "Secret"},
			{Name: "events", SingularName: "event", Namespaced: true, Kind: "Event"},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", SingularName: "deployment", ShortNames: []string{"deploy"}, Namespaced: true, Kind: "Deployment"},
		}},
		{GroupVersion: "events.k8s.io/v1", APIResources: []metav1.APIResource{
			{Name: "events", SingularName: "event", Namespaced: true, Kind: "Event"},
		}},
		{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{
			{Name: "widgets", SingularName: "widget", Namespaced: true, Kind: "Widget"},
		}},
		{GroupVersion: "a.example.com/v1", APIResources: []metav1.APIResource{
			{Name: "gizmos", SingularName: "gizmo", Namespaced: true, Kind: "Gizmo"},
		}},
		{GroupVersion: "b.example.com/v1", APIResources: []metav1.APIResource{
			{Name: "gizmos", SingularName: "gizmo", Namespaced: true, Kind: "Gizmo"},
		}},
	}
}

// newFakeDiscovery returns a client-go FakeDiscovery serving lists through
// ServerGroupsAndResources, which is what ResolveResource consumes.
func newFakeDiscovery(lists []*metav1.APIResourceList) *fakediscovery.FakeDiscovery {
	d := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	d.Resources = lists
	return d
}

// partialDiscovery serves its lists together with a partial group failure.
type partialDiscovery struct {
	*fakediscovery.FakeDiscovery
}

func (d partialDiscovery) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return d.ServerGroupsAndResourcesWithContext(context.Background())
}

func (d partialDiscovery) ServerGroupsAndResourcesWithContext(ctx context.Context) ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	groups, lists, err := d.FakeDiscovery.ServerGroupsAndResourcesWithContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	failed := &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{
		{Group: "broken.example.com", Version: "v1"}: errors.New("503"),
	}}
	return groups, lists, failed
}

// tableCall records one TableClient.List invocation.
type tableCall struct {
	gvr       schema.GroupVersionResource
	namespace string
	opts      metav1.ListOptions
}

// fakeTableClient serves canned Tables keyed by namespace ("" = cluster-wide).
type fakeTableClient struct {
	tables map[string]*metav1.Table
	err    error
	calls  []tableCall
}

func (f *fakeTableClient) List(_ context.Context, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) (*metav1.Table, error) {
	f.calls = append(f.calls, tableCall{gvr: gvr, namespace: namespace, opts: opts})
	if f.err != nil {
		return nil, f.err
	}
	t, ok := f.tables[namespace]
	if !ok {
		return nil, fmt.Errorf("fakeTableClient: no table for namespace %q", namespace)
	}
	return t, nil
}

// podTable builds a pod Table with the kubectl columns; Name..Age have
// Priority 0, IP and Node Priority 1. Each row is {name, namespace, ip}.
func podTable(rows ...[3]string) *metav1.Table {
	t := &metav1.Table{ColumnDefinitions: []metav1.TableColumnDefinition{
		{Name: "Name"}, {Name: "Ready"}, {Name: "Status"}, {Name: "Restarts"}, {Name: "Age"},
		{Name: "IP", Priority: 1}, {Name: "Node", Priority: 1},
	}}
	for _, r := range rows {
		t.Rows = append(t.Rows, rawRow(r[0], r[1], r[0], "1/1", "Running", int64(0), "3d", r[2], "n1"))
	}
	return t
}

// unstructuredObject builds an unstructured object; namespace may be empty.
func unstructuredObject(apiVersion, kind, namespace, name string, extra map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       kind,
		"metadata":   map[string]any{"name": name},
	}}
	if namespace != "" {
		u.SetNamespace(namespace)
	}
	for k, v := range extra {
		u.Object[k] = v
	}
	return u
}

// newGetCluster returns a fakeCluster over getResourceLists with the given
// objects in the dynamic fake and the given TableClient.
func newGetCluster(tables TableClient, objs ...runtime.Object) *fakeCluster {
	c := newFakeCluster(newFakeDiscovery(getResourceLists()))
	c.dyn = dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objs...)
	c.tables = tables
	return c
}

// fakeGroupVersion serves one OpenAPI v3 document.
type fakeGroupVersion struct {
	doc []byte
	err error
}

func (g fakeGroupVersion) Schema(string) ([]byte, error) { return g.doc, g.err }
func (g fakeGroupVersion) ServerRelativeURL() string     { return "" }

// fakeOpenAPI implements openapi.Client over fixed documents keyed by path
// ("api/v1", "apis/apps/v1").
type fakeOpenAPI struct {
	docs     map[string]fakeGroupVersion
	pathsErr error
}

func (f *fakeOpenAPI) Paths() (map[string]openapi.GroupVersion, error) {
	if f.pathsErr != nil {
		return nil, f.pathsErr
	}
	out := make(map[string]openapi.GroupVersion, len(f.docs))
	for k, d := range f.docs {
		out[k] = d
	}
	return out, nil
}

// newOpenAPI returns a fakeOpenAPI serving each document at its path.
func newOpenAPI(docs map[string]string) *fakeOpenAPI {
	f := &fakeOpenAPI{docs: map[string]fakeGroupVersion{}}
	for path, doc := range docs {
		f.docs[path] = fakeGroupVersion{doc: []byte(doc)}
	}
	return f
}

// eventsClient returns a typed fake whose events list honors the namespace
// and the involvedObject field selector, recording the namespaces listed.
func eventsClient(events []corev1.Event, listed *[]string) corev1client.CoreV1Interface {
	cs := kubefake.NewSimpleClientset()
	cs.PrependReactor("list", "events", func(action clienttesting.Action) (bool, runtime.Object, error) {
		la := action.(clienttesting.ListAction)
		if listed != nil {
			*listed = append(*listed, action.GetNamespace())
		}
		sel := la.GetListRestrictions().Fields
		out := &corev1.EventList{}
		for _, e := range events {
			if e.Namespace != action.GetNamespace() {
				continue
			}
			if sel.Matches(fields.Set{
				"involvedObject.kind":      e.InvolvedObject.Kind,
				"involvedObject.name":      e.InvolvedObject.Name,
				"involvedObject.namespace": e.InvolvedObject.Namespace,
				"involvedObject.uid":       string(e.InvolvedObject.UID),
			}) {
				out.Items = append(out.Items, e)
			}
		}
		return true, out, nil
	})
	return cs.CoreV1()
}

// failingEventsClient returns a typed fake whose events list fails.
func failingEventsClient(err error) corev1client.CoreV1Interface {
	cs := kubefake.NewSimpleClientset()
	cs.PrependReactor("list", "events", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, err
	})
	return cs.CoreV1()
}

// event builds an event for the involved object, last seen at the given time.
func event(namespace, name, kind, involved string, uid string, last time.Time) corev1.Event {
	return corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Namespace: namespace, Name: name},
		InvolvedObject: corev1.ObjectReference{Kind: kind, Name: involved, Namespace: namespace, UID: types.UID(uid)},
		Type:           "Warning",
		Reason:         "BackOff",
		Message:        "msg " + name,
		Count:          3,
		LastTimestamp:  metav1.NewTime(last),
	}
}

// logSource produces the log body for a GetLogs call.
type logSource func(opts *corev1.PodLogOptions) (io.ReadCloser, error)

// logsCore wraps a typed CoreV1 client so pod GetLogs serves a controlled
// body; the client-go fake always answers "fake logs". It records the
// PodLogOptions of every call.
type logsCore struct {
	corev1client.CoreV1Interface
	source logSource
	calls  []*corev1.PodLogOptions
}

func (c *logsCore) Pods(namespace string) corev1client.PodInterface {
	return &logsPods{PodInterface: c.CoreV1Interface.Pods(namespace), core: c}
}

type logsPods struct {
	corev1client.PodInterface
	core *logsCore
}

// GetLogs builds a rest.Request whose transport serves the logSource body.
func (p *logsPods) GetLogs(_ string, opts *corev1.PodLogOptions) *rest.Request {
	p.core.calls = append(p.core.calls, opts)
	transport := roundTripperFunc(func(*http.Request) (*http.Response, error) {
		body, err := p.core.source(opts)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: body, Header: http.Header{}}, nil
	})
	base := &url.URL{Scheme: "http", Host: "fake"}
	return rest.NewRequestWithClient(base, "", rest.ClientContentConfig{}, &http.Client{Transport: transport}).Verb("GET")
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// textSource serves a fixed body.
func textSource(body string) logSource {
	return func(*corev1.PodLogOptions) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader(body)), nil
	}
}

// failingReader yields data and then fails.
type failingReader struct {
	data string
	err  error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.data == "" {
		return 0, r.err
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

// newPod builds a typed pod with the given container and init container names.
func newPod(namespace, name string, containers []string, inits ...string) *corev1.Pod {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}}
	for _, c := range containers {
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{Name: c})
	}
	for _, c := range inits {
		pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{Name: c})
	}
	return pod
}

// newLogsCore returns a logsCore over a typed fake holding the pods.
func newLogsCore(source logSource, pods ...runtime.Object) *logsCore {
	return &logsCore{CoreV1Interface: kubefake.NewSimpleClientset(pods...).CoreV1(), source: source}
}

// deploymentTable builds the Deployment Table of kubectl get -o wide: Name to
// Age at Priority 0, Containers, Images and Selector at Priority 1.
func deploymentTable(name string) *metav1.Table {
	return oneRowTable([]metav1.TableColumnDefinition{
		{Name: "Name"}, {Name: "Ready"}, {Name: "Up-to-date"}, {Name: "Available"}, {Name: "Age"},
		{Name: "Containers", Priority: 1}, {Name: "Images", Priority: 1}, {Name: "Selector", Priority: 1},
	}, name, "3/3", int64(3), int64(3), "41d", "app,sidecar", "nginx:1.27,envoy:v1.30", "app=web")
}

// oneRowTable builds a Table with the columns and a single row. cells follow
// the column order, so the first cell is normally the object name.
func oneRowTable(columns []metav1.TableColumnDefinition, name string, cells ...any) *metav1.Table {
	return &metav1.Table{
		ColumnDefinitions: columns,
		Rows:              []metav1.TableRow{rawRow(name, "", append([]any{name}, cells...)...)},
	}
}

// tableClient returns a fakeTableClient serving table for the namespace.
func tableClient(namespace string, table *metav1.Table) *fakeTableClient {
	return &fakeTableClient{tables: map[string]*metav1.Table{namespace: table}}
}

// deployment7Fixture is Deployment stargate-dev in prod shaped like a real
// 7-container workload: containers with args, probes and security contexts, 8
// volumes, 30 pod-template annotations and a status with counts and the
// Available and Progressing conditions.
func deployment7Fixture() *unstructured.Unstructured {
	containers := make([]any, 0, 7)
	for i := 0; i < 7; i++ {
		containers = append(containers, deploymentContainer(fmt.Sprintf("c%d", i)))
	}
	volumes := make([]any, 0, 8)
	for i := 0; i < 8; i++ {
		volumes = append(volumes, map[string]any{
			"name":      fmt.Sprintf("vol%d", i),
			"configMap": map[string]any{"name": fmt.Sprintf("cm%d", i)},
		})
	}
	annotations := map[string]any{}
	for i := 0; i < 30; i++ {
		annotations[fmt.Sprintf("example.com/note-%02d", i)] = fmt.Sprintf("value-%02d", i)
	}
	dep := unstructuredObject("apps/v1", "Deployment", "prod", "stargate-dev", map[string]any{
		"spec": map[string]any{
			"replicas": int64(3),
			"selector": map[string]any{"matchLabels": map[string]any{"app": "stargate"}},
			"strategy": map[string]any{
				"type":          "RollingUpdate",
				"rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"},
			},
			"template": map[string]any{
				"metadata": map[string]any{
					"labels":      map[string]any{"app": "stargate", "tier": "backend"},
					"annotations": annotations,
				},
				"spec": map[string]any{"containers": containers, "volumes": volumes},
			},
		},
		"status": map[string]any{
			"replicas": int64(3), "readyReplicas": int64(3), "updatedReplicas": int64(3), "availableReplicas": int64(3),
			"observedGeneration": int64(7),
			"conditions": []any{
				map[string]any{"type": "Available", "status": "True", "reason": "MinimumReplicasAvailable", "message": "Deployment has minimum availability."},
				map[string]any{"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable", "message": "ReplicaSet \"stargate-dev-abc\" has successfully progressed."},
			},
		},
	})
	dep.SetUID("uid-stargate-dev")
	dep.SetAnnotations(map[string]string{"deployment.kubernetes.io/revision": "7", "owner": "platform"})
	return dep
}

// deploymentContainer is one container of deployment7Fixture.
func deploymentContainer(name string) map[string]any {
	probe := map[string]any{
		"httpGet":       map[string]any{"path": "/healthz", "port": int64(8080), "scheme": "HTTP"},
		"periodSeconds": int64(10), "timeoutSeconds": int64(1), "failureThreshold": int64(3),
	}
	return map[string]any{
		"name":           name,
		"image":          "registry.example.com/" + name + ":1.0",
		"args":           []any{"--listen=:8080", "--log-level=info", "--config=/etc/" + name + ".yaml"},
		"livenessProbe":  probe,
		"readinessProbe": probe,
		"securityContext": map[string]any{
			"runAsNonRoot": true, "readOnlyRootFilesystem": true, "allowPrivilegeEscalation": false,
			"capabilities": map[string]any{"drop": []any{"ALL"}},
		},
	}
}

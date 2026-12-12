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
	"sigs.k8s.io/yaml"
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
// Age at Priority 0, Containers, Images and Selector at Priority 1. Two of the
// three containers share the image nginx:1.27.
func deploymentTable(name string) *metav1.Table {
	return oneRowTable([]metav1.TableColumnDefinition{
		{Name: "Name"}, {Name: "Ready"}, {Name: "Up-to-date"}, {Name: "Available"}, {Name: "Age"},
		{Name: "Containers", Priority: 1}, {Name: "Images", Priority: 1}, {Name: "Selector", Priority: 1},
	}, name, "3/3", int64(3), int64(3), "41d", "app,sidecar,worker", "nginx:1.27,envoy:v1.30,nginx:1.27", "app=web")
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

// podTable7 is the one-row Table of pod7Fixture: 7 of 10 containers ready.
func podTable7() *metav1.Table {
	return oneRowTable([]metav1.TableColumnDefinition{
		{Name: "Name"}, {Name: "Ready"}, {Name: "Status"}, {Name: "Restarts"}, {Name: "Age"},
	}, "web-1", "7/10", "Running", int64(2), "3d")
}

// pod7Fixture is Pod web-1 in prod with 7 regular containers (args, probes,
// env, ports, mounts, requests and limits), 1 init container, 1 sidecar init
// container (restartPolicy Always), 1 ephemeral container and full statuses.
func pod7Fixture() *unstructured.Unstructured {
	containers := []any{}
	statuses := []any{}
	for i := 0; i < 7; i++ {
		name := fmt.Sprintf("c%d", i)
		if i == 0 {
			name = "app"
		}
		containers = append(containers, pod7Container(name, "nginx:1.27"))
		statuses = append(statuses, pod7Status(name, "nginx:1.27", int64(0)))
	}
	statuses[0].(map[string]any)["restartCount"] = int64(2)
	statuses[0].(map[string]any)["lastState"] = map[string]any{"terminated": map[string]any{
		"reason": "Error", "exitCode": int64(1), "message": "long message", "finishedAt": "2026-12-10T08:59:00Z",
	}}
	sidecar := pod7Container("log-shipper", "fluent:v3")
	sidecar["restartPolicy"] = "Always"
	pod := unstructuredObject("v1", "Pod", "prod", "web-1", map[string]any{
		"spec": map[string]any{
			"nodeName":            "node-1",
			"serviceAccountName":  "web",
			"initContainers":      []any{pod7Container("migrate", "busybox"), sidecar},
			"containers":          containers,
			"ephemeralContainers": []any{pod7Container("debugger", "busybox")},
			"volumes":             []any{map[string]any{"name": "data", "emptyDir": map[string]any{}}},
		},
		"status": map[string]any{
			"phase":                      "Running",
			"initContainerStatuses":      []any{pod7Status("migrate", "busybox", int64(0)), pod7Status("log-shipper", "fluent:v3", int64(0))},
			"containerStatuses":          statuses,
			"ephemeralContainerStatuses": []any{pod7Status("debugger", "busybox", int64(0))},
			"conditions":                 []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	})
	pod.SetUID("uid-web-1")
	_ = unstructured.SetNestedSlice(pod.Object, []any{map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": "web-abc", "uid": "rs-uid", "controller": true,
	}}, "metadata", "ownerReferences")
	return pod
}

// pod7Container is a container spec with every field the compaction drops.
func pod7Container(name, image string) map[string]any {
	probe := map[string]any{"httpGet": map[string]any{"path": "/healthz", "port": int64(8080)}, "periodSeconds": int64(10)}
	return map[string]any{
		"name":           name,
		"image":          image,
		"args":           []any{"--listen=:8080", "--config=/etc/" + name + ".yaml"},
		"env":            []any{map[string]any{"name": "MODE", "value": podEnvMarker}},
		"ports":          []any{map[string]any{"containerPort": int64(8080), "protocol": "TCP"}},
		"volumeMounts":   []any{map[string]any{"name": "data", "mountPath": "/data"}},
		"livenessProbe":  probe,
		"readinessProbe": probe,
		"resources": map[string]any{
			"requests": map[string]any{"memory": "128Mi", "cpu": "100m"},
			"limits":   map[string]any{"memory": "256Mi", "cpu": "500m"},
		},
	}
}

// podEnvMarker is the literal env value of every pod7Fixture container.
const podEnvMarker = "env-literal-marker"

// pod7Status is a running container status with the fields compaction drops.
func pod7Status(name, image string, restarts int64) map[string]any {
	return map[string]any{
		"name": name, "image": image, "imageID": "sha256:" + name, "containerID": "containerd://" + name,
		"ready": true, "started": true, "restartCount": restarts,
		"state": map[string]any{"running": map[string]any{"startedAt": "2026-12-10T09:00:00Z"}},
	}
}

// preSprintStandard rebuilds the pre-sprint standard describe text of obj from
// the new standard text: the object is the untrimmed FormatObject rendering,
// containerStatuses use the old six-key projection of the full status entries,
// and there is no summary.
func preSprintStandard(obj *unstructured.Unstructured, standard string) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(standard), &doc); err != nil {
		return "", err
	}
	object, err := FormatObject(obj, VerbosityStandard)
	if err != nil {
		return "", err
	}
	var untrimmed map[string]any
	if err := yaml.Unmarshal([]byte(object), &untrimmed); err != nil {
		return "", err
	}
	doc["object"] = untrimmed
	delete(doc, "summary")
	if isPod(obj) {
		old := []any{}
		for _, e := range containerStatuses(obj, VerbosityFull) {
			entry := map[string]any{}
			for _, k := range []string{"name", "ready", "restartCount", "state", "image", "lastState"} {
				if val, ok := e.(map[string]any)[k]; ok {
					entry[k] = val
				}
			}
			old = append(old, entry)
		}
		doc["containerStatuses"] = old
	}
	return FormatValue(doc)
}

// eventColumnDefinitions are the kubectl event columns; Name is Priority 1 like the
// server Table.
func eventColumnDefinitions() []metav1.TableColumnDefinition {
	return []metav1.TableColumnDefinition{
		{Name: "Last Seen"}, {Name: "Type"}, {Name: "Reason"}, {Name: "Object"}, {Name: "Message"},
		{Name: "First Seen", Priority: 1}, {Name: "Count", Priority: 1}, {Name: "Name", Priority: 1},
	}
}

// eventRow is one event Table row in namespace ns: cells are last seen, type,
// reason, object, message, first seen and count.
func eventRow(ns, name string, last, typ, reason, object, message, first string, count any) metav1.TableRow {
	return rawRow(name, ns, last, typ, reason, object, message, first, count, name)
}

// eventTable is the server Table of 10 identical BackOff events of pod web-1
// (last seen 2m..11m, first seen 3h..2h, count 1 each) plus two distinct
// events, in namespace prod.
func eventTable() *metav1.Table {
	t := &metav1.Table{ColumnDefinitions: eventColumnDefinitions()}
	for i := 0; i < 10; i++ {
		t.Rows = append(t.Rows, eventRow("prod", fmt.Sprintf("web-1.b%d", i), fmt.Sprintf("%dm", 2+i), "Warning", "BackOff",
			"pod/web-1", "Back-off restarting failed container", "3h", int64(1)))
	}
	t.Rows = append(t.Rows,
		eventRow("prod", "web-1.p", "5m", "Normal", "Pulled", "pod/web-1", "Container image pulled", "3h", int64(1)),
		eventRow("prod", "web-1.s", "3h", "Normal", "Scheduled", "pod/web-1", "Assigned prod/web-1 to n1", "3h", int64(1)))
	return t
}

// typedEvents is 10 identical BackOff events of pod web-1 in prod (counts 1,
// last timestamps 11:49..11:58 UTC on 2026-12-10, first timestamps 09:00) and
// two distinct events.
func typedEvents() []corev1.Event {
	day := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	var out []corev1.Event
	for i := 0; i < 10; i++ {
		e := event("prod", fmt.Sprintf("b%d", i), "Pod", "web-1", "uid-web-1", day.Add(11*time.Hour+time.Duration(49+i)*time.Minute))
		e.Message = "Back-off restarting failed container"
		e.Count = 1
		e.FirstTimestamp = metav1.NewTime(day.Add(9 * time.Hour))
		out = append(out, e)
	}
	pulled := event("prod", "pulled", "Pod", "web-1", "uid-web-1", day.Add(9*time.Hour+time.Minute))
	pulled.Type, pulled.Reason, pulled.Message = "Normal", "Pulled", "Container image pulled"
	sched := event("prod", "sched", "Pod", "web-1", "uid-web-1", day.Add(9*time.Hour))
	sched.Type, sched.Reason, sched.Message = "Normal", "Scheduled", "Assigned prod/web-1 to n1"
	return append(out, pulled, sched)
}

// manyPodCPU is the cpu (millicores) of each of the 3 containers of pod i of
// manyPodMetrics; the values are distinct for i < 2003.
func manyPodCPU(i int) int64 { return int64(1 + (i*1237)%2003) }

// manyPodMemMi is the memory (Mi) of each of the 3 containers of pod i of
// manyPodMetrics; the values are distinct for i < 2003.
func manyPodMemMi(i int) int64 { return int64(1 + (i*911)%2003) }

// manyPodNamespace and manyPodName are the identity of pod i of manyPodMetrics
// (namespace 11 characters, name 23 characters).
func manyPodNamespace(i int) string { return fmt.Sprintf("team-ns-%03d", i%50) }
func manyPodName(i int) string      { return fmt.Sprintf("service-worker-pod-%05d", i) }

// manyPodMetrics builds n PodMetrics objects with 3 containers each, with
// distinct cpu and memory totals per pod.
func manyPodMetrics(n int) []*unstructured.Unstructured {
	objs := make([]*unstructured.Unstructured, 0, n)
	for i := 0; i < n; i++ {
		cpu, mem := fmt.Sprintf("%dm", manyPodCPU(i)), fmt.Sprintf("%dMi", manyPodMemMi(i))
		objs = append(objs, podMetrics(manyPodNamespace(i), manyPodName(i),
			[3]string{"app", cpu, mem}, [3]string{"side", cpu, mem}, [3]string{"init", cpu, mem}))
	}
	return objs
}

// manyNodeCPU is the cpu (millicores) of node i of manyNodeMetrics; the values
// are distinct for i < 1511.
func manyNodeCPU(i int) int64 { return int64(1 + (i*37)%1511) }

// manyNodeName is the name of node i of manyNodeMetrics.
func manyNodeName(i int) string { return fmt.Sprintf("node-%04d", i) }

// manyNodeMetrics builds n NodeMetrics objects with distinct cpu values.
func manyNodeMetrics(n int) []*unstructured.Unstructured {
	objs := make([]*unstructured.Unstructured, 0, n)
	for i := 0; i < n; i++ {
		objs = append(objs, nodeMetrics(manyNodeName(i), fmt.Sprintf("%dm", manyNodeCPU(i)), "1Gi"))
	}
	return objs
}

// opsVolumeSecretMarker is the secretName of every secret volume of podOpsFixture.
const opsVolumeSecretMarker = "secret-name-marker"

// opsVolumeClaimMarker is the claimName of every claim volume of podOpsFixture.
const opsVolumeClaimMarker = "claim-name-marker"

// podOpsFixture is pod7Fixture shaped like the live operator pod: 14 volumes of
// 3 or more YAML lines each (the first is a projected kube-api-access volume),
// 12 labels, and requests written as raw bytes next to canonical limits.
func podOpsFixture() *unstructured.Unstructured {
	pod := pod7Fixture()
	volumes := []any{map[string]any{"name": "kube-api-access-x7k2p", "projected": map[string]any{
		"defaultMode": int64(420),
		"sources":     []any{map[string]any{"serviceAccountToken": map[string]any{"expirationSeconds": int64(3607), "path": "token"}}},
	}}}
	for i := 1; i < 14; i++ {
		var volume map[string]any
		switch i % 4 {
		case 0:
			volume = map[string]any{"name": fmt.Sprintf("data%d", i), "emptyDir": map[string]any{"medium": "Memory", "sizeLimit": "1Gi"}}
		case 1:
			volume = map[string]any{"name": fmt.Sprintf("config%d", i), "configMap": map[string]any{"name": "cm", "defaultMode": int64(420)}}
		case 2:
			volume = map[string]any{"name": fmt.Sprintf("tls%d", i), "secret": map[string]any{"secretName": opsVolumeSecretMarker, "defaultMode": int64(420)}}
		default:
			volume = map[string]any{"name": fmt.Sprintf("claim%d", i), "persistentVolumeClaim": map[string]any{"claimName": opsVolumeClaimMarker, "readOnly": true}}
		}
		volumes = append(volumes, volume)
	}
	labels := map[string]any{}
	for i := 0; i < 12; i++ {
		labels[fmt.Sprintf("example.com/label-%02d", i)] = fmt.Sprintf("v%02d", i)
	}
	_ = unstructured.SetNestedMap(pod.Object, labels, "metadata", "labels")
	_ = unstructured.SetNestedSlice(pod.Object, volumes, "spec", "volumes")
	containers, _, _ := unstructured.NestedSlice(pod.Object, "spec", "containers")
	for _, c := range containers {
		c.(map[string]any)["resources"] = map[string]any{
			"requests": map[string]any{"cpu": "11m", "ephemeral-storage": "10500k", "memory": "22549999"},
			"limits":   map[string]any{"cpu": "500m", "ephemeral-storage": "1Gi", "memory": "2Gi"},
		}
	}
	_ = unstructured.SetNestedSlice(pod.Object, containers, "spec", "containers")
	return pod
}

// yamlLines returns the lines of the first block in text whose key line is
// "<indent>key:", the key line included. The block ends at the first following
// line that is indented no deeper than the key and is not a "- " item at the
// key's own indent.
func yamlLines(text, key string) []string {
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	for start, line := range lines {
		if strings.TrimSpace(line) != key+":" {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		block := []string{line}
		for _, next := range lines[start+1:] {
			nextIndent := len(next) - len(strings.TrimLeft(next, " "))
			if nextIndent < indent || (nextIndent == indent && !strings.HasPrefix(strings.TrimSpace(next), "- ")) {
				break
			}
			block = append(block, next)
		}
		return block
	}
	return nil
}

// withOriginalVolumesAndOwners rebuilds the pre-change standard text of a Pod
// from its current standard text: spec.volumes and metadata.ownerReferences of
// the object are re-inserted from obj, depth-capped as trimForSummary did.
func withOriginalVolumesAndOwners(obj *unstructured.Unstructured, standard string) (string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(standard), &doc); err != nil {
		return "", err
	}
	volumes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "volumes")
	owners, _, _ := unstructured.NestedSlice(obj.Object, "metadata", "ownerReferences")
	object := doc["object"].(map[string]any)
	object["spec"].(map[string]any)["volumes"] = capDepth(volumes, 2)
	object["metadata"].(map[string]any)["ownerReferences"] = capDepth(owners, 2)
	return FormatValue(doc)
}

// emptyLogsCore is a logs core holding pod prod/web-1 with container app and
// init container init, whose every log stream is empty.
func emptyLogsCore() *logsCore {
	return newLogsCore(textSource(""), newPod("prod", "web-1", []string{"app"}, "init"))
}

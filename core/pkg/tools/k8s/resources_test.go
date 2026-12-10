package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type resourcesTestSuite struct {
	suite.Suite
}

func TestResourcesTestSuite(t *testing.T) {
	suite.Run(t, new(resourcesTestSuite))
}

var (
	podsRes       = APIResource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true}
	nodesRes      = APIResource{Version: "v1", Name: "nodes", Kind: "Node"}
	namespacesRes = APIResource{Version: "v1", Name: "namespaces", Kind: "Namespace"}
	deployRes     = APIResource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true}
	podCols       = []string{"Name", "Status"}
)

const podObject = `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"web-1","namespace":"default",
"managedFields":[{"manager":"kubectl"}],
"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}","keep":"me"}},
"spec":{"containers":[{"name":"c","env":[{"name":"PW","valueFrom":{"secretKeyRef":{"name":"db","key":"pw"}}}]}],
"volumes":[{"name":"v","secret":{"secretName":"tls"}}]}}`

func (s *resourcesTestSuite) lastRequest(api *fakeAPI) recordedRequest {
	reqs := api.requests()
	s.Require().NotEmpty(reqs)
	return reqs[len(reqs)-1]
}

func (s *resourcesTestSuite) TestTablePaths() {
	body := tableDoc(s.T(), "", nil, podCols, []string{"web-1", "Running"})
	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods":           {Body: body},
		"/api/v1/namespaces/prod/pods":              {Body: body},
		"/api/v1/pods":                              {Body: body},
		"/api/v1/namespaces/prod/pods/web-1":        {Body: body},
		"/api/v1/nodes":                             {Body: body},
		"/apis/apps/v1/namespaces/prod/deployments": {Body: body},
	})
	ctx := context.Background()
	cases := []struct {
		req  GetRequest
		path string
	}{
		{GetRequest{Resource: podsRes}, "/api/v1/namespaces/default/pods"},
		{GetRequest{Resource: podsRes, Namespace: "prod"}, "/api/v1/namespaces/prod/pods"},
		{GetRequest{Resource: podsRes, AllNamespaces: true}, "/api/v1/pods"},
		{GetRequest{Resource: podsRes, Namespace: "prod", Name: "web-1"}, "/api/v1/namespaces/prod/pods/web-1"},
		{GetRequest{Resource: nodesRes, Namespace: "ignored"}, "/api/v1/nodes"},
		{GetRequest{Resource: deployRes, Namespace: "prod"}, "/apis/apps/v1/namespaces/prod/deployments"},
	}
	for _, tc := range cases {
		_, err := c.Table(ctx, tc.req)
		s.Require().NoError(err, tc.path)
		last := s.lastRequest(api)
		s.Equal(tc.path, last.Path)
		s.Contains(last.Accept, "as=Table;v=v1;g=meta.k8s.io")
	}
}

func (s *resourcesTestSuite) TestTableQueryAndContinuation() {
	remaining := int64(3)
	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "tok2", &remaining, podCols,
			[]string{"web-1", "Running"}, []string{"web-2", "Pending"})},
	})
	table, err := c.Table(context.Background(), GetRequest{
		Resource: podsRes, LabelSelector: "app=web", FieldSelector: "status.phase=Running", Limit: 2, Continue: "tok1",
	})
	s.Require().NoError(err)
	q, err := url.ParseQuery(s.lastRequest(api).Query)
	s.Require().NoError(err)
	s.Equal("app=web", q.Get("labelSelector"))
	s.Equal("status.phase=Running", q.Get("fieldSelector"))
	s.Equal("2", q.Get("limit"))
	s.Equal("tok1", q.Get("continue"))

	s.Equal("tok2", table.Continue)
	s.Require().NotNil(table.RemainingItem)
	s.Equal(int64(3), *table.RemainingItem)
	s.Equal([]TableColumn{{Name: "Name", Type: "string"}, {Name: "Status", Type: "string"}}, table.Columns)
	s.Require().Len(table.Rows, 2)
	row := table.Rows[0]
	s.Equal([]any{"web-1", "Running"}, row.Cells)
	s.Equal("web-1", row.Name)
	s.Equal("default", row.Namespace)
	s.Equal("uid-web-1", row.UID)
	s.Equal([]OwnerRef{{Kind: "ReplicaSet", Name: "owner-web-1", UID: "own-web-1"}}, row.Owners)
}

func (s *resourcesTestSuite) TestTableNamedGetOmitsListParams() {
	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods/web-1": {Body: tableDoc(s.T(), "", nil, podCols, []string{"web-1", "Running"})},
	})
	_, err := c.Table(context.Background(), GetRequest{Resource: podsRes, Name: "web-1", Limit: 5, LabelSelector: "a=b"})
	s.Require().NoError(err)
	q, err := url.ParseQuery(s.lastRequest(api).Query)
	s.Require().NoError(err)
	for _, key := range []string{"labelSelector", "limit", "fieldSelector", "continue"} {
		s.False(q.Has(key), key)
	}
}

func (s *resourcesTestSuite) TestTableCRDPrinterColumns() {
	body := tableDoc(s.T(), "", nil, []string{"Name", "Size", "Age"}, []string{"w1", "large", "5d"})
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/apis/example.com/v1/namespaces/default/widgets": {Body: body},
	})
	res, err := c.ResolveKind(context.Background(), "wd")
	s.Require().NoError(err)
	table, err := c.Table(context.Background(), GetRequest{Resource: res})
	s.Require().NoError(err)
	s.Equal("Size", table.Columns[1].Name)
	s.Equal("large", table.Rows[0].Cells[1])
}

func (s *resourcesTestSuite) TestTableRowWithoutMetadata() {
	body := `{"kind":"Table","columnDefinitions":[{"name":"Name"}],"rows":[{"cells":["x"]},{"cells":["y"],"object":"bad"}]}`
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{"/api/v1/nodes": {Body: body}})
	table, err := c.Table(context.Background(), GetRequest{Resource: nodesRes})
	s.Require().NoError(err)
	s.Require().Len(table.Rows, 2)
	s.Equal([]any{"x"}, table.Rows[0].Cells)
	s.Empty(table.Rows[0].Name)
	s.Empty(table.Rows[1].Name)
}

func (s *resourcesTestSuite) TestTableMalformedBody() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{"/api/v1/nodes": {Body: "not json"}})
	_, err := c.Table(context.Background(), GetRequest{Resource: nodesRes})
	s.Require().Error(err)
}

func (s *resourcesTestSuite) TestObjectIsCleaned() {
	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods/web-1": {Body: podObject},
		"/api/v1/nodes/n1":                      {Body: `{"kind":"Node","metadata":{"name":"n1"}}`},
	})
	obj, err := c.Object(context.Background(), GetRequest{Resource: podsRes, Name: "web-1"})
	s.Require().NoError(err)
	s.NotContains(obj.Object["metadata"], "managedFields")
	s.Equal(map[string]string{"keep": "me"}, obj.GetAnnotations())
	s.Equal("web-1", obj.GetName())
	s.Equal("/api/v1/namespaces/default/pods/web-1", s.lastRequest(api).Path)

	node, err := c.Object(context.Background(), GetRequest{Resource: nodesRes, Name: "n1"})
	s.Require().NoError(err)
	s.Equal("n1", node.GetName())
	s.Equal("/api/v1/nodes/n1", s.lastRequest(api).Path)
}

func (s *resourcesTestSuite) TestObjectRequiresName() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	_, err := c.Object(context.Background(), GetRequest{Resource: podsRes})
	s.Require().Error(err)
	s.Contains(err.Error(), "name")
	s.Empty(api.requests())
}

func (s *resourcesTestSuite) TestSecretsNeverTouchTheNetwork() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	secrets := APIResource{Version: "v1", Name: "secrets", Kind: "Secret", Namespaced: true}
	_, err := c.Table(context.Background(), GetRequest{Resource: secrets})
	s.ErrorIs(err, ErrSecretsRefused)
	_, err = c.Object(context.Background(), GetRequest{Resource: secrets, Name: "s"})
	s.ErrorIs(err, ErrSecretsRefused)
	s.Empty(api.requests())
}

func (s *resourcesTestSuite) TestScopeRules() {
	nsBody := tableDoc(s.T(), "", nil, []string{"Name"}, []string{"a"}, []string{"b"}, []string{"c"})
	c, api := newRoutedCluster(s.T(), Options{AllowedNamespaces: []string{"a", "c"}}, map[string]stubResponse{
		"/api/v1/namespaces/a/pods": {Body: tableDoc(s.T(), "", nil, podCols, []string{"p", "Running"})},
		"/api/v1/namespaces":        {Body: nsBody},
	})
	ctx := context.Background()

	_, err := c.Table(ctx, GetRequest{Resource: podsRes, Namespace: "a"})
	s.Require().NoError(err)

	for name, req := range map[string]GetRequest{
		"other namespace":  {Resource: podsRes, Namespace: "b"},
		"default ns":       {Resource: podsRes},
		"all namespaces":   {Resource: podsRes, AllNamespaces: true},
		"cluster scoped":   {Resource: nodesRes},
		"object, other ns": {Resource: podsRes, Namespace: "b", Name: "x"},
	} {
		before := len(api.requests())
		var err error
		if req.Name == "" {
			_, err = c.Table(ctx, req)
		} else {
			_, err = c.Object(ctx, req)
		}
		s.ErrorIs(err, ErrScope, name)
		s.Len(api.requests(), before, name)
	}

	table, err := c.Table(ctx, GetRequest{Resource: namespacesRes})
	s.Require().NoError(err)
	s.Require().Len(table.Rows, 2)
	s.Equal("a", table.Rows[0].Name)
	s.Equal("c", table.Rows[1].Name)
}

func (s *resourcesTestSuite) TestEmptyAllowlistPermitsEverything() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/pods":  {Body: tableDoc(s.T(), "", nil, podCols)},
		"/api/v1/nodes": {Body: tableDoc(s.T(), "", nil, podCols)},
	})
	_, err := c.Table(context.Background(), GetRequest{Resource: podsRes, AllNamespaces: true})
	s.NoError(err)
	_, err = c.Table(context.Background(), GetRequest{Resource: nodesRes})
	s.NoError(err)
}

func (s *resourcesTestSuite) TestNamespaceAndAllNamespacesConflict() {
	for _, allowed := range [][]string{nil, {"a"}} {
		c, api := newRoutedCluster(s.T(), Options{AllowedNamespaces: allowed}, nil)
		_, err := c.Table(context.Background(), GetRequest{Resource: podsRes, Namespace: "a", AllNamespaces: true})
		s.Require().Error(err)
		s.Contains(err.Error(), "mutually exclusive")
		_, err = c.Table(context.Background(), GetRequest{Resource: podsRes, Name: "x", AllNamespaces: true})
		s.Require().Error(err)
		s.Contains(err.Error(), "all_namespaces")
		s.Empty(api.requests())
	}
}

func (s *resourcesTestSuite) TestAPIErrors() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/prod/pods":         {Status: 403, Body: statusBody(403, "Forbidden", "pods is forbidden")},
		"/api/v1/namespaces/prod/pods/missing": {Status: 404, Body: statusBody(404, "NotFound", `pods "missing" not found`)},
	})
	ctx := context.Background()
	var apiErr *APIError

	_, err := c.Table(ctx, GetRequest{Resource: podsRes, Namespace: "prod"})
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("Forbidden", apiErr.Reason)
	s.Equal("list", apiErr.Verb)
	s.Equal("pods", apiErr.Resource)
	s.Equal("prod", apiErr.Namespace)
	s.Equal("a", apiErr.Context)

	_, err = c.Table(ctx, GetRequest{Resource: podsRes, Namespace: "prod", Name: "missing"})
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("NotFound", apiErr.Reason)
	s.Equal("get", apiErr.Verb)
	s.Equal(`pods "missing" not found in namespace "prod"`, apiErr.Message, "the namespace is intentionally appended")

	_, err = c.Object(ctx, GetRequest{Resource: podsRes, Namespace: "prod", Name: "missing"})
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("NotFound", apiErr.Reason)
}

func (s *resourcesTestSuite) TestTimeout() {
	c, _ := newRoutedCluster(s.T(), Options{RequestTimeout: 50 * time.Millisecond}, map[string]stubResponse{
		"/api/v1/nodes": {Delay: 400 * time.Millisecond, Body: "{}"},
	})
	_, err := c.Table(context.Background(), GetRequest{Resource: nodesRes})
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("Timeout", apiErr.Reason)
	s.NotEmpty(apiErr.Server)
}

func (s *resourcesTestSuite) TestClosedServerIsTransportError() {
	c, api := newRoutedCluster(s.T(), Options{}, nil)
	api.Close()
	_, err := c.Table(context.Background(), GetRequest{Resource: nodesRes})
	var apiErr *APIError
	s.Require().ErrorAs(err, &apiErr)
	s.Equal("Unreachable", apiErr.Reason)
	s.Equal(api.URL, apiErr.Server)
	s.Equal("a", apiErr.Context)
}

func (s *resourcesTestSuite) TestToAPIErrorPassesThroughAPIError() {
	orig := &APIError{Reason: "X", Message: "m"}
	s.Same(orig, toAPIError(ContextInfo{Name: "a"}, orig, "get", "pods", ""))
	var apiErr *APIError
	s.Require().ErrorAs(toAPIError(ContextInfo{Server: "https://x"}, context.DeadlineExceeded, "get", "pods", ""), &apiErr)
	s.Equal("Timeout", apiErr.Reason)
	s.Equal("https://x", apiErr.Server)
	s.Require().ErrorAs(toAPIError(ContextInfo{}, errors.New("boom"), "get", "pods", ""), &apiErr)
	s.Equal("Unreachable", apiErr.Reason)
}

func (s *resourcesTestSuite) TestFilterRowsByName() {
	rows := []TableRow{{Name: "a"}, {Name: "b"}}
	s.Len(filterRowsByName(rows, nil), 2)
	s.Len(filterRowsByName(rows, []string{"b"}), 1)
	s.Empty(filterRowsByName(rows, []string{"z"}))
}

// handler tests

// serve starts a server over a routed cluster and returns the client session and API.
func (s *resourcesTestSuite) serve(opts Options, extra map[string]stubResponse) (*mcp.ClientSession, *fakeAPI) {
	api := newFakeAPI(s.T())
	api.routes = discoveryRoutes(s.T())
	for k, v := range extra {
		api.routes[k] = v
	}
	opts.Kubeconfig = writeKubeconfig(s.T(), testKubeconfig(api.URL, "a", "a"))
	norm, err := normalizeOptions(opts)
	s.Require().NoError(err)
	cluster, err := newCluster(norm)
	s.Require().NoError(err)
	return connectClient(s.T(), newServerWith(cluster, newFormatter(norm), norm)), api
}

func (s *resourcesTestSuite) TestHandlerAPIResources() {
	cs, _ := s.serve(Options{}, nil)
	res := callTool(s.T(), cs, ToolAPIResources, nil)
	s.False(res.IsError)
	txt := resultText(res)
	s.Contains(txt, "context: a  cluster: cl-a")
	s.Contains(txt, "v1 namespaced: events (ev), pods (po)")
	s.Contains(txt, "apps/v1 namespaced: deployments (deploy)")
	s.NotContains(txt, "NAME")
	s.Contains(txt, "secrets")

	res = callTool(s.T(), cs, ToolAPIResources, map[string]any{"api_group": "apps", "namespaced": true})
	txt = resultText(res)
	s.Contains(txt, "deployments")
	s.NotContains(txt, "pods")

	res = callTool(s.T(), cs, ToolAPIResources, map[string]any{"api_group": "core", "namespaced": false})
	txt = resultText(res)
	s.Contains(txt, "nodes")
	s.NotContains(txt, "pods")
}

// reviewsRoutes adds a create-only kind to the example.com group.
func (s *resourcesTestSuite) reviewsRoutes() map[string]stubResponse {
	reviews := apiResourceDoc("reviews", "Review", true)
	reviews["verbs"] = []string{"create"}
	return map[string]stubResponse{"/apis/example.com/v1": {Body: jsonBody(s.T(), map[string]any{
		"kind": "APIResourceList", "groupVersion": "example.com/v1",
		"resources": []any{apiResourceDoc("widgets", "Widget", true, "wd"), reviews},
	})}}
}

func (s *resourcesTestSuite) TestHandlerAPIResourcesOverviewHidesUnreadable() {
	cs, _ := s.serve(Options{}, s.reviewsRoutes())
	txt := resultText(callTool(s.T(), cs, ToolAPIResources, nil))
	s.Contains(txt, "example.com/v1 namespaced: widgets (wd)")
	s.NotContains(txt, "reviews")
	s.Contains(txt, "1 unreadable kinds hidden")

	for _, args := range []map[string]any{{"api_group": "example.com"}, {"name_contains": "review"}} {
		txt = resultText(callTool(s.T(), cs, ToolAPIResources, args))
		s.Contains(txt, "reviews")
		s.NotContains(txt, "unreadable")
	}
}

func (s *resourcesTestSuite) TestHandlerAPIResourcesJSONKeepsUnreadable() {
	cs, _ := s.serve(Options{}, s.reviewsRoutes())
	res := callTool(s.T(), cs, ToolAPIResources, map[string]any{"format": "json"})
	var got struct {
		Data apiResourcesData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	var names []string
	for _, r := range got.Data.Resources {
		names = append(names, r.Name)
	}
	s.Contains(names, "reviews")
}

func (s *resourcesTestSuite) TestHandlerAPIResourcesPartialWarns() {
	cs, _ := s.serve(Options{}, map[string]stubResponse{
		"/apis/apps/v1": {Status: 500, Body: statusBody(500, "InternalError", "boom")},
	})
	res := callTool(s.T(), cs, ToolAPIResources, nil)
	s.False(res.IsError)
	s.Contains(resultText(res), "\ndiscovery incomplete: apps/v1")
	s.Contains(resultText(res), "pods")

	res = callTool(s.T(), cs, ToolAPIResources, nil)
	s.False(res.IsError)
	s.NotContains(resultText(res), "discovery incomplete")
	s.Contains(resultText(res), "pods")
}

func (s *resourcesTestSuite) TestHandlerAPIResourcesEmpty() {
	cs, _ := s.serve(Options{}, nil)
	res := callTool(s.T(), cs, ToolAPIResources, map[string]any{"name_contains": "zzz-none"})
	s.False(res.IsError)
	s.Contains(resultText(res), "no resources")
}

func (s *resourcesTestSuite) TestHandlerAPIResourcesJSON() {
	cs, _ := s.serve(Options{}, nil)
	res := callTool(s.T(), cs, ToolAPIResources, map[string]any{"api_group": "core", "format": "json"})
	var got struct {
		Data apiResourcesData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.NotEmpty(got.Data.Resources)
}

func (s *resourcesTestSuite) TestHandlerGetResourcesSummary() {
	remaining := int64(7)
	cs, api := s.serve(Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "next", &remaining, podCols, []string{"web-1", "Running"})},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "po", "limit": 1, "continue": "c0", "label_selector": "app=web"})
	s.False(res.IsError, resultText(res))
	txt := resultText(res)
	s.Contains(txt, "context: a  cluster: cl-a  namespace: default")
	s.Contains(txt, "continue: next  remaining: 7")
	s.Contains(txt, "NAME")
	s.Contains(txt, "web-1\tRunning")
	q, err := url.ParseQuery(s.lastRequest(api).Query)
	s.Require().NoError(err)
	s.Equal("c0", q.Get("continue"))
	s.Equal("1", q.Get("limit"))
}

func (s *resourcesTestSuite) TestHandlerGetResourcesFull() {
	cs, _ := s.serve(Options{}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: podObject},
		"/api/v1/namespaces/default/pods/web-1":            {Body: podObject},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "deployments.apps", "name": "web", "output": "full"})
	s.False(res.IsError, resultText(res))
	s.NotContains(resultText(res), "managedFields")
	s.NotContains(resultText(res), "last-applied-configuration")
	s.Contains(resultText(res), "keep")

	res = callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "name": "web-1", "output": "full", "format": "json"})
	var got struct {
		Data map[string]any `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.Equal("Pod", got.Data["kind"])
}

const podList = `{"apiVersion":"v1","kind":"PodList","metadata":{"continue":"tok2"},"items":[` + podObject + `]}`

func (s *resourcesTestSuite) TestHandlerFullList() {
	cs, api := s.serve(Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: podList},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{
		"kind": "pods", "output": "full", "label_selector": "app=web", "limit": 1, "continue": "tok1",
	})
	s.False(res.IsError, resultText(res))
	txt := resultText(res)
	s.Contains(txt, "continue: tok2\n")
	s.NotContains(txt, "managedFields")
	s.NotContains(txt, "last-applied-configuration")
	s.Contains(txt, "keep")
	q, err := url.ParseQuery(s.lastRequest(api).Query)
	s.Require().NoError(err)
	s.Equal("app=web", q.Get("labelSelector"))
	s.Equal("1", q.Get("limit"))
	s.Equal("tok1", q.Get("continue"))

	res = callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "output": "full", "format": "json"})
	var got struct {
		Data struct {
			Items    []map[string]any `json:"items"`
			Continue string           `json:"continue"`
		} `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.Len(got.Data.Items, 1)
	s.Equal("tok2", got.Data.Continue)
}

func (s *resourcesTestSuite) TestFullListNamespaceFilterAndErrors() {
	nsList := `{"kind":"NamespaceList","items":[{"kind":"Namespace","metadata":{"name":"a"}},{"kind":"Namespace","metadata":{"name":"b"}}]}`
	c, _ := newRoutedCluster(s.T(), Options{AllowedNamespaces: []string{"a"}}, map[string]stubResponse{
		"/api/v1/namespaces": {Body: nsList},
	})
	list, err := c.ObjectList(context.Background(), GetRequest{Resource: namespacesRes})
	s.Require().NoError(err)
	s.Require().Len(list.Items, 1)
	s.Equal("a", list.Items[0].GetName())

	c, api := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{})
	secrets := APIResource{Version: "v1", Name: "secrets", Kind: "Secret", Namespaced: true}
	_, err = c.ObjectList(context.Background(), GetRequest{Resource: secrets})
	s.Require().ErrorIs(err, ErrSecretsRefused)
	s.Empty(api.requests())
	c, api = newRoutedCluster(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	_, err = c.ObjectList(context.Background(), GetRequest{Resource: podsRes, AllNamespaces: true})
	s.Require().ErrorIs(err, ErrScope)
	s.Empty(api.requests())
}

func (s *resourcesTestSuite) TestHandlerPodSecretReferencesAreNamesOnly() {
	cs, _ := s.serve(Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods/web-1": {Body: podObject},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "name": "web-1", "output": "full"})
	txt := resultText(res)
	s.Contains(txt, "secretKeyRef")
	s.Contains(txt, "tls")
	s.NotContains(txt, "\"data\"")
}

func (s *resourcesTestSuite) TestHandlerSecretsRefusedWithZeroRequests() {
	cs, api := s.serve(Options{}, nil)
	for _, kind := range []string{"secrets", "Secret"} {
		res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": kind})
		s.True(res.IsError)
		s.Contains(resultText(res), "secrets")
	}
	s.Empty(api.requests())
}

func (s *resourcesTestSuite) TestHandlerJSONAndAIModeErrors() {
	cs, _ := s.serve(Options{AIMode: true}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Status: 403, Body: statusBody(403, "Forbidden", "nope")},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods"})
	s.True(res.IsError)
	var got struct {
		Error errorBody `json:"error"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.Equal("Forbidden", got.Error.Reason)
	s.Equal("list", got.Error.Verb)
	s.Equal("pods", got.Error.Resource)
	s.Equal("default", got.Error.Namespace)
}

func (s *resourcesTestSuite) TestHandlerJSONTable() {
	cs, _ := s.serve(Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "", nil, podCols, []string{"web-1", "Running"})},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "format": "json"})
	var got struct {
		Context string `json:"context"`
		Data    Table  `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &got))
	s.Equal("a", got.Context)
	s.Require().Len(got.Data.Rows, 1)
	s.Equal("web-1", got.Data.Rows[0].Name)
}

func (s *resourcesTestSuite) TestHandlerTruncatesBetweenRows() {
	rows := make([][]string, 50)
	for i := range rows {
		rows[i] = []string{"pod-" + string(rune('a'+i%26)) + string(rune('a'+i/26)), "Running"}
	}
	cs, _ := s.serve(Options{MaxOutputBytes: 300}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods": {Body: tableDoc(s.T(), "", nil, podCols, rows...)},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods"})
	txt := resultText(res)
	s.Contains(txt, "[truncated:")
	s.Contains(txt, "records")
	s.Contains(txt, "pod-aa\tRunning\n")
}

func (s *resourcesTestSuite) TestHandlerValidation() {
	cs, api := s.serve(Options{}, nil)
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"empty kind", map[string]any{"kind": ""}, `"kind"`},
		{"bad name", map[string]any{"kind": "pods", "name": "Pod_1"}, `"name"`},
		{"bad namespace", map[string]any{"kind": "pods", "namespace": "../x"}, `"namespace"`},
		{"bad label selector", map[string]any{"kind": "pods", "label_selector": "a===b"}, "label selector"},
		{"bad field selector", map[string]any{"kind": "pods", "field_selector": "a"}, "field selector"},
		{"negative limit", map[string]any{"kind": "pods", "limit": -1}, `"limit"`},
		{"bad output", map[string]any{"kind": "pods", "output": "verbose"}, `"verbose"`},
		{"bad format", map[string]any{"kind": "pods", "format": "yaml"}, `"yaml"`},
		{"namespace and all", map[string]any{"kind": "pods", "namespace": "a", "all_namespaces": true}, "mutually exclusive"},
		{"unknown kind", map[string]any{"kind": "gadgets"}, "k8s_api_resources"},
	}
	for _, tc := range cases {
		res := callTool(s.T(), cs, ToolGetResources, tc.args)
		s.True(res.IsError, tc.name)
		s.Contains(resultText(res), tc.want, tc.name)
	}
	for _, r := range api.requests() {
		s.NotContains(r.Path, "/pods", "validation errors must not reach the pods API")
	}
}

func (s *resourcesTestSuite) TestHandlerInvalidArguments() {
	ks := &k8sServer{cluster: &stubCluster{}, fmt: newTestFormatter(Options{})}
	res, err := ks.handleGetResources(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte("{")}})
	s.Require().NoError(err)
	s.True(res.IsError)
	res, err = ks.handleAPIResources(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: []byte("{")}})
	s.Require().NoError(err)
	s.True(res.IsError)
}

func (s *resourcesTestSuite) TestHandlerScopeErrors() {
	cs, api := s.serve(Options{AllowedNamespaces: []string{"a"}}, nil)
	for _, args := range []map[string]any{
		{"kind": "pods", "namespace": "b"},
		{"kind": "pods", "all_namespaces": true},
		{"kind": "nodes"},
	} {
		res := callTool(s.T(), cs, ToolGetResources, args)
		s.True(res.IsError, args)
		s.Contains(resultText(res), "allowed namespaces: a")
	}
	for _, r := range api.requests() {
		s.NotContains(r.Path, "/pods")
		s.NotContains(r.Path, "/nodes")
	}
}

func (s *resourcesTestSuite) TestHandlerFullOutputAPIErrors() {
	cs, _ := s.serve(Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/pods":       {Status: 403, Body: statusBody(403, "Forbidden", "no list")},
		"/api/v1/namespaces/default/pods/web-1": {Status: 404, Body: statusBody(404, "NotFound", "gone")},
	})
	res := callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "output": "full"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Forbidden")
	res = callTool(s.T(), cs, ToolGetResources, map[string]any{"kind": "pods", "name": "web-1", "output": "full"})
	s.True(res.IsError)
	s.Contains(resultText(res), "NotFound")
}

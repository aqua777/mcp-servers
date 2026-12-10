package k8s

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

type describeTestSuite struct {
	suite.Suite
}

func TestDescribeTestSuite(t *testing.T) {
	suite.Run(t, new(describeTestSuite))
}

const podPath = "/api/v1/namespaces/default/pods/web-1"

func (s *describeTestSuite) TestObjectAndOrderedEvents() {
	pod := objDoc("Pod", "web-1", "p1", "")
	pod["metadata"].(map[string]any)["managedFields"] = []any{map[string]any{"manager": "kubectl"}}
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		podPath: {Body: jsonBody(s.T(), pod)},
		"/api/v1/namespaces/default/events": eventListBody(s.T(),
			eventDoc("BackOff", "Warning", "restarting", "web-1", "2026-01-01T10:05:00Z", ""),
			eventDoc("Pulled", "Normal", "pulled image", "web-1", "2026-01-01T10:00:00Z", "")),
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1"})
	text := resultText(res)
	s.False(res.IsError, text)
	s.NotContains(text, "managedFields")
	s.Contains(text, "Pod default/web-1")
	s.Less(strings.Index(text, "Pulled"), strings.Index(text, "BackOff"))
	s.NotContains(text, "Children:")
	sel := api.queryOf(s.T(), "/api/v1/namespaces/default/events").Get("fieldSelector")
	s.Equal("involvedObject.kind=Pod,involvedObject.name=web-1", sel)
}

func (s *describeTestSuite) TestDeploymentChildrenMatchedByOwnerUID() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: jsonBody(s.T(), objDoc("Deployment", "web", "d1", ""))},
		"/apis/apps/v1/namespaces/default/replicasets": listBody(s.T(), "ReplicaSetList",
			objDoc("ReplicaSet", "web-abc", "rs1", "d1"),
			objDoc("ReplicaSet", "web-other", "rs2", "someone-else")),
		"/api/v1/namespaces/default/pods": listBody(s.T(), "PodList",
			objDoc("Pod", "web-abc-1", "p1", "rs1"),
			objDoc("Pod", "web-abc-impostor", "p2", "rs2"),
			objDoc("Pod", "web-abc-2", "p3", "rs1")),
		"/api/v1/namespaces/default/events": eventListBody(s.T()),
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web", "format": "json"})
	s.False(res.IsError, resultText(res))
	var env struct {
		Data describeData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Require().Len(env.Data.Children, 1)
	rs := env.Data.Children[0]
	s.Equal("ReplicaSet", rs.Kind)
	s.Equal("web-abc", rs.Name)
	s.Equal([]childNode{{Kind: "Pod", Name: "web-abc-1"}, {Kind: "Pod", Name: "web-abc-2"}}, rs.Children)

	text := resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web"}))
	s.Contains(text, "Children:\n  ReplicaSet/web-abc\n    Pod/web-abc-1\n    Pod/web-abc-2")
	s.Contains(text, "no events found")
}

func (s *describeTestSuite) TestStatefulSetAndDaemonSetListDirectPods() {
	cases := []struct{ kind, resource, path string }{
		{"StatefulSet", "sts", "/apis/apps/v1/namespaces/default/statefulsets/db"},
		{"DaemonSet", "ds", "/apis/apps/v1/namespaces/default/daemonsets/db"},
	}
	for _, tc := range cases {
		cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
			tc.path: {Body: jsonBody(s.T(), objDoc(tc.kind, "db", "o1", ""))},
			"/api/v1/namespaces/default/pods": listBody(s.T(), "PodList",
				objDoc("Pod", "db-0", "p1", "o1"), objDoc("Pod", "db-x", "p2", "o2")),
			"/api/v1/namespaces/default/events": eventListBody(s.T()),
		})
		text := resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": tc.resource, "name": "db"}))
		s.Contains(text, "Children:\n  Pod/db-0", tc.kind)
		s.NotContains(text, "db-x", tc.kind)
	}
}

func (s *describeTestSuite) TestConfigMapHasNoChildrenSection() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/api/v1/namespaces/default/configmaps/cfg": {Body: jsonBody(s.T(), objDoc("ConfigMap", "cfg", "c1", ""))},
		"/api/v1/namespaces/default/events":         eventListBody(s.T()),
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "cm", "name": "cfg"})
	s.False(res.IsError)
	s.NotContains(resultText(res), "Children:")
	s.Empty(api.requestsTo("/api/v1/namespaces/default/pods"))
}

func (s *describeTestSuite) TestUnknownObjectIsNotFound() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		podPath: {Status: 404, Body: statusBody(404, "NotFound", `pods "web-1" not found`)},
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1"})
	s.True(res.IsError)
	s.Contains(resultText(res), "NotFound")
}

func (s *describeTestSuite) TestSecretsRefusedWithZeroRequests() {
	cs, api := serveTools(s.T(), Options{}, nil)
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "secrets", "name": "tls"})
	s.True(res.IsError)
	s.Contains(resultText(res), "secrets are never read")
	s.Empty(api.requests())
}

func (s *describeTestSuite) TestRejectsDisallowedNamespace() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1", "namespace": "b"})
	s.True(res.IsError)
	s.Contains(resultText(res), "not allowed")
	s.Empty(api.requestsTo("/api/v1/namespaces/b/pods/web-1"))
}

func (s *describeTestSuite) TestValidationAndErrors() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		podPath:                             {Body: jsonBody(s.T(), objDoc("Pod", "web-1", "p1", ""))},
		"/api/v1/namespaces/default/events": {Status: 403, Body: statusBody(403, "Forbidden", "no events")},
	})
	for _, args := range []map[string]any{
		{"name": "web-1"}, {"kind": "pods"}, {"kind": "pods", "name": "Bad_Name"}, {"kind": "nothings", "name": "x"},
	} {
		res := callTool(s.T(), cs, ToolDescribe, args)
		s.True(res.IsError, args)
	}
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Forbidden")
}

func (s *describeTestSuite) TestChildListFailureIsReported() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/statefulsets/db": {Body: jsonBody(s.T(), objDoc("StatefulSet", "db", "o1", ""))},
		"/api/v1/namespaces/default/events":                eventListBody(s.T()),
		"/api/v1/namespaces/default/pods":                  {Status: 403, Body: statusBody(403, "Forbidden", "no pods")},
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "sts", "name": "db"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Forbidden")
}

func (s *describeTestSuite) TestDeploymentChildFailuresAreReported() {
	deploy := stubResponse{Body: jsonBody(s.T(), objDoc("Deployment", "web", "d1", ""))}
	forbidden := stubResponse{Status: 403, Body: statusBody(403, "Forbidden", "denied")}
	for _, failing := range []string{"/apis/apps/v1/namespaces/default/replicasets", "/api/v1/namespaces/default/pods"} {
		cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
			"/apis/apps/v1/namespaces/default/deployments/web": deploy,
			"/api/v1/namespaces/default/events":                eventListBody(s.T()),
			"/apis/apps/v1/namespaces/default/replicasets":     listBody(s.T(), "ReplicaSetList"),
			"/api/v1/namespaces/default/pods":                  listBody(s.T(), "PodList"),
			failing:                                            forbidden,
		})
		res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web"})
		s.True(res.IsError, failing)
	}
}

func (s *describeTestSuite) TestNamespaceNotAllowedAndChildListError() {
	cs, _ := serveTools(s.T(), Options{AllowedNamespaces: []string{"default"}}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: jsonBody(s.T(), objDoc("Deployment", "web", "d1", ""))},
		"/apis/apps/v1/namespaces/default/replicasets":     {Status: 403, Body: statusBody(403, "Forbidden", "no rs")},
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "pods", "name": "web-1", "namespace": "other"})
	s.True(res.IsError)
	s.Contains(resultText(res), "not allowed")
	res = callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web"})
	s.True(res.IsError)
	s.Contains(resultText(res), "Forbidden")
}

func (s *describeTestSuite) TestChildKindMissingFromDiscovery() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1": {Body: jsonBody(s.T(), map[string]any{"kind": "APIResourceList", "groupVersion": "apps/v1", "resources": []any{
			apiResourceDoc("deployments", "Deployment", true, "deploy"),
		}})},
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: jsonBody(s.T(), objDoc("Deployment", "web", "d1", ""))},
		"/api/v1/namespaces/default/events":                eventListBody(s.T()),
	})
	res := callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web"})
	s.True(res.IsError)
}

func rsChildren(empty int, live ...string) []childNode {
	var nodes []childNode
	for i := 0; i < empty; i++ {
		nodes = append(nodes, childNode{Kind: "ReplicaSet", Name: "old-" + string(rune('a'+i))})
	}
	for _, name := range live {
		nodes = append(nodes, childNode{Kind: "ReplicaSet", Name: name, Children: []childNode{{Kind: "Pod", Name: name + "-1"}}})
	}
	return nodes
}

func (s *describeTestSuite) TestCollapseEmptyReplicaSets() {
	kept, n := collapseEmptyReplicaSets(rsChildren(3, "live"))
	s.Equal(3, n)
	s.Equal(rsChildren(0, "live"), kept)

	kept, n = collapseEmptyReplicaSets(rsChildren(0, "live"))
	s.Equal(0, n)
	s.Len(kept, 1)

	kept, n = collapseEmptyReplicaSets(rsChildren(2))
	s.Equal(2, n)
	s.Empty(kept)

	kept, n = collapseEmptyReplicaSets([]childNode{{Kind: "Pod", Name: "p"}})
	s.Equal(0, n)
	s.Len(kept, 1)
}

func (s *describeTestSuite) TestRenderDescribeSummarisesEmptyReplicaSets() {
	out := renderDescribe("body", nil, rsChildren(3, "live"))
	s.Contains(out, "Children:\n  ReplicaSet/live\n    Pod/live-1\n  +3 ReplicaSets with no pods")
	s.NotContains(out, "old-a")

	s.NotContains(renderDescribe("body", nil, rsChildren(0, "live")), "with no pods")

	only := renderDescribe("body", nil, rsChildren(2))
	s.Contains(only, "Children:\n  +2 ReplicaSets with no pods")
	s.NotContains(only, "ReplicaSet/")
}

func (s *describeTestSuite) TestEmptyReplicaSetsCollapseOnlyInText() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/apps/v1/namespaces/default/deployments/web": {Body: jsonBody(s.T(), objDoc("Deployment", "web", "d1", ""))},
		"/apis/apps/v1/namespaces/default/replicasets": listBody(s.T(), "ReplicaSetList",
			objDoc("ReplicaSet", "web-old1", "rs1", "d1"),
			objDoc("ReplicaSet", "web-old2", "rs2", "d1"),
			objDoc("ReplicaSet", "web-live", "rs3", "d1")),
		"/api/v1/namespaces/default/pods":   listBody(s.T(), "PodList", objDoc("Pod", "web-live-1", "p1", "rs3")),
		"/api/v1/namespaces/default/events": eventListBody(s.T()),
	})
	text := resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web"}))
	s.Contains(text, "ReplicaSet/web-live\n    Pod/web-live-1\n  +2 ReplicaSets with no pods")
	s.NotContains(text, "web-old1")

	var env struct {
		Data describeData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(callTool(s.T(), cs, ToolDescribe, map[string]any{"kind": "deploy", "name": "web", "format": "json"}))), &env))
	s.Len(env.Data.Children, 3)
}

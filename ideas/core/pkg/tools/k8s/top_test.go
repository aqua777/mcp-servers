package k8s

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
)

type topTestSuite struct {
	suite.Suite
}

func TestTopTestSuite(t *testing.T) {
	suite.Run(t, new(topTestSuite))
}

const (
	podMetricsPath  = "/apis/metrics.k8s.io/v1beta1/namespaces/default/pods"
	nodeMetricsPath = "/apis/metrics.k8s.io/v1beta1/nodes"
	podListPath     = "/api/v1/namespaces/default/pods"
	nodeListPath    = "/api/v1/nodes"
)

// topText returns the tool text without the leading context header line.
func topText(res *mcp.CallToolResult) string {
	text := resultText(res)
	if rest, ok := strings.CutPrefix(text, "context:"); ok {
		_, body, _ := strings.Cut(rest, "\n")
		return body
	}
	return text
}

func (s *topTestSuite) podMetrics() stubResponse {
	return stubResponse{Body: jsonBody(s.T(), map[string]any{"kind": "PodMetricsList", "items": []any{
		map[string]any{
			"metadata": map[string]any{"name": "web-1", "namespace": "default"},
			"containers": []any{
				map[string]any{"name": "app", "usage": map[string]any{"cpu": "250m", "memory": "128Mi"}},
				map[string]any{"name": "sidecar", "usage": map[string]any{"cpu": "1", "memory": "262144Ki"}},
			},
		},
	}})}
}

// podSpecDoc is a pod with one container per entry of containers: name, then
// requests and limits as {"cpu": ..., "memory": ...} maps.
func podSpecDoc(name string, containers ...[3]any) map[string]any {
	list := make([]any, len(containers))
	for i, c := range containers {
		list[i] = map[string]any{"name": c[0], "resources": map[string]any{"requests": c[1], "limits": c[2]}}
	}
	doc := objDoc("Pod", name, "uid-"+name, "")
	doc["spec"] = map[string]any{"containers": list}
	return doc
}

// webPods serves the pod specs matching podMetrics.
func (s *topTestSuite) webPods() stubResponse {
	return listBody(s.T(), "PodList", podSpecDoc("web-1",
		[3]any{"app", map[string]any{"cpu": "500m", "memory": "256Mi"}, map[string]any{"memory": "512Mi"}},
		[3]any{"sidecar", map[string]any{"cpu": "500m", "memory": "256Mi"}, map[string]any{"memory": "512Mi"}}))
}

func (s *topTestSuite) TestPodsAggregatedPerPodWithSelector() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.podMetrics(), podListPath: s.webPods()})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "label_selector": "app=web"})
	text := topText(res)
	s.False(res.IsError, text)
	s.Equal("NAME\tCPU\tCPU%REQ\tMEM\tMEM%REQ\tMEM%LIM\nweb-1\t1250m\t125%\t384Mi\t75%\t38%", text)
	s.Equal("app=web", api.queryOf(s.T(), podMetricsPath).Get("labelSelector"))
	s.Equal("app=web", api.queryOf(s.T(), podListPath).Get("labelSelector"))
}

func (s *topTestSuite) TestContainersTrueShowsPerContainerRows() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.podMetrics(), podListPath: s.webPods()})
	text := topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "containers": true}))
	s.Equal("NAME\tCPU\tCPU%REQ\tMEM\tMEM%REQ\tMEM%LIM\n"+
		"web-1/sidecar\t1000m\t200%\t256Mi\t100%\t50%\n"+
		"web-1/app\t250m\t50%\t128Mi\t50%\t25%", text)
}

func (s *topTestSuite) TestNodes() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		nodeMetricsPath: {Body: jsonBody(s.T(), map[string]any{"items": []any{
			map[string]any{"metadata": map[string]any{"name": "node-1"}, "usage": map[string]any{"cpu": "500m", "memory": "2Gi"}},
		}})},
		nodeListPath: listBody(s.T(), "NodeList", map[string]any{
			"kind": "Node", "metadata": map[string]any{"name": "node-1"},
			"status": map[string]any{"allocatable": map[string]any{"cpu": "2", "memory": "8Gi"}},
		}),
	})
	text := topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes"}))
	s.Equal("NAME\tCPU\tCPU%\tMEM\tMEM%\nnode-1\t500m\t25%\t2048Mi\t25%", text)
}

// manyPodMetrics serves n pods named pod-NN whose CPU grows with the number
// and whose memory shrinks with it.
func (s *topTestSuite) manyPodMetrics(n int) stubResponse {
	items := make([]any, n)
	for i := range items {
		items[i] = map[string]any{
			"metadata": map[string]any{"name": fmt.Sprintf("pod-%02d", i), "namespace": "default"},
			"containers": []any{map[string]any{"name": "app", "usage": map[string]any{
				"cpu": fmt.Sprintf("%dm", 10+i), "memory": fmt.Sprintf("%dMi", 100+n-i),
			}}},
		}
	}
	return stubResponse{Body: jsonBody(s.T(), map[string]any{"items": items})}
}

func (s *topTestSuite) TestDefaultSortAndLimit() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.manyPodMetrics(40), podListPath: listBody(s.T(), "PodList")})
	lines := strings.Split(topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods"})), "\n")
	s.Len(lines, 1+defaultTopLimit+1)
	s.True(strings.HasPrefix(lines[1], "pod-39\t49m\t-\t"), lines[1])
	s.Equal("[showing 25 of 40 by cpu; raise limit or try sort_by=memory]", lines[len(lines)-1])
}

func (s *topTestSuite) TestLimitMinusOneReturnsAll() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.manyPodMetrics(40), podListPath: listBody(s.T(), "PodList")})
	text := topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "limit": -1}))
	s.Len(strings.Split(text, "\n"), 1+40)
	s.NotContains(text, "showing")
}

func (s *topTestSuite) TestCustomLimitSortByMemoryAndName() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.manyPodMetrics(5), podListPath: listBody(s.T(), "PodList")})
	text := topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "sort_by": "memory", "limit": 2}))
	lines := strings.Split(text, "\n")
	s.True(strings.HasPrefix(lines[1], "pod-00\t10m"), lines[1])
	s.True(strings.HasPrefix(lines[2], "pod-01\t11m"), lines[2])
	s.Equal("[showing 2 of 5 by memory; raise limit or try sort_by=cpu]", lines[3])
	text = topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "sort_by": "name", "limit": 1}))
	s.True(strings.HasPrefix(strings.Split(text, "\n")[1], "pod-00\t"))
}

func (s *topTestSuite) TestInvalidSortAndLimit() {
	cs, api := serveTools(s.T(), Options{}, nil)
	for _, args := range []map[string]any{
		{"target": "pods", "sort_by": "bogus"}, {"target": "pods", "limit": -2}, {"target": "pods", "sort_by": "pressure"},
	} {
		res := callTool(s.T(), cs, ToolTop, args)
		s.True(res.IsError, args)
		s.Contains(topText(res), "InvalidArgument", args)
	}
	s.Empty(api.requests())
}

func (s *topTestSuite) TestPodsListForbiddenDegrades() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		podMetricsPath: s.podMetrics(),
		podListPath:    {Status: 403, Body: statusBody(403, "Forbidden", "no pods")},
	})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods"})
	s.False(res.IsError, topText(res))
	lines := strings.Split(topText(res), "\n")
	s.Require().Len(lines, 3)
	s.Equal("web-1\t1250m\t-\t384Mi\t-\t-", lines[1])
	s.Contains(lines[2], "note: percentages unavailable, could not read pods")
	s.Contains(lines[2], "Forbidden")
}

func (s *topTestSuite) TestNodesListForbiddenDegrades() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		nodeMetricsPath: {Body: jsonBody(s.T(), map[string]any{"items": []any{
			map[string]any{"metadata": map[string]any{"name": "node-1"}, "usage": map[string]any{"cpu": "500m", "memory": "2Gi"}},
		}})},
		nodeListPath: {Status: 403, Body: statusBody(403, "Forbidden", "no nodes")},
	})
	lines := strings.Split(topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes"})), "\n")
	s.Require().Len(lines, 3)
	s.Equal("node-1\t500m\t-\t2048Mi\t-", lines[1])
	s.Contains(lines[2], "could not read nodes")
}

func (s *topTestSuite) TestAllNamespacesPathAddsNamespaceColumn() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/metrics.k8s.io/v1beta1/pods": s.podMetrics(),
		"/api/v1/pods":                      s.webPods(),
	})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "all_namespaces": true})
	s.False(res.IsError, topText(res))
	s.Len(api.requestsTo("/apis/metrics.k8s.io/v1beta1/pods"), 1)
	s.Len(api.requestsTo("/api/v1/pods"), 1)
	s.Equal("NAMESPACE\tNAME\tCPU\tCPU%REQ\tMEM\tMEM%REQ\tMEM%LIM\ndefault\tweb-1\t1250m\t125%\t384Mi\t75%\t38%", topText(res))
}

func (s *topTestSuite) TestInvalidArguments() {
	cs, api := serveTools(s.T(), Options{}, nil)
	for _, args := range []map[string]any{
		{"target": "services"}, {}, {"target": "pods", "namespace": "Bad_NS"}, {"target": "pods", "label_selector": "a==="},
	} {
		s.True(callTool(s.T(), cs, ToolTop, args).IsError, args)
	}
	s.Empty(api.requests())
}

func (s *topTestSuite) TestMetricsServerMissingIsNotRetried() {
	for _, status := range []int{http.StatusNotFound, http.StatusServiceUnavailable} {
		cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
			podMetricsPath: {Status: status, Body: "no endpoints available for service \"metrics-server\""},
		})
		res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods"})
		s.True(res.IsError, status)
		s.Contains(topText(res), "metrics-server not available", status)
		s.Len(api.requestsTo(podMetricsPath), 1, status)
	}
}

func (s *topTestSuite) TestMetricsUnavailableMatchesSentinel() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		nodeMetricsPath: {Status: 503, Body: statusBody(503, "ServiceUnavailable", "unavailable")},
	})
	_, err := c.Metrics(context.Background(), MetricsRequest{Target: "nodes"})
	s.ErrorIs(err, ErrMetricsUnavailable)
}

func (s *topTestSuite) TestOtherAPIErrorsAreNotMetricsUnavailable() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{
		podMetricsPath: {Status: 403, Body: statusBody(403, "Forbidden", "denied")},
	})
	_, err := c.Metrics(context.Background(), MetricsRequest{Target: "pods"})
	s.NotErrorIs(err, ErrMetricsUnavailable)
	var apiErr *APIError
	s.ErrorAs(err, &apiErr)
	s.Equal("Forbidden", apiErr.Reason)
}

func (s *topTestSuite) TestMalformedAndInvalidRequests() {
	c, _ := newRoutedCluster(s.T(), Options{}, map[string]stubResponse{podMetricsPath: {Body: "not json"}})
	_, err := c.Metrics(context.Background(), MetricsRequest{Target: "pods"})
	s.ErrorContains(err, "decoding metrics response")
	_, err = c.Metrics(context.Background(), MetricsRequest{Target: "services"})
	s.ErrorContains(err, "invalid target")
}

func (s *topTestSuite) TestScope() {
	cs, api := serveTools(s.T(), Options{AllowedNamespaces: []string{"a"}}, nil)
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes"})
	s.True(res.IsError)
	s.Contains(topText(res), "cluster-scoped")
	res = callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "namespace": "b"})
	s.True(res.IsError)
	s.Contains(topText(res), "not allowed")
	s.Empty(api.requests())
}

func (s *topTestSuite) TestJSONFormat() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.podMetrics(), podListPath: s.webPods()})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "format": "json"})
	var env struct {
		Data topData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(topText(res)), &env))
	s.Equal(topData{Total: 1, Rows: []usageRow{{
		Namespace: "default", Name: "web-1",
		Usage:    resourceTotals{CPUMilli: 1250, MemoryBytes: 384 << 20},
		Requests: resourceTotals{CPUMilli: 1000, MemoryBytes: 512 << 20},
		Limits:   resourceTotals{MemoryBytes: 1024 << 20},
	}}}, env.Data)
}

// twoSuffixedNodes serves node metrics and allocatable for two nodes sharing a domain suffix;
// the first has the higher CPU, the second the higher memory pressure.
func (s *topTestSuite) twoSuffixedNodes() map[string]stubResponse {
	const suffix = ".us-west-2.compute.internal"
	node := func(name, cpu, mem string) (map[string]any, map[string]any) {
		return map[string]any{"metadata": map[string]any{"name": name}, "usage": map[string]any{"cpu": cpu, "memory": mem}},
			map[string]any{"kind": "Node", "metadata": map[string]any{"name": name},
				"status": map[string]any{"allocatable": map[string]any{"cpu": "4", "memory": "8Gi"}}}
	}
	m1, n1 := node("ip-10-0-1-1"+suffix, "2000m", "1Gi")
	m2, n2 := node("ip-10-0-1-2"+suffix, "500m", "7Gi")
	return map[string]stubResponse{
		nodeMetricsPath: {Body: jsonBody(s.T(), map[string]any{"items": []any{m1, m2}})},
		nodeListPath:    listBody(s.T(), "NodeList", n1, n2),
	}
}

func (s *topTestSuite) TestNodesLimitSuffixComputedOverShownRows() {
	const suffix = ".us-west-2.compute.internal"
	node := func(name, cpu string) (map[string]any, map[string]any) {
		return map[string]any{"metadata": map[string]any{"name": name}, "usage": map[string]any{"cpu": cpu, "memory": "1Gi"}},
			map[string]any{"kind": "Node", "metadata": map[string]any{"name": name},
				"status": map[string]any{"allocatable": map[string]any{"cpu": "4", "memory": "8Gi"}}}
	}
	m1, n1 := node("ip-10-0-1-1"+suffix, "3000m")
	m2, n2 := node("ip-10-0-1-2"+suffix, "2000m")
	m3, n3 := node("other.example.com", "100m")
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		nodeMetricsPath: {Body: jsonBody(s.T(), map[string]any{"items": []any{m1, m2, m3}})},
		nodeListPath:    listBody(s.T(), "NodeList", n1, n2, n3),
	})
	text := topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes", "limit": 2}))
	s.NotContains(text, "other.example.com")
	s.Contains(text, "\nip-10-0-1-1\t")
	s.Contains(text, "\nNAME: suffix \""+suffix+"\" stripped\n[showing 2 of 3")
}

func (s *topTestSuite) TestNodesStripSuffixAndSortByPressure() {
	cs, _ := serveTools(s.T(), Options{}, s.twoSuffixedNodes())
	lines := strings.Split(topText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes", "sort_by": "pressure"})), "\n")
	s.Require().Len(lines, 4)
	s.True(strings.HasPrefix(lines[1], "ip-10-0-1-2\t"), lines[1])
	s.True(strings.HasPrefix(lines[2], "ip-10-0-1-1\t"), lines[2])
	s.Equal(`NAME: suffix ".us-west-2.compute.internal" stripped`, lines[3])

	cs, _ = serveTools(s.T(), Options{}, s.twoSuffixedNodes())
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes", "format": "json"})
	var env struct {
		Data topData `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(topText(res)), &env))
	s.Equal("ip-10-0-1-1.us-west-2.compute.internal", env.Data.Rows[0].Name)
}

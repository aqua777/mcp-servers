package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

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
)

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

func (s *topTestSuite) TestPodsPerContainerAndSelector() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.podMetrics()})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "label_selector": "app=web"})
	text := resultText(res)
	s.False(res.IsError, text)
	s.Contains(text, "web-1")
	s.Contains(text, "app")
	s.Contains(text, "250m")
	s.Contains(text, "128Mi")
	s.Contains(text, "1000m")
	s.Contains(text, "256Mi")
	s.Equal("app=web", api.queryOf(s.T(), podMetricsPath).Get("labelSelector"))
}

func (s *topTestSuite) TestNodes() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{
		nodeMetricsPath: {Body: jsonBody(s.T(), map[string]any{"items": []any{
			map[string]any{"metadata": map[string]any{"name": "node-1"}, "usage": map[string]any{"cpu": "500m", "memory": "2Gi"}},
		}})},
	})
	text := resultText(callTool(s.T(), cs, ToolTop, map[string]any{"target": "nodes"}))
	s.Contains(text, "node-1")
	s.Contains(text, "500m")
	s.Contains(text, "2048Mi")
	s.NotContains(text, "namespace:")
}

func (s *topTestSuite) TestAllNamespacesPath() {
	cs, api := serveTools(s.T(), Options{}, map[string]stubResponse{
		"/apis/metrics.k8s.io/v1beta1/pods": s.podMetrics(),
	})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "all_namespaces": true})
	s.False(res.IsError, resultText(res))
	s.Len(api.requestsTo("/apis/metrics.k8s.io/v1beta1/pods"), 1)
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
		s.Contains(resultText(res), "metrics-server not available", status)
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
	s.Contains(resultText(res), "cluster-scoped")
	res = callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "namespace": "b"})
	s.True(res.IsError)
	s.Contains(resultText(res), "not allowed")
	s.Empty(api.requests())
}

func (s *topTestSuite) TestJSONFormat() {
	cs, _ := serveTools(s.T(), Options{}, map[string]stubResponse{podMetricsPath: s.podMetrics()})
	res := callTool(s.T(), cs, ToolTop, map[string]any{"target": "pods", "format": "json"})
	var env struct {
		Data MetricsResult `json:"data"`
	}
	s.Require().NoError(json.Unmarshal([]byte(resultText(res)), &env))
	s.Equal([]PodUsage{{Namespace: "default", Name: "web-1", Containers: []ContainerUsage{
		{Name: "app", CPUMilli: 250, MemoryBytes: 128 << 20},
		{Name: "sidecar", CPUMilli: 1000, MemoryBytes: 256 << 20},
	}}}, env.Data.Pods)
}

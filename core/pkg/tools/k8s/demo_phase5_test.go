package k8s

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type demoPhase5Suite struct{ suite.Suite }

func TestDemoPhase5(t *testing.T) { suite.Run(t, new(demoPhase5Suite)) }

var corePodsGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}

// demoSource serves three log lines (honoring tailLines) for the app and
// sidecar containers and 2 MiB for the "big" container.
func demoSource(opts *corev1.PodLogOptions) (io.ReadCloser, error) {
	if opts.Container == "big" {
		return io.NopCloser(strings.NewReader(strings.Repeat("0123456789abcde\n", 2<<16))), nil
	}
	lines := []string{"line1", "line2", "line3"}
	if opts.TailLines != nil && int(*opts.TailLines) < len(lines) {
		lines = lines[len(lines)-int(*opts.TailLines):]
	}
	return io.NopCloser(strings.NewReader(strings.Join(lines, "\n") + "\n")), nil
}

// demoCluster serves every tool: pod web-1 (containers app, sidecar) in prod,
// pod huge, node and pod metrics, a pod Table, the Deployment schema and the
// discovery documents. withMetrics controls whether metrics.k8s.io is served.
func demoCluster(withMetrics bool) *fakeCluster {
	lists := getResourceLists()
	if withMetrics {
		lists = metricsResourceLists()
	}
	disc := newResourcesDiscovery(lists, nil)
	disc.Resources = lists
	c := topCluster(lists, map[schema.GroupVersionResource][]*unstructured.Unstructured{
		nodeMetricsGVR: {nodeMetrics("n1", "250m", "512Mi")},
		podMetricsGVR:  {podMetrics("prod", "web-1", [3]string{"app", "100m", "128Mi"})},
	}, coreNode("n1", "1", "1Gi"))
	c.disc = disc
	if _, err := c.dyn.Resource(corePodsGVR).Namespace("prod").Create(context.Background(), podFixture(), metav1.CreateOptions{}); err != nil {
		panic(err)
	}
	c.core = newLogsCore(demoSource,
		newPod("prod", "web-1", []string{"app", "sidecar"}),
		newPod("prod", "huge", []string{"big"}))
	c.tables = &fakeTableClient{tables: map[string]*metav1.Table{"prod": podTable([3]string{"web-1", "prod", "10.0.0.1"})}}
	c.openapi = newOpenAPI(map[string]string{"apis/apps/v1": deploymentDoc})
	return c
}

// connectHTTP serves cluster through the Streamable HTTP handler on an
// httptest server and returns a connected client session.
func (s *demoPhase5Suite) connectHTTP(cluster Cluster) *mcp.ClientSession {
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil))
	s.T().Cleanup(ts.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "demo", Version: "0"}, nil).
		Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL}, nil)
	s.Require().NoError(err)
	s.T().Cleanup(func() { _ = cs.Close() })
	return cs
}

// call invokes a tool and returns every content block as text.
func (s *demoPhase5Suite) call(cs *mcp.ClientSession, tool string, args map[string]any, wantErr bool) []string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	s.Require().NoError(err)
	s.Require().Equal(wantErr, res.IsError, "%s: %s", tool, resultText(s.T(), res, 0))
	blocks := make([]string, len(res.Content))
	for i := range res.Content {
		blocks[i] = resultText(s.T(), res, i)
	}
	return blocks
}

// TestAllToolsWalkthrough reaches all seven tools over Streamable HTTP.
func (s *demoPhase5Suite) TestAllToolsWalkthrough() {
	cs := s.connectHTTP(demoCluster(true))
	s.ElementsMatch([]string{ToolGet, ToolDescribe, ToolExplain, ToolAPIResource, ToolAPIVersions, ToolLogs, ToolTop}, toolNames(s.T(), cs))

	out := s.call(cs, ToolAPIVersions, map[string]any{"verbosity": "minimal"}, false)[0]
	fmt.Printf("api_versions minimal:\n%s", out)
	s.Contains(out, "metrics.k8s.io/v1beta1")

	out = s.call(cs, ToolAPIResource, map[string]any{"verbosity": "minimal"}, false)[0]
	fmt.Printf("api_resources minimal:\n%s", out)
	s.Contains(out, "pods")

	out = s.call(cs, ToolGet, map[string]any{"verbosity": "standard", "resource": "pods", "namespace": "prod"}, false)[0]
	fmt.Printf("get pods prod standard:\n%s", out)
	s.Contains(out, "web-1")

	out = s.call(cs, ToolDescribe, map[string]any{"verbosity": "minimal", "resource": "pods", "name": "web-1", "namespace": "prod"}, false)[0]
	fmt.Printf("describe pod web-1 minimal:\n%s", out)
	s.Contains(out, "web-1")

	out = s.call(cs, ToolExplain, map[string]any{"verbosity": "minimal", "resource": "deployments", "fieldPath": "spec.strategy"}, false)[0]
	fmt.Printf("explain deployments spec.strategy minimal:\n%s", out)
	s.Contains(out, "rollingUpdate")

	s.walkLogs(cs)
	s.walkTop(cs)
}

func (s *demoPhase5Suite) walkLogs(cs *mcp.ClientSession) {
	blocks := s.call(cs, ToolLogs, map[string]any{"verbosity": "standard", "namespace": "prod", "pod": "web-1", "container": "app", "tailLines": 2}, false)
	fmt.Printf("logs web-1 container=app tailLines=2 standard:\n%s# (block 2)\n%s", blocks[0], blocks[1])
	s.Equal("line2\nline3\n", blocks[0])
	s.Contains(blocks[1], "bytes: 12")
	s.Contains(blocks[1], "truncated: false")

	blocks = s.call(cs, ToolLogs, map[string]any{"verbosity": "minimal", "namespace": "prod", "pod": "web-1"}, true)
	fmt.Printf("logs web-1 (no container): error: %s\n", blocks[0])
	s.Contains(blocks[0], ErrInvalidArgument.Error())
	s.Contains(blocks[0], "pod has containers [app sidecar]; set container")

	blocks = s.call(cs, ToolLogs, map[string]any{"verbosity": "minimal", "namespace": "prod", "pod": "huge"}, false)
	fmt.Printf("logs huge (2 MiB) minimal: <%d bytes of text>\n%s\n", len(blocks[0]), blocks[1])
	s.LessOrEqual(len(blocks[0]), MaxLogBytes)
	s.Contains(blocks[1], "output truncated at 1048576 bytes; use tailLines or sinceSeconds")
}

func (s *demoPhase5Suite) walkTop(cs *mcp.ClientSession) {
	out := s.call(cs, ToolTop, map[string]any{"verbosity": "full", "resource": "nodes"}, false)[0]
	fmt.Printf("top nodes full:\n%s", out)
	s.Contains(out, "n1\t250m\t25%\t512Mi\t50%\t2026-12-11T10:00:00Z\t30s")

	absent := s.connectHTTP(demoCluster(false))
	out = s.call(absent, ToolTop, map[string]any{"verbosity": "minimal", "resource": "pods", "namespace": "prod"}, true)[0]
	fmt.Printf("top pods (metrics.k8s.io absent): error: %s\n", out)
	s.Contains(out, ErrMetricsUnavailable.Error())
}

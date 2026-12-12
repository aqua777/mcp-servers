package k8s

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type demoOperatorPhase4Suite struct{ suite.Suite }

func TestDemoOperatorPhase4(t *testing.T) { suite.Run(t, new(demoOperatorPhase4Suite)) }

// connectHTTP serves cluster over an in-process Streamable HTTP server and
// returns a connected client session.
func (s *demoOperatorPhase4Suite) connectHTTP(cluster Cluster) *mcp.ClientSession {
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

// call runs a tool and returns the primary text block.
func (s *demoOperatorPhase4Suite) call(cs *mcp.ClientSession, name string, args map[string]any) string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	return resultText(s.T(), res, 0)
}

// describe prints one size row and returns the standard text with its line
// count and the pre-sprint standard line count.
func (s *demoOperatorPhase4Suite) describe(cs *mcp.ClientSession, obj *unstructured.Unstructured, label, resource, name string) (text string, lines, preLines int) {
	args := map[string]any{"resource": resource, "name": name, "namespace": "prod"}
	args["verbosity"] = "full"
	fullLines := lineCount(s.call(cs, ToolDescribe, args))
	args["verbosity"] = "standard"
	text = s.call(cs, ToolDescribe, args)
	pre, err := preSprintStandard(obj, text)
	s.Require().NoError(err)
	fmt.Printf("describe %s   full: %d   pre-sprint standard: %d   standard: %d\n", label, fullLines, lineCount(pre), lineCount(text))
	return text, lineCount(text), lineCount(pre)
}

// TestDescribeSizes checks the line-count thresholds for the 10-container Pod
// and the Deployment, the key order, the container types and the event group.
func (s *demoOperatorPhase4Suite) TestDescribeSizes() {
	pod := newGetCluster(tableClient("prod", podTable7()), pod7Fixture())
	pod.core = eventsClient(typedEvents(), nil)
	text, lines, pre := s.describe(s.connectHTTP(pod), pod7Fixture(), "pods web-1 (7+1+1+1 containers, 12 events)", "pods", "web-1")
	s.Less(lines, 150)
	s.LessOrEqual(float64(lines), 0.4*float64(pre))

	var doc struct {
		ContainerStatuses []map[string]any `json:"containerStatuses"`
		Events            []map[string]any `json:"events"`
	}
	s.Require().NoError(yaml.Unmarshal([]byte(text), &doc))
	types := map[string]int{}
	for _, c := range doc.ContainerStatuses {
		t, _ := c["type"].(string)
		types[t]++
	}
	s.Equal(map[string]int{"": 7, "init": 1, "sidecar": 1, "ephemeral": 1}, types)
	s.Len(doc.ContainerStatuses, 10)
	s.Len(doc.Events, 3)
	counts := []any{}
	for _, e := range doc.Events {
		counts = append(counts, e["count"])
	}
	s.Contains(counts, float64(10))

	dep := newGetCluster(tableClient("prod", deploymentTable("stargate-dev")), deployment7Fixture())
	dep.core = eventsClient(nil, nil)
	depText, depLines, _ := s.describe(s.connectHTTP(dep), deployment7Fixture(), "deployments stargate-dev", "deployments", "stargate-dev")
	s.Less(depLines, 80)
	s.True(strings.HasPrefix(depText, "summary:"))
}

// TestTopAndEvents drives top and get events through the HTTP client.
func (s *demoOperatorPhase4Suite) TestTopAndEvents() {
	nodes := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
		nodeMetrics("n1", "250m", "423784Ki"),
	}}, coreNode("n1", "1", "1966080Ki"))
	text := s.call(s.connectHTTP(nodes), ToolTop, map[string]any{"verbosity": "standard", "resource": "nodes"})
	fmt.Printf("top nodes standard: columns %s\n", strings.ReplaceAll(strings.SplitN(text, "\n", 2)[0], "\t", ","))
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t25%\t414Mi\t21%\n", text)

	pods := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "api", [3]string{"app", "10m", "16Mi"}),
		podMetrics("prod", "web-1", [3]string{"app", "100m", "1Gi"}),
		podMetrics("prod", "db", [3]string{"app", "300m", "700Mi"}),
	}})
	text = s.call(s.connectHTTP(pods), ToolTop, map[string]any{"verbosity": "standard", "resource": "pods", "namespace": "prod", "sortBy": "memory"})
	fmt.Printf("top pods sortBy=memory: first row is the heaviest\n%s", text)
	s.Equal("web-1\t100m\t1Gi", strings.Split(text, "\n")[1])

	cluster := newGetCluster(tableClient("prod", eventTable()), podFixture())
	cs := s.connectHTTP(cluster)
	args := map[string]any{"verbosity": "standard", "resource": "events", "namespace": "prod"}
	standard := strings.Count(s.call(cs, ToolGet, args), "\n") - 1
	args["verbosity"] = "full"
	full := strings.Count(s.call(cs, ToolGet, args), "\n") - 1
	fmt.Printf("get events standard: %d rows (server: %d); full: %d rows\n", standard, len(eventTable().Rows), full)
	s.Equal(3, standard)
	s.Equal(12, full)
}

// TestToolDescriptions asserts the final describe and top descriptions.
func (s *demoOperatorPhase4Suite) TestToolDescriptions() {
	cs := s.connectHTTP(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	res, err := cs.ListTools(context.Background(), nil)
	s.Require().NoError(err)
	s.Require().Len(res.Tools, 7)
	seen := map[string]bool{}
	for _, tool := range res.Tools {
		seen[tool.Name] = true
		switch tool.Name {
		case ToolDescribe:
			fmt.Printf("describe: %s\n", tool.Description)
			s.Contains(tool.Description, "one short entry per container")
		case ToolTop:
			fmt.Printf("top: %s\n", tool.Description)
			s.Contains(tool.Description, "sortBy")
		}
	}
	s.True(seen[ToolDescribe], "describe not listed")
	s.True(seen[ToolTop], "top not listed")
}

package k8s

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type demoOperatorPhase2Suite struct{ suite.Suite }

func TestDemoOperatorPhase2(t *testing.T) { suite.Run(t, new(demoOperatorPhase2Suite)) }

// callTop runs the top tool through an MCP client and returns every content block.
func (s *demoOperatorPhase2Suite) callTop(c Cluster, args map[string]any) string {
	srv, err := NewServerWithCluster(c)
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{Name: ToolTop, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	var blocks []string
	for i := range res.Content {
		blocks = append(blocks, resultText(s.T(), res, i))
	}
	return strings.Join(blocks, "\n")
}

// TestTopReadableMemoryPercentSortAndDegradation prints top nodes with CPU%
// and MEMORY%, pods sorted by memory, and nodes with a Forbidden node list.
func (s *demoOperatorPhase2Suite) TestTopReadableMemoryPercentSortAndDegradation() {
	nodes := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
		nodeMetrics("n1", "250m", "423784Ki"), nodeMetrics("n3", "1", "1610612736"),
	}}, coreNode("n1", "1", "1966080Ki"), coreNode("n3", "2", "3Gi"))
	text := s.callTop(nodes, map[string]any{"verbosity": "standard", "resource": "nodes"})
	fmt.Printf("--- nodes ---\n%s\n", text)
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn1\t250m\t25%\t414Mi\t21%\nn3\t1000m\t50%\t1.5Gi\t50%\n", text)

	pods := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "api", [3]string{"app", "10m", "16Mi"}),
		podMetrics("prod", "web-1", [3]string{"app", "100m", "1Gi"}, [3]string{"side", "20m", "512Mi"}),
		podMetrics("prod", "db", [3]string{"app", "300m", "700Mi"}),
	}})
	text = s.callTop(pods, map[string]any{"verbosity": "standard", "resource": "pods", "namespace": "prod", "sortBy": "memory"})
	fmt.Printf("--- pods sortBy=memory ---\n%s\n", text)
	s.Equal("NAME\tCPU(cores)\tMEMORY(bytes)\nweb-1\t120m\t1.5Gi\ndb\t300m\t700Mi\napi\t10m\t16Mi\n", text)

	forbidden := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
		nodeMetrics("n1", "250m", "423784Ki"),
	}}, coreNode("n1", "1", "1966080Ki"))
	forbidCoreNodes(forbidden)
	text = s.callTop(forbidden, map[string]any{"verbosity": "standard", "resource": "nodes"})
	fmt.Printf("--- nodes, node list Forbidden ---\n%s\n", text)
	s.Contains(text, "n1\t250m\t\t414Mi\t\n")
	s.Contains(text, "# warning: node allocatable unavailable: ")
	s.Contains(text, "forbidden")
}

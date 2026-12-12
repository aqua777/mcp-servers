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

type demoOutput2Phase1Suite struct{ suite.Suite }

func TestDemoOutput2Phase1(t *testing.T) { suite.Run(t, new(demoOutput2Phase1Suite)) }

// call runs top through the in-process client and returns the text blocks.
func (s *demoOutput2Phase1Suite) call(cluster Cluster, args map[string]any) []string {
	srv, err := NewServerWithCluster(cluster)
	s.Require().NoError(err)
	res, err := connectClient(s.T(), srv).CallTool(context.Background(), &mcp.CallToolParams{Name: ToolTop, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%v", res.Content)
	var blocks []string
	for i := range res.Content {
		blocks = append(blocks, resultText(s.T(), res, i))
	}
	return blocks
}

// head prints the first n lines of text.
func head(text string, n int) string {
	lines := strings.SplitAfter(text, "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, "")
}

// preSprintTopBytes is the size of the pre-sprint output: the first
// MaxListRows pods by (namespace, name) at standard.
func preSprintTopBytes(pods []*unstructured.Unstructured) (lines, bytes int) {
	entries, err := parseMetricsItems(unstructuredValues(pods), true)
	if err != nil {
		panic(err)
	}
	sortMetrics(entries, SortByName)
	entries, _ = capEntries(entries, MaxListRows, SortByName)
	out, err := podsTSV(entries, VerbosityStandard, true).Render()
	if err != nil {
		panic(err)
	}
	return countLines(out), len(out)
}

func unstructuredValues(objs []*unstructured.Unstructured) []unstructured.Unstructured {
	out := make([]unstructured.Unstructured, len(objs))
	for i, o := range objs {
		out[i] = *o
	}
	return out
}

func (s *demoOutput2Phase1Suite) TestTopPodsCapAndOrders() {
	pods := manyPodMetrics(2000)
	cluster := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: pods})
	base := map[string]any{"verbosity": "standard", "resource": "pods", "allNamespaces": true}
	with := func(k string, v any) map[string]any {
		args := map[string]any{}
		for key, val := range base {
			args[key] = val
		}
		args[k] = v
		return args
	}

	preLines, preBytes := preSprintTopBytes(pods)
	blocks := s.call(cluster, base)
	fmt.Println("--- top pods allNamespaces standard, 2000 pods, sortBy unset ---")
	fmt.Printf("lines: %d (pre-sprint cap: %d)   bytes: %d (< 8192; pre-sprint: %d)\n", countLines(blocks[0]), preLines, len(blocks[0]), preBytes)
	fmt.Print(head(blocks[0], 4))
	fmt.Println("...")
	fmt.Println(blocks[1])
	s.Equal(MaxTopPods+1, countLines(blocks[0]))
	s.Less(len(blocks[0]), 8192)
	s.Equal(MaxListRows+1, preLines)
	s.Len(blocks, 2)
	s.Equal("# warning: truncated: returned 100 of 2000 objects, the highest by cpu; narrow with namespace or labelSelector, or set sortBy=memory or name", blocks[1])

	limited := with("sortBy", "memory")
	limited["limit"] = 3
	blocks = s.call(cluster, limited)
	fmt.Println("--- sortBy=memory limit=3 ---")
	fmt.Print(blocks[0])
	fmt.Println(blocks[1])
	s.Equal(4, countLines(blocks[0]))
	s.Equal("# warning: truncated: returned 3 of 2000 objects, the highest by memory; narrow with namespace or labelSelector, or set sortBy=cpu or name", blocks[1])

	blocks = s.call(cluster, with("sortBy", "name"))
	fmt.Println("--- sortBy=name (pre-sprint order) ---")
	fmt.Print(head(blocks[0], 4))
	fmt.Println("...")
	fmt.Println(blocks[1])
	s.Equal("# warning: truncated: returned 100 of 2000 objects, ordered by name; narrow with namespace or labelSelector, or set sortBy=cpu or memory to keep the heaviest", blocks[1])

	blocks = s.call(cluster, with("verbosity", "full"))
	fmt.Println("--- top pods allNamespaces full, sortBy unset ---")
	fmt.Printf("lines: %d (<= 301)   bytes: %d (< 40960)\n", countLines(blocks[0]), len(blocks[0]))
	s.LessOrEqual(countLines(blocks[0]), 301)
	s.Less(len(blocks[0]), 40<<10)
}

func (s *demoOutput2Phase1Suite) TestTopNodesAndContainerOrder() {
	nodes := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{nodeMetricsGVR: {
		nodeMetrics("n2", "100m", "256Mi"), nodeMetrics("n1", "250m", "512Mi"), nodeMetrics("n3", "1", "1Gi"),
	}}, coreNode("n1", "1", "1Gi"), coreNode("n2", "2", "1Gi"), coreNode("n3", "4", "2Gi"))
	blocks := s.call(nodes, map[string]any{"verbosity": "standard", "resource": "nodes"})
	fmt.Println("--- nodes, sortBy unset ---")
	fmt.Print(blocks[0])
	s.Equal("NAME\tCPU(cores)\tCPU%\tMEMORY(bytes)\tMEMORY%\nn3\t1000m\t25%\t1Gi\t50%\nn1\t250m\t25%\t512Mi\t50%\nn2\t100m\t5%\t256Mi\t25%\n", blocks[0])

	pods := topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "web-1", [3]string{"side", "10m", "5Mi"}, [3]string{"init", "50m", "9Mi"}, [3]string{"app", "50m", "1Mi"}),
	}})
	blocks = s.call(pods, map[string]any{"verbosity": "full", "resource": "pods", "namespace": "prod"})
	fmt.Println("--- full, containers shuffled ---")
	fmt.Print(blocks[0])
	var containers []string
	for _, line := range strings.Split(strings.TrimSuffix(blocks[0], "\n"), "\n")[1:] {
		containers = append(containers, strings.Split(line, "\t")[1])
	}
	s.Equal([]string{"app", "init", "side"}, containers)
}

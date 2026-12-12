package k8s

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/suite"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type demoOutput2Phase5Suite struct{ suite.Suite }

func TestDemoOutput2Phase5(t *testing.T) { suite.Run(t, new(demoOutput2Phase5Suite)) }

// connect serves cluster through the Streamable HTTP handler on an httptest
// server and returns a connected client session.
func (s *demoOutput2Phase5Suite) connect(cluster Cluster) *mcp.ClientSession {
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

// call invokes a tool and returns the text of every content block.
func (s *demoOutput2Phase5Suite) call(cs *mcp.ClientSession, tool string, args map[string]any) []string {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	s.Require().NoError(err)
	s.Require().False(res.IsError, "%s %v: %v", tool, args, res.Content[0])
	var out []string
	for i := range res.Content {
		out = append(out, resultText(s.T(), res, i))
	}
	return out
}

// firstRow returns the NAME and the CPU(cores) millicores of the first data
// row of a top pods TSV.
func (s *demoOutput2Phase5Suite) firstRow(tsv string) (name string, cpu int) {
	lines := strings.Split(tsv, "\n")
	header, row := strings.Split(lines[0], "\t"), strings.Split(lines[1], "\t")
	for i, h := range header {
		if h == "NAME" {
			name = row[i]
		}
	}
	return name, s.cpuOfRow(lines[0], lines[1])
}

// TestTopOverHTTP runs top over 2000 pods and checks the default order, the
// cap, the byte bounds and the sortBy variants.
func (s *demoOutput2Phase5Suite) TestTopOverHTTP() {
	pods := manyPodMetrics(2000)
	cs := s.connect(topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: pods}))
	args := func(sortBy string) map[string]any {
		a := map[string]any{"verbosity": "standard", "resource": "pods", "allNamespaces": true}
		if sortBy != "" {
			a["sortBy"] = sortBy
		}
		return a
	}
	var heaviestCPU, heaviestMem int
	var heaviestCPUName, heaviestMemName, firstName string
	for i := range pods {
		if c := 3 * int(manyPodCPU(i)); c > heaviestCPU {
			heaviestCPU, heaviestCPUName = c, manyPodName(i)
		}
		if m := int(manyPodMemMi(i)); m > heaviestMem {
			heaviestMem, heaviestMemName = m, manyPodName(i)
		}
	}
	s.Positive(heaviestMem)
	for i := range pods {
		if manyPodNamespace(i) == "team-ns-000" && (firstName == "" || manyPodName(i) < firstName) {
			firstName = manyPodName(i)
		}
	}

	preLines, _ := preSprintTopBytes(pods)
	def := s.call(cs, ToolTop, args(""))
	byCPU := s.call(cs, ToolTop, args("cpu"))
	s.Equal(byCPU, def, "unset sortBy equals sortBy=cpu")
	s.Require().Len(def, 2)
	s.Equal(MaxTopPods+1, countLines(def[0]))
	s.Less(len(def[0]), 8<<10)
	s.Equal(1, strings.Count(def[1], "# warning: truncated: returned 100 of 2000 objects"))
	s.Contains(def[1], "the highest by cpu")
	s.Contains(def[1], "sortBy=memory or name")
	name, cpu := s.firstRow(def[0])
	s.Equal(heaviestCPUName, name)
	s.Equal(heaviestCPU, cpu)
	lines := strings.Split(strings.TrimSuffix(def[0], "\n"), "\n")
	lastCPU := s.cpuOfRow(lines[0], lines[len(lines)-1])
	heavier := 0
	for i := range pods {
		if 3*int(manyPodCPU(i)) > lastCPU {
			heavier++
		}
	}
	s.Equal(MaxTopPods-1, heavier, "every pod heavier than the lowest returned pod is returned")
	fmt.Printf("top pods allNamespaces standard, 2000 pods: %d lines %d bytes (pre-sprint cap: %d lines)   default order: first row is the heaviest by cpu (%s, %dm)\n",
		countLines(def[0]), len(def[0]), preLines, name, cpu)

	byMem := s.call(cs, ToolTop, args("memory"))
	name, _ = s.firstRow(byMem[0])
	s.Equal(heaviestMemName, name)
	s.Contains(byMem[1], "the highest by memory")
	s.Equal(s.expectedNames(pods, func(a, b int) bool { return manyPodMemMi(a) > manyPodMemMi(b) }), s.rowNames(byMem[0]))
	fmt.Printf("sortBy=memory: first row is the heaviest by memory (%s)\n", name)

	byName := s.call(cs, ToolTop, args("name"))
	name, _ = s.firstRow(byName[0])
	s.Equal(firstName, name)
	s.Contains(byName[1], "ordered by name")
	s.Equal(s.expectedNames(pods, func(a, b int) bool {
		if manyPodNamespace(a) != manyPodNamespace(b) {
			return manyPodNamespace(a) < manyPodNamespace(b)
		}
		return manyPodName(a) < manyPodName(b)
	}), s.rowNames(byName[0]))
	fmt.Printf("sortBy=name: pre-sprint order (first row %s)\n", name)

	limited := args("")
	limited["limit"] = 10
	s.Equal(11, countLines(s.call(cs, ToolTop, limited)[0]))

	full := args("")
	full["verbosity"] = "full"
	fullOut := s.call(cs, ToolTop, full)
	s.LessOrEqual(countLines(fullOut[0]), 301)
	s.Less(len(fullOut[0]), 40<<10)
	s.Require().Len(fullOut, 2)
	s.Equal(1, strings.Count(fullOut[1], "# warning: truncated: returned 100 of 2000 objects"))
	s.Contains(fullOut[1], "the highest by cpu")
	s.Contains(fullOut[1], "sortBy=memory or name")
}

// expectedNames returns the names of the MaxTopPods first pods of the fixture
// under the order less (a and b are pod indexes).
func (s *demoOutput2Phase5Suite) expectedNames(pods []*unstructured.Unstructured, less func(a, b int) bool) []string {
	idx := make([]int, len(pods))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return less(idx[a], idx[b]) })
	names := make([]string, 0, MaxTopPods)
	for _, i := range idx[:MaxTopPods] {
		names = append(names, manyPodName(i))
	}
	return names
}

// rowNames returns the NAME column of the data rows of a TSV, in order.
func (s *demoOutput2Phase5Suite) rowNames(tsv string) []string {
	lines := strings.Split(strings.TrimSuffix(tsv, "\n"), "\n")
	column := slices.Index(strings.Split(lines[0], "\t"), "NAME")
	s.Require().GreaterOrEqual(column, 0)
	var names []string
	for _, line := range lines[1:] {
		names = append(names, strings.Split(line, "\t")[column])
	}
	return names
}

// TestContainerRowOrderOverHTTP checks the container rows of top pods at full
// for shuffled containers under every sort order.
func (s *demoOutput2Phase5Suite) TestContainerRowOrderOverHTTP() {
	cs := s.connect(topCluster(metricsResourceLists(), map[schema.GroupVersionResource][]*unstructured.Unstructured{podMetricsGVR: {
		podMetrics("prod", "web-1", [3]string{"side", "10m", "5Mi"}, [3]string{"init", "50m", "9Mi"}, [3]string{"app", "50m", "1Mi"}),
	}}))
	for sortBy, want := range map[string][]string{
		"":       {"app", "init", "side"},
		"cpu":    {"app", "init", "side"},
		"memory": {"init", "side", "app"},
		"name":   {"app", "init", "side"},
	} {
		args := map[string]any{"verbosity": "full", "resource": "pods", "namespace": "prod"}
		if sortBy != "" {
			args["sortBy"] = sortBy
		}
		tsv := s.call(cs, ToolTop, args)[0]
		lines := strings.Split(strings.TrimSuffix(tsv, "\n"), "\n")
		column := slices.Index(strings.Split(lines[0], "\t"), "CONTAINER")
		s.Require().GreaterOrEqual(column, 0)
		var got []string
		for _, line := range lines[1:] {
			got = append(got, strings.Split(line, "\t")[column])
		}
		s.Equal(want, got, "sortBy=%q", sortBy)
		fmt.Printf("top pods full containers sortBy=%q: %s\n", sortBy, strings.Join(got, ","))
	}
}

// cpuOfRow returns the CPU(cores) value in millicores of a data row.
func (s *demoOutput2Phase5Suite) cpuOfRow(header, row string) int {
	cols, cells := strings.Split(header, "\t"), strings.Split(row, "\t")
	for i, h := range cols {
		if h == "CPU(cores)" {
			n, err := strconv.Atoi(strings.TrimSuffix(cells[i], "m"))
			s.Require().NoError(err)
			return n
		}
	}
	s.FailNow("no CPU column")
	return 0
}

// TestDescribeEventsLogsOverHTTP runs describe, get events and logs through
// the HTTP client.
func (s *demoOutput2Phase5Suite) TestDescribeEventsLogsOverHTTP() {
	describe := newGetCluster(tableClient("prod", podTable7()), podOpsFixture())
	describe.core = eventsClient(nil, nil)
	text := s.call(s.connect(describe), ToolDescribe, map[string]any{"verbosity": "standard", "resource": "pods", "name": "web-1", "namespace": "prod"})[0]
	before, err := withOriginalVolumesAndOwners(podOpsFixture(), text)
	s.Require().NoError(err)
	volumes := yamlLines(text, "volumes")
	s.LessOrEqual(countLines(text), countLines(before)-30)
	s.Equal(1, strings.Count(text, "ownerReferences:"))
	s.Len(volumes, 15)
	s.Contains(text, "memory=22Mi")
	s.Contains(text, "ephemeral-storage=10Mi")
	s.NotRegexp(regexp.MustCompile(`(requests|limits):.*\d{7,}`), text)
	fmt.Printf("describe pods web-1 (podOpsFixture)   before: %d   after: %d lines   (after <= before - 30)   ownerReferences: %d   volumes: %d lines\n",
		countLines(before), countLines(text), strings.Count(text, "ownerReferences:"), len(volumes))
	fmt.Println("describe requests/limits: memory=22Mi ephemeral-storage=10Mi (no raw byte counts)")

	events := s.connect(newGetCluster(tableClient("prod", eventTable())))
	eventArgs := func(verbosity string) map[string]any {
		return map[string]any{"verbosity": verbosity, "resource": "events", "namespace": "prod"}
	}
	standard := s.call(events, ToolGet, eventArgs("standard"))[0]
	s.True(strings.HasPrefix(standard, "LAST SEEN\tTYPE\tREASON\tOBJECT\tFIRST SEEN\tCOUNT\tMESSAGE\n"), standard)
	s.Equal(3, countLines(standard)-1)
	for _, row := range strings.Split(strings.TrimSuffix(standard, "\n"), "\n") {
		s.Len(strings.Split(row, "\t"), 7, row)
	}
	full := s.call(events, ToolGet, eventArgs("full"))[0]
	s.True(strings.HasPrefix(full, "LAST SEEN\tTYPE\tREASON\tOBJECT\tMESSAGE\tFIRST SEEN\tCOUNT\tNAME\n"), full)
	s.Equal(12, countLines(full)-1)
	s.Equal(12, countLines(s.call(events, ToolGet, eventArgs("minimal"))[0])-1)
	fmt.Printf("get events standard: header LAST SEEN..FIRST SEEN,COUNT,MESSAGE, %d rows (server: %d); full: %d rows\n",
		countLines(standard)-1, len(eventTable().Rows), countLines(full)-1)

	logs := s.connect(func() Cluster {
		c := newFakeCluster(newFakeDiscovery(nil))
		c.core = emptyLogsCore()
		return c
	}())
	for _, verbosity := range []string{"minimal", "standard", "full"} {
		blocks := s.call(logs, ToolLogs, map[string]any{"verbosity": verbosity, "namespace": "prod", "pod": "web-1", "container": "app"})
		s.Equal("", blocks[0], verbosity)
		s.True(strings.HasPrefix(blocks[len(blocks)-1], `# warning: no log output: container "app" of pod "web-1"`), verbosity)
	}
	fmt.Println("logs empty: warning block present at minimal, standard, full")
}

// TestListAndInitializeOverHTTP checks tools/list and initialize through the
// HTTP client against the structs, the pinned table and the phrases.
func (s *demoOutput2Phase5Suite) TestListAndInitializeOverHTTP() {
	cs := s.connect(newFakeCluster(newGroupsDiscovery(fixtureGroups(), nil)))
	listed := listTools(s.T(), cs)
	s.Len(listed, 7)
	s.Equal(sortedToolNames(), sortedKeys(listed))
	properties := 0
	for tool, lt := range listed {
		props, required, err := structSchema(reflect.TypeOf(toolInputTypes[tool]))
		s.Require().NoError(err)
		s.Equal(props, lt.properties, tool)
		s.Equal(required, lt.required, tool)
		s.Equal(expectedToolSchemas[tool].Properties, sortedKeys(lt.properties), tool)
		s.Empty(missingPhrases(tool, lt.description), tool)
		properties += len(lt.properties)
	}
	s.Equal(36, properties)
	fmt.Printf("tools/list: %d tools, %d properties, schemas match structs and pinned table, descriptions contain the pinned phrases\n", len(listed), properties)

	init := cs.InitializeResult()
	s.Equal("mcp-k8s", init.ServerInfo.Name)
	s.Equal("1.1.0", init.ServerInfo.Version)
	s.Require().NotNil(init.Capabilities.Tools)
	s.True(init.Capabilities.Tools.ListChanged)
	fmt.Printf("initialize: %s %s, tools.listChanged=%t\n", init.ServerInfo.Name, init.ServerInfo.Version, init.Capabilities.Tools.ListChanged)
}
